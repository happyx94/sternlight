package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	frigate "github.com/happyx94/frigate-client-go"
)

func systemGroup() *group {
	return &group{
		name:     "system",
		aliases:  []string{"sys"},
		short:    "connection check, server version, health stats, running config",
		commands: []*command{systemCheck(), systemVersion(), systemStats(), systemConfig()},
	}
}

func systemVersion() *command {
	return &command{
		name:  "version",
		short: "print the Frigate version",
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 0, "no arguments"); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			v, err := c.Version(cctx)
			if err != nil {
				return err
			}
			if a.json {
				return printJSON(a.env.Stdout, map[string]string{"version": v})
			}
			fmt.Fprintln(a.env.Stdout, clean(v))
			return nil
		},
	}
}

func systemStats() *command {
	return &command{
		name:  "stats",
		short: "show uptime, detector speed and storage use",
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 0, "no arguments"); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			st, err := c.Stats(cctx)
			if err != nil {
				return err
			}
			if a.json {
				// The whole response, not just the fields shown in the table.
				var buf bytes.Buffer
				if err := json.Indent(&buf, st.Raw, "", "  "); err != nil {
					return err
				}
				buf.WriteByte('\n')
				_, err := a.env.Stdout.Write(buf.Bytes())
				return err
			}
			if err := kv(a.env.Stdout,
				"version", st.Service.Version,
				"latest", st.Service.LatestVersion,
				"uptime", (time.Duration(st.Service.Uptime) * time.Second).String(),
				"cameras", len(st.Cameras),
				"detection fps", fps(st.DetectionFPS),
			); err != nil {
				return err
			}
			if len(st.Detectors) > 0 {
				fmt.Fprintln(a.env.Stdout)
				t := newTable(a.env.Stdout, "DETECTOR", "INFERENCE")
				for _, n := range sortedKeys(st.Detectors) {
					t.row(n, fmt.Sprintf("%.1f ms", st.Detectors[n].InferenceSpeed))
				}
				if err := t.flush(); err != nil {
					return err
				}
			}
			if len(st.Service.Storage) > 0 {
				fmt.Fprintln(a.env.Stdout)
				t := newTable(a.env.Stdout, "MOUNT", "USED", "FREE", "TOTAL", "USE")
				for _, m := range sortedKeys(st.Service.Storage) {
					s := st.Service.Storage[m]
					use := ""
					if s.Total > 0 {
						use = fmt.Sprintf("%.0f%%", s.Used/s.Total*100)
					}
					t.row(m, mib(s.Used), mib(s.Free), mib(s.Total), use)
				}
				return t.flush()
			}
			return nil
		},
	}
}

func mib(f float64) string { return humanBytes(int64(f * 1024 * 1024)) }

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func systemConfig() *command {
	return &command{
		name:  "config",
		short: "print the running config as JSON",
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 0, "no arguments"); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			raw, err := c.Config(cctx)
			if err != nil {
				return err
			}
			var buf bytes.Buffer
			if err := json.Indent(&buf, raw, "", "  "); err != nil {
				return err
			}
			buf.WriteByte('\n')
			_, err = a.env.Stdout.Write(buf.Bytes())
			return err
		},
	}
}

// checkResult is the --json output of "system check".
type checkResult struct {
	OK            bool     `json:"ok"`
	URL           string   `json:"url"`
	Version       string   `json:"version,omitempty"`
	LatencyMS     int64    `json:"latency_ms,omitempty"`
	User          string   `json:"user,omitempty"`
	Role          string   `json:"role,omitempty"`
	Cameras       []string `json:"cameras,omitempty"`
	LatestVersion string   `json:"latest_version,omitempty"`
	UptimeSeconds int64    `json:"uptime_seconds,omitempty"`
	FailedStep    string   `json:"failed_step,omitempty"`
	Error         string   `json:"error,omitempty"`
	pairs         []any
}

func (r *checkResult) add(k string, v any) { r.pairs = append(r.pairs, k, v) }

// displayURL drops anything after the path, which could hold a secret.
func displayURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "(not a valid URL)"
	}
	u.User, u.RawQuery, u.Fragment, u.RawFragment, u.ForceQuery = nil, "", "", "", false
	return u.String()
}

func systemCheck() *command {
	return &command{
		name:  "check",
		short: "check the URL, TLS and login, and print who you are logged in as",
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 0, "no arguments"); err != nil {
				return err
			}
			res := &checkResult{URL: displayURL(a.baseURL())}
			res.add("url", res.URL)
			finish := func(step string, err error) error {
				if err != nil {
					res.FailedStep, res.Error = step, clean(err.Error())
				} else {
					res.OK = true
				}
				if a.json {
					if perr := printJSON(a.env.Stdout, res); perr != nil {
						return perr
					}
				} else {
					if err != nil {
						res.add(step, "FAILED")
					}
					if perr := kv(a.env.Stdout, res.pairs...); perr != nil {
						return perr
					}
				}
				if err != nil {
					return fmt.Errorf("%s: %w", step, err)
				}
				return nil
			}
			c, err := a.api()
			if err != nil {
				return finish("setup", err)
			}

			// /api/version is public on both ports, so it tests the network
			// and TLS on their own.
			cctx, cancel := a.call(ctx)
			t0 := time.Now()
			v, err := c.Version(cctx)
			cancel()
			if err != nil {
				// With a user set, the client logs in before its first call,
				// so a bad password shows up here.
				if isAuthErr(err) {
					return finish("login", err)
				}
				return finish("connect", err)
			}
			res.Version = strings.TrimSpace(v)
			res.LatencyMS = time.Since(t0).Milliseconds()
			res.add("version", res.Version)
			res.add("latency", fmt.Sprintf("%d ms", res.LatencyMS))

			// /api/profile needs a login on 8971.
			var prof struct {
				Username       string   `json:"username"`
				Role           string   `json:"role"`
				AllowedCameras []string `json:"allowed_cameras"`
			}
			cctx, cancel = a.call(ctx)
			err = c.GetJSON(cctx, "/profile", nil, &prof)
			cancel()
			if err != nil {
				return finish("login", err)
			}
			sort.Strings(prof.AllowedCameras)
			res.User, res.Role, res.Cameras = prof.Username, prof.Role, prof.AllowedCameras
			res.add("user", res.User)
			res.add("role", res.Role)
			if len(res.Cameras) == 0 {
				res.add("cameras", "0")
			} else {
				res.add("cameras", fmt.Sprintf("%d (%s)", len(res.Cameras), strings.Join(res.Cameras, ", ")))
			}

			cctx, cancel = a.call(ctx)
			st, err := c.Stats(cctx)
			cancel()
			if err != nil {
				return finish("stats", err)
			}
			res.LatestVersion = st.Service.LatestVersion
			res.UptimeSeconds = int64(st.Service.Uptime)
			if res.LatestVersion != "" && res.LatestVersion != "disabled" {
				res.add("latest", res.LatestVersion)
			}
			res.add("uptime", (time.Duration(res.UptimeSeconds) * time.Second).String())
			return finish("", nil)
		},
	}
}

func isAuthErr(err error) bool {
	var ae *frigate.APIError
	return errors.As(err, &ae) && (ae.StatusCode == http.StatusUnauthorized || ae.StatusCode == http.StatusForbidden)
}
