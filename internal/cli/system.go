package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"sort"
	"time"
)

func systemGroup() *group {
	return &group{
		name:     "system",
		aliases:  []string{"sys"},
		short:    "server version, health stats, running config",
		commands: []*command{systemVersion(), systemStats(), systemConfig()},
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
