// Package cli implements the sternlight commands.
package cli

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime/debug"
	"sort"
	"strings"
	"time"

	frigate "github.com/happyx94/frigate-client-go"
)

// Version is set at build time with -ldflags "-X github.com/happyx94/sternlight/internal/cli.Version=...".
var Version = ""

// Exit codes.
const (
	exitOK       = 0
	exitError    = 1
	exitUsage    = 2
	exitNotFound = 3
)

// Env is everything a command touches outside the process.
type Env struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Getenv func(string) string
	// HTTPClient overrides the client used to reach Frigate (tests).
	HTTPClient *http.Client
	// Now overrides time.Now (tests).
	Now func() time.Time
	// Sleep overrides the wait between polls in watch commands (tests).
	Sleep func(ctx context.Context, d time.Duration) error
}

// usageError makes Run print the command's usage and exit with 2.
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func usagef(format string, a ...any) error { return &usageError{fmt.Sprintf(format, a...)} }

// app holds global options and lazily built state for one invocation.
type app struct {
	env          Env
	url          string
	tokenFile    string
	user         string
	passwordFile string
	headerFile   string
	caFile       string
	insecure     bool
	json         bool
	utc          bool
	timeout      time.Duration
	client       *frigate.Client
	// bypassCache skips the 5 second cache Frigate's nginx keeps for API
	// reads, for commands that poll.
	bypassCache bool
}

// command is one leaf such as "events list".
type command struct {
	name  string
	args  string // positional args for usage text
	short string
	flags func(fs *flag.FlagSet) // registers command flags
	run   func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error
}

type group struct {
	name     string
	aliases  []string
	short    string
	commands []*command
}

func groups() []*group {
	return []*group{eventsGroup(), reviewsGroup(), camerasGroup(), recordingsGroup(), exportsGroup(), casesGroup(), systemGroup()}
}

const topUsage = `sternlight talks to the HTTP API of a Frigate NVR.

Usage:
  sternlight [global flags] <group> <command> [flags] [args]

Groups:
%s
Global flags (also accepted after the group or the command):
  --url URL             Frigate URL, such as http://frigate:5000 (env FRIGATE_URL)
  --token-file PATH     file holding a JWT (env FRIGATE_TOKEN_FILE, or FRIGATE_TOKEN)
  --user NAME           log in as this user (env FRIGATE_USER)
  --password-file PATH  file holding the password (env FRIGATE_PASSWORD_FILE, or FRIGATE_PASSWORD)
  --header-file PATH    extra "Name: value" headers, one per line, for a proxy (env FRIGATE_HEADER_FILE)
  --ca-file PATH        trust this CA for https (env FRIGATE_CA_FILE)
  --insecure            skip TLS certificate checks (env FRIGATE_INSECURE=1)
  --json                print JSON instead of tables
  --utc                 show times in UTC instead of local time
  --timeout DUR         per request timeout (default 30s; downloads use no limit)

Port 5000 needs no login. On 8971 use a token or a user and password.
Secrets are only read from files or the environment, never from flags.

Times take RFC 3339, YYYY-MM-DD[ HH:MM[:SS]] in local time, Unix seconds,
or a duration back from now such as 90m, 12h or 7d.

Shell completion: "sternlight completion bash|zsh|fish".
Run "sternlight <group>" to list its commands, "sternlight <group> <command> -h" for flags.
Exit codes: 0 ok, 1 error, 2 usage, 3 not found.
`

// Run executes sternlight with args (without the program name) and returns the exit code.
func Run(ctx context.Context, args []string, env Env) int {
	if env.Getenv == nil {
		env.Getenv = func(string) string { return "" }
	}
	if env.Stdin == nil {
		env.Stdin = strings.NewReader("")
	}
	if env.Now == nil {
		env.Now = time.Now
	}
	a := &app{env: env, timeout: 30 * time.Second}

	global := flag.NewFlagSet("sternlight", flag.ContinueOnError)
	global.SetOutput(io.Discard)
	a.globalFlags(global)
	showVersion := global.Bool("version", false, "")
	if err := global.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			a.printTop(env.Stdout)
			return exitOK
		}
		fmt.Fprintf(env.Stderr, "sternlight: %v\n", err)
		return exitUsage
	}
	if *showVersion {
		fmt.Fprintln(env.Stdout, "sternlight", version())
		return exitOK
	}
	rest := global.Args()
	if len(rest) == 0 {
		a.printTop(env.Stderr)
		return exitUsage
	}
	if rest[0] == "help" {
		a.printTop(env.Stdout)
		return exitOK
	}
	if rest[0] == "completion" {
		return runCompletion(env, rest[1:])
	}
	if rest[0] == "version" {
		fmt.Fprintln(env.Stdout, "sternlight", version())
		return exitOK
	}
	g := findGroup(rest[0])
	if g == nil {
		fmt.Fprintf(env.Stderr, "sternlight: unknown group %q\n\n", rest[0])
		a.printTop(env.Stderr)
		return exitUsage
	}
	// Global flags may also sit between the group and the command
	// ("sternlight events --json list").
	mid := flag.NewFlagSet("sternlight "+g.name, flag.ContinueOnError)
	mid.SetOutput(io.Discard)
	a.globalFlags(mid)
	if err := mid.Parse(rest[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printGroup(env.Stdout, g)
			return exitOK
		}
		fmt.Fprintf(env.Stderr, "sternlight: %v\n\n", err)
		printGroup(env.Stderr, g)
		return exitUsage
	}
	rest = append([]string{rest[0]}, mid.Args()...)
	if len(rest) < 2 {
		printGroup(env.Stderr, g)
		return exitUsage
	}
	if rest[1] == "help" || rest[1] == "-h" || rest[1] == "--help" {
		printGroup(env.Stdout, g)
		return exitOK
	}
	cmd := findCommand(g, rest[1])
	if cmd == nil {
		fmt.Fprintf(env.Stderr, "sternlight: unknown command %q in %s\n\n", rest[1], g.name)
		printGroup(env.Stderr, g)
		return exitUsage
	}

	fs := flag.NewFlagSet("sternlight "+g.name+" "+cmd.name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	a.globalFlags(fs)
	if cmd.flags != nil {
		cmd.flags(fs)
	}
	pos, err := parseInterspersed(fs, rest[2:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printCommand(env.Stdout, g, cmd, fs)
			return exitOK
		}
		fmt.Fprintf(env.Stderr, "sternlight: %v\n\n", err)
		printCommand(env.Stderr, g, cmd, fs)
		return exitUsage
	}
	err = cmd.run(ctx, a, fs, pos)
	if err == nil {
		return exitOK
	}
	var ue *usageError
	if errors.As(err, &ue) {
		fmt.Fprintf(env.Stderr, "sternlight: %s\n\n", clean(ue.msg))
		printCommand(env.Stderr, g, cmd, fs)
		return exitUsage
	}
	fmt.Fprintf(env.Stderr, "sternlight: %s\n", clean(err.Error()))
	if frigate.IsNotFound(err) {
		return exitNotFound
	}
	return exitError
}

func (a *app) globalFlags(fs *flag.FlagSet) {
	fs.StringVar(&a.url, "url", a.url, "Frigate URL (env FRIGATE_URL)")
	fs.StringVar(&a.tokenFile, "token-file", a.tokenFile, "file holding a JWT (env FRIGATE_TOKEN_FILE)")
	fs.StringVar(&a.user, "user", a.user, "log in as this user (env FRIGATE_USER)")
	fs.StringVar(&a.passwordFile, "password-file", a.passwordFile, "file holding the password (env FRIGATE_PASSWORD_FILE)")
	fs.StringVar(&a.headerFile, "header-file", a.headerFile, "file of extra headers (env FRIGATE_HEADER_FILE)")
	fs.StringVar(&a.caFile, "ca-file", a.caFile, "CA certificate for https (env FRIGATE_CA_FILE)")
	fs.BoolVar(&a.insecure, "insecure", a.insecure, "skip TLS certificate checks")
	fs.BoolVar(&a.json, "json", a.json, "print JSON instead of tables")
	fs.BoolVar(&a.utc, "utc", a.utc, "show times in UTC")
	fs.DurationVar(&a.timeout, "timeout", a.timeout, "per request timeout")
}

var globalNames = map[string]bool{
	"url": true, "token-file": true, "user": true, "password-file": true, "header-file": true,
	"ca-file": true, "insecure": true, "json": true, "utc": true, "timeout": true,
}

func (a *app) printTop(w io.Writer) {
	var b strings.Builder
	for _, g := range groups() {
		name := g.name
		if len(g.aliases) > 0 {
			name += " (" + strings.Join(g.aliases, ", ") + ")"
		}
		fmt.Fprintf(&b, "  %-22s %s\n", name, g.short)
	}
	fmt.Fprintf(w, topUsage, b.String())
}

func printGroup(w io.Writer, g *group) {
	fmt.Fprintf(w, "Usage: sternlight %s [global flags] <command> [flags] [args]\n\nCommands:\n", g.name)
	for _, c := range g.commands {
		fmt.Fprintf(w, "  %-12s %s\n", c.name, c.short)
	}
}

func printCommand(w io.Writer, g *group, c *command, fs *flag.FlagSet) {
	fmt.Fprintf(w, "Usage: sternlight %s %s [flags] %s\n\n%s\n", g.name, c.name, c.args, c.short)
	var lines []string
	fs.VisitAll(func(f *flag.Flag) {
		if globalNames[f.Name] {
			return
		}
		name, usage := flag.UnquoteUsage(f)
		line := "  " + dash(f.Name)
		if name != "" {
			line += " " + name
		}
		lines = append(lines, fmt.Sprintf("%-24s %s", line, usage))
	})
	if len(lines) > 0 {
		sort.Strings(lines)
		fmt.Fprintf(w, "\nFlags:\n%s\n", strings.Join(lines, "\n"))
	}
}

func findCommand(g *group, name string) *command {
	for _, c := range g.commands {
		if c.name == name {
			return c
		}
	}
	return nil
}

func findGroup(name string) *group {
	for _, g := range groups() {
		if g.name == name {
			return g
		}
		for _, al := range g.aliases {
			if al == name {
				return g
			}
		}
	}
	return nil
}

// parseInterspersed parses flags that may appear before, between or after
// positional args. Everything after a literal "--" is positional.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var tail []string
	for i, s := range args {
		if s == "--" {
			tail = append([]string(nil), args[i+1:]...)
			args = args[:i]
			break
		}
	}
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			break
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
	return append(pos, tail...), nil
}

func version() string {
	if Version != "" {
		return Version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}

func (a *app) getenv(name string) string { return strings.TrimSpace(a.env.Getenv(name)) }

func (a *app) now() time.Time { return a.env.Now() }

func (a *app) loc() *time.Location {
	if a.utc {
		return time.UTC
	}
	return time.Local
}

// api returns the Frigate client, built on first use from flags and env.
func (a *app) api() (*frigate.Client, error) {
	if a.client != nil {
		return a.client, nil
	}
	base := a.baseURL()
	if base == "" {
		return nil, errors.New("no Frigate URL: set FRIGATE_URL or pass --url")
	}
	if u, err := url.Parse(base); err == nil && u.User != nil {
		return nil, errors.New("credentials don't go in the URL; use --password-file, --token-file or --header-file")
	}
	opts := []frigate.Option{frigate.WithUserAgent("sternlight/" + version())}

	tok, err := a.token()
	if err != nil {
		return nil, err
	}
	if tok != "" {
		opts = append(opts, frigate.WithToken(tok))
	}
	user := a.user
	if user == "" {
		user = a.getenv("FRIGATE_USER")
	}
	if user != "" {
		pw, err := a.password()
		if err != nil {
			return nil, err
		}
		opts = append(opts, frigate.WithLogin(user, pw))
	}
	headers, err := a.headers()
	if err != nil {
		return nil, err
	}
	for _, h := range headers {
		opts = append(opts, frigate.WithHeader(h[0], h[1]))
		// A proxy that wants its own Authorization header (basic auth, say)
		// leaves the Frigate token to travel as the session cookie.
		if strings.EqualFold(h[0], "Authorization") && (tok != "" || user != "") {
			opts = append(opts, frigate.WithTokenTransport(frigate.TokenCookie))
		}
	}

	if a.bypassCache {
		opts = append(opts, frigate.WithHeader("X-Cache-Bypass", "1"))
	}

	hc, err := a.httpClient()
	if err != nil {
		return nil, err
	}
	opts = append(opts, frigate.WithHTTPClient(hc))
	c, err := frigate.New(base, opts...)
	if err != nil {
		return nil, err
	}
	a.client = c
	return c, nil
}

func (a *app) baseURL() string {
	if a.url != "" {
		return a.url
	}
	return a.getenv("FRIGATE_URL")
}

// httpClient builds the HTTP client. Timeouts are applied per call through
// the context, so downloads can run longer than --timeout.
func (a *app) httpClient() (*http.Client, error) {
	if a.env.HTTPClient != nil {
		cp := *a.env.HTTPClient
		return &cp, nil
	}
	caFile := a.caFile
	if caFile == "" {
		caFile = a.getenv("FRIGATE_CA_FILE")
	}
	insecure := a.insecure
	switch strings.ToLower(a.getenv("FRIGATE_INSECURE")) {
	case "1", "true", "yes":
		insecure = true
	}
	if caFile == "" && !insecure {
		return &http.Client{}, nil
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if insecure {
		cfg.InsecureSkipVerify = true // the user asked for it with --insecure
	}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("reading CA file: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no PEM certificates in %s", caFile)
		}
		cfg.RootCAs = pool
	}
	tr.TLSClientConfig = cfg
	return &http.Client{Transport: tr}, nil
}

// call returns a context with the per request timeout.
func (a *app) call(ctx context.Context) (context.Context, context.CancelFunc) {
	if a.timeout > 0 {
		return context.WithTimeout(ctx, a.timeout)
	}
	return context.WithCancel(ctx)
}

func readSecretFile(path, what string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("reading %s file: %w", what, err)
	}
	s := strings.TrimRight(string(b), "\r\n")
	if strings.TrimSpace(s) == "" {
		return "", fmt.Errorf("%s file %s is empty", what, path)
	}
	if strings.ContainsAny(s, "\r\n") {
		return "", fmt.Errorf("%s file %s should hold one line", what, path)
	}
	return s, nil
}

func (a *app) token() (string, error) {
	path := a.tokenFile
	if path == "" {
		if t := a.getenv("FRIGATE_TOKEN"); t != "" {
			return t, nil
		}
		path = a.getenv("FRIGATE_TOKEN_FILE")
	}
	if path == "" {
		return "", nil
	}
	t, err := readSecretFile(path, "token")
	if err != nil {
		return "", err
	}
	t = strings.TrimSpace(t)
	if strings.ContainsAny(t, " \t") {
		return "", fmt.Errorf("token file %s should hold only the token", path)
	}
	return t, nil
}

func (a *app) password() (string, error) {
	path := a.passwordFile
	if path == "" {
		if p := a.env.Getenv("FRIGATE_PASSWORD"); p != "" {
			return p, nil
		}
		path = a.getenv("FRIGATE_PASSWORD_FILE")
	}
	if path == "" {
		return "", errors.New("a user needs a password: set FRIGATE_PASSWORD or FRIGATE_PASSWORD_FILE, or pass --password-file")
	}
	return readSecretFile(path, "password")
}

// headers reads "Name: value" lines. Blank lines and lines starting with #
// are skipped. Errors never repeat a value, which may be a secret.
func (a *app) headers() ([][2]string, error) {
	path := a.headerFile
	if path == "" {
		path = a.getenv("FRIGATE_HEADER_FILE")
	}
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("reading header file: %w", err)
	}
	defer f.Close()
	var out [][2]string
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("header file %s line %d: want \"Name: value\"", path, n)
		}
		out = append(out, [2]string{strings.TrimSpace(name), strings.TrimSpace(value)})
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("reading header file: %w", err)
	}
	return out, nil
}

// wantArgs checks the positional arg count.
func wantArgs(args []string, n int, what string) error {
	if len(args) != n {
		return usagef("want %s, got %d argument(s)", what, len(args))
	}
	return nil
}

// wantSome checks there is at least one positional arg.
func wantSome(args []string, what string) error {
	if len(args) == 0 {
		return usagef("want %s", what)
	}
	return nil
}

// triBool is a flag that is unset, true or false.
type triBool struct{ v *bool }

func (t *triBool) String() string {
	if t == nil || t.v == nil {
		return ""
	}
	return fmt.Sprint(*t.v)
}

func (t *triBool) Set(s string) error {
	switch s {
	case "true":
		v := true
		t.v = &v
	case "false":
		v := false
		t.v = &v
	default:
		return fmt.Errorf("want true or false, got %q", s)
	}
	return nil
}

func (t *triBool) IsBoolFlag() bool { return true }

// listFlag collects a flag given several times or as a comma list.
type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }

func (l *listFlag) Set(s string) error {
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			*l = append(*l, p)
		}
	}
	return nil
}
