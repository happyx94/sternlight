package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// stepper drives a watch: each wait between polls moves to the next step.
type stepper struct {
	mu    sync.Mutex
	n     int
	limit int // waits allowed before the test gives up
}

func (s *stepper) get() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n
}

func (s *stepper) sleep(ctx context.Context, d time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n++
	if s.n > s.limit {
		return context.Canceled
	}
	return nil
}

func runWatch(t *testing.T, f *fake, st *stepper, args ...string) result {
	t.Helper()
	var out, errb bytes.Buffer
	env := map[string]string{"FRIGATE_URL": f.srv.URL}
	code := Run(context.Background(), args, Env{
		Stdout: &out,
		Stderr: &errb,
		Getenv: func(k string) string { return env[k] },
		Now:    time.Now,
		Sleep:  st.sleep,
	})
	return result{code, out.String(), errb.String()}
}

func (f *fake) handle(route string, h func(w http.ResponseWriter, r *http.Request)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[route] = h
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func ev(id string, start float64, end *float64) map[string]any {
	m := map[string]any{"id": id, "camera": "porch", "label": "person", "start_time": start, "end_time": nil,
		"zones": []string{}, "data": map[string]any{"top_score": 0.9}}
	if end != nil {
		m["end_time"] = *end
	}
	return m
}

func fptr(f float64) *float64 { return &f }

type watchLine struct {
	Type  string         `json:"type"`
	Event map[string]any `json:"event"`
	Rev   map[string]any `json:"review"`
}

func parseLines(t *testing.T, s string) []watchLine {
	t.Helper()
	var out []watchLine
	for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
		if l == "" {
			continue
		}
		var w watchLine
		if err := json.Unmarshal([]byte(l), &w); err != nil {
			t.Fatalf("not a JSON line %q: %v", l, err)
		}
		out = append(out, w)
	}
	return out
}

func TestEventsWatchNewAndEnd(t *testing.T) {
	f := newFake(t)
	st := &stepper{limit: 10}
	now := float64(time.Now().Unix())
	old := now - 30 // already going when the watch starts
	bStart := now - 1
	var bypass sync.Map
	f.handle("GET /events", func(w http.ResponseWriter, r *http.Request) {
		bypass.Store(r.Header.Get("X-Cache-Bypass"), true)
		q := r.URL.Query()
		step := st.get()
		inProgress := q.Get("in_progress") == "1"
		var out []map[string]any
		switch {
		case step == 0 && inProgress:
			out = append(out, ev("A", old, nil))
		case step == 0:
			out = append(out, ev("A", old, nil))
		case step == 1 && inProgress:
			out = append(out, ev("A", old, nil), ev("B", bStart, nil))
		case step == 1:
			out = append(out, ev("B", bStart, nil))
		case step >= 2 && inProgress:
			// A and B both ended.
		default:
			out = append(out, ev("B", bStart, fptr(bStart+4)))
		}
		if q.Get("sort") != "" && q.Get("sort") != "date_asc" {
			t.Errorf("sort %q", q.Get("sort"))
		}
		writeJSON(w, out)
	})
	f.handle("GET /events/A", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, ev("A", old, fptr(now)))
	})
	r := runWatch(t, f, st, "events", "watch", "--json", "--count", "2")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	lines := parseLines(t, r.stdout)
	if len(lines) != 2 || lines[0].Type != "new" || lines[0].Event["id"] != "B" || lines[1].Type != "end" || lines[1].Event["id"] != "B" {
		t.Fatalf("lines: %s", r.stdout)
	}
	if _, ok := bypass.Load("1"); !ok {
		t.Fatal("no X-Cache-Bypass header")
	}
	if _, ok := bypass.Load(""); ok {
		t.Fatal("a poll went without X-Cache-Bypass")
	}
}

func TestEventsWatchSinceAndTable(t *testing.T) {
	f := newFake(t)
	st := &stepper{limit: 1}
	now := float64(time.Now().Unix())
	f.handle("GET /events", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("in_progress") == "1" {
			writeJSON(w, []any{})
			return
		}
		writeJSON(w, []any{ev("short", now-60, fptr(now-50))})
	})
	r := runWatch(t, f, st, "events", "watch", "--since", "10m", "--utc")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], " new ") || !strings.Contains(lines[1], " end ") || !strings.Contains(lines[0], "porch  person  90%  short") {
		t.Fatalf("output: %q", r.stdout)
	}
	// The second poll saw the same item and printed nothing more.

	f2 := newFake(t)
	f2.handle("GET /events", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, []any{ev("short", now-60, fptr(now-50))})
	})
	r = runWatch(t, f2, &stepper{limit: 3}, "events", "watch", "--since", "10m", "--type", "new", "--json")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if got := parseLines(t, r.stdout); len(got) != 1 || got[0].Type != "new" {
		t.Fatalf("--type new over 3 polls: %s", r.stdout)
	}
}

func TestReviewsWatchEndAfterDropout(t *testing.T) {
	f := newFake(t)
	st := &stepper{limit: 10}
	now := float64(time.Now().Unix())
	rv := func(end any) map[string]any {
		return map[string]any{"id": "R1", "camera": "porch", "severity": "alert", "start_time": now, "end_time": end,
			"data": map[string]any{"objects": []string{"person"}, "zones": []string{"yard"}}}
	}
	f.handle("GET /review", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("severity") != "alert" {
			t.Errorf("severity filter: %s", r.URL.RawQuery)
		}
		if st.get() == 1 {
			writeJSON(w, []any{rv(nil)})
			return
		}
		writeJSON(w, []any{})
	})
	f.handle("GET /review/R1", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, rv(now+8))
	})
	r := runWatch(t, f, st, "reviews", "watch", "--severity", "alert", "--count", "2")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "new  porch  alert  person  yard  R1") || !strings.Contains(lines[1], "end  porch") {
		t.Fatalf("output: %q", r.stdout)
	}
}

func TestWatchRetriesThenStopsOnAuth(t *testing.T) {
	f := newFake(t)
	st := &stepper{limit: 10}
	f.handle("GET /events", func(w http.ResponseWriter, r *http.Request) {
		switch st.get() {
		case 0, 1:
			w.WriteHeader(502)
			io.WriteString(w, "bad gateway")
		case 2:
			writeJSON(w, []any{})
		default:
			w.WriteHeader(401)
			io.WriteString(w, `{"message":"nope"}`)
		}
	})
	r := runWatch(t, f, st, "events", "watch")
	if r.code != exitError {
		t.Fatalf("exit %d: %+v", r.code, r)
	}
	if strings.Count(r.stderr, "poll failed") != 1 || !strings.Contains(r.stderr, "polling works again") || !strings.Contains(r.stderr, "401") {
		t.Fatalf("stderr: %s", r.stderr)
	}
}

func TestWatchBadFlags(t *testing.T) {
	f := newFake(t)
	for _, args := range [][]string{
		{"events", "watch", "--interval", "100ms"},
		{"events", "watch", "--type", "update"},
		{"events", "watch", "--count", "-1"},
		{"events", "watch", "extra"},
		{"reviews", "watch", "--severity", "high"},
		{"events", "watch", "--since", "yesterday"},
	} {
		if r := runWatch(t, f, &stepper{}, args...); r.code != exitUsage {
			t.Errorf("%v: exit %d, %s", args, r.code, r.stderr)
		}
	}
	if n := len(f.requests()); n != 0 {
		t.Fatalf("bad flags still sent %d requests", n)
	}
}

func TestCompletionScripts(t *testing.T) {
	for _, sh := range []string{"bash", "zsh", "fish"} {
		r := runWith(t, nil, "completion", sh)
		if r.code != 0 {
			t.Fatalf("%s: %+v", sh, r)
		}
		for _, want := range []string{"watch", "events", "cases", "archive", "check"} {
			if !strings.Contains(r.stdout, want) {
				t.Errorf("%s script lacks %q", sh, want)
			}
		}
		if path, err := exec.LookPath(sh); err == nil && sh != "zsh" {
			file := filepath.Join(t.TempDir(), "c."+sh)
			os.WriteFile(file, []byte(r.stdout), 0o600)
			args := []string{"-n", file}
			if out, err := exec.Command(path, args...).CombinedOutput(); err != nil {
				t.Errorf("%s -n: %v\n%s", sh, err, out)
			}
		}
	}
	if r := runWith(t, nil, "completion", "tcsh"); r.code != exitUsage {
		t.Fatalf("unknown shell: %+v", r)
	}
	if r := runWith(t, nil, "completion"); r.code != exitUsage {
		t.Fatalf("no shell: %+v", r)
	}
	r := runWith(t, nil, "completion", "bash")
	if !strings.Contains(r.stdout, "complete -o default -F _sternlight sternlight") || !strings.Contains(r.stdout, "events|ev)") {
		t.Fatalf("bash script: %s", r.stdout)
	}
	if !strings.Contains(r.stdout, "--force -o") {
		t.Fatal("-o missing from a download command")
	}
}

func TestBashCompletionWorks(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	script := runWith(t, nil, "completion", "bash").stdout
	file := filepath.Join(t.TempDir(), "c.bash")
	os.WriteFile(file, []byte(script), 0o600)
	complete := func(words ...string) string {
		t.Helper()
		line := strings.Join(words, " ")
		prog := fmt.Sprintf(`source %q; COMP_LINE=%q; COMP_POINT=${#COMP_LINE}; _sternlight; echo "${COMPREPLY[*]}"`, file, line)
		out, err := exec.Command(bash, "--norc", "--noprofile", "-c", prog).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", words, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if got := complete("sternlight", "ev"); got != "events" {
		t.Errorf("group: %q", got)
	}
	if got := complete("sternlight", "--url", "http://x", "events", "wa"); got != "watch" {
		t.Errorf("command after a value flag: %q", got)
	}
	if got := complete("sternlight", "rv", "watch", "--sev"); got != "--severity" {
		t.Errorf("flag via alias: %q", got)
	}
	if got := complete("sternlight", "completion", "fi"); got != "fish" {
		t.Errorf("shell: %q", got)
	}
	if got := complete("sternlight", "--url=http://x:5000", "events", "wa"); got != "watch" {
		t.Errorf("command after --url=...: %q", got)
	}
	if got := complete("sternlight", "events", "watch", "--camera=porch", "--sin"); got != "--since" {
		t.Errorf("flag after --camera=...: %q", got)
	}
	if got := complete("sternlight", "events", ""); !strings.Contains(got, "watch") || !strings.Contains(got, "list") {
		t.Errorf("empty word: %q", got)
	}
}

func TestSystemCheck(t *testing.T) {
	f := newFake(t)
	f.on("GET /version", 200, "0.18.4-abc")
	f.on("GET /profile", 200, `{"username":"viewer1","role":"viewer","allowed_cameras":["porch","drive"]}`)
	f.on("GET /stats", 200, `{"service":{"version":"0.18.4-abc","latest_version":"0.18.5","uptime":3600},"cameras":{}}`)
	r := runWith(t, map[string]string{"FRIGATE_URL": f.srv.URL + "/?x=secret#frag"}, "system", "check")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	for _, want := range []string{"0.18.4-abc", "viewer1", "viewer", "2 (drive, porch)", "0.18.5", "1h0m0s"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("output lacks %q:\n%s", want, r.stdout)
		}
	}
	if strings.Contains(r.stdout, "secret") || strings.Contains(r.stdout, "frag") {
		t.Fatalf("query shown: %s", r.stdout)
	}

	f.on("GET /profile", 401, `{"message":"unauthorized"}`)
	r = f.run(t, "system", "check", "--json")
	if r.code != exitError || !strings.Contains(r.stderr, "login") {
		t.Fatalf("login failure: %+v", r)
	}
	var res checkResult
	if err := json.Unmarshal([]byte(r.stdout), &res); err != nil {
		t.Fatalf("json: %v %s", err, r.stdout)
	}
	if res.OK || res.FailedStep != "login" || res.Version != "0.18.4-abc" {
		t.Fatalf("result %+v", res)
	}

	// A rejected login on the first call still counts as the login step.
	f.on("GET /version", 401, `{"message":"Login failed"}`)
	r = f.run(t, "system", "check", "--json")
	res = checkResult{}
	if err := json.Unmarshal([]byte(r.stdout), &res); err != nil {
		t.Fatalf("json: %v %s", err, r.stdout)
	}
	if r.code != exitError || res.FailedStep != "login" {
		t.Fatalf("401 on connect: %+v %+v", r, res)
	}
}

func TestWatchSinceWindowAndResume(t *testing.T) {
	f := newFake(t)
	st := &stepper{limit: 2}
	now := float64(time.Now().Unix())
	var mu sync.Mutex
	var afters []float64
	f.handle("GET /events", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("in_progress") == "1" {
			writeJSON(w, []any{})
			return
		}
		a, err := strconv.ParseFloat(q.Get("after"), 64)
		if err != nil {
			t.Errorf("after %q: %v", q.Get("after"), err)
		}
		off, _ := strconv.Atoi(q.Get("offset"))
		mu.Lock()
		if off == 0 {
			afters = append(afters, a)
		}
		mu.Unlock()
		var out []any
		if st.get() == 0 {
			// More than one poll's worth: 10 full pages, one second apart.
			for i := 0; i < 100; i++ {
				n := off + i
				out = append(out, ev(fmt.Sprintf("E%04d", n), now-3000+float64(n), fptr(now-2990+float64(n))))
			}
		}
		writeJSON(w, out)
	})
	r := runWatch(t, f, st, "events", "watch", "--since", "1h", "--json")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if n := len(parseLines(t, r.stdout)); n != 2000 {
		t.Fatalf("printed %d lines, want 2000 (new and end for 1000 events)", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(afters) != 3 {
		t.Fatalf("polls: %v", afters)
	}
	// --since 1h reaches back an hour, not just the usual few minutes.
	if d := now - 3600 - afters[0]; d < -5 || d > 5 {
		t.Errorf("first after %v, want about %v", afters[0], now-3600)
	}
	// A full poll makes the next one start where it stopped.
	if afters[1] != now-3000+999 {
		t.Errorf("second after %v, want %v", afters[1], now-3000+999)
	}
	// Then back to the usual window, which never moves back.
	if afters[2] < afters[1] {
		t.Errorf("window moved back: %v", afters)
	}
}

func TestReviewsWatchWarnsWhenCut(t *testing.T) {
	f := newFake(t)
	now := float64(time.Now().Unix())
	f.handle("GET /review", func(w http.ResponseWriter, r *http.Request) {
		var out []any
		for i := 0; i < 1000; i++ {
			out = append(out, map[string]any{"id": fmt.Sprintf("R%d", i), "camera": "porch", "severity": "alert",
				"start_time": now - float64(i), "end_time": now - float64(i) + 1, "data": map[string]any{}})
		}
		writeJSON(w, out)
	})
	r := runWatch(t, f, &stepper{limit: 2}, "reviews", "watch", "--since", "1d", "--type", "new")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if strings.Count(r.stderr, "oldest were left out") != 1 {
		t.Fatalf("stderr: %q", r.stderr)
	}
}
