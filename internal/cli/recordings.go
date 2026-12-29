package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	frigate "github.com/happyx94/frigate-client-go"
)

func recordingsGroup() *group {
	return &group{
		name:     "recordings",
		aliases:  []string{"rec"},
		short:    "recorded footage: segments, hours per day, gaps, clips",
		commands: []*command{recordingsList(), recordingsSummary(), recordingsGaps(), recordingsClip()},
	}
}

func recordingsList() *command {
	var tr timeRange
	return &command{
		name:  "list",
		args:  "CAMERA",
		short: "list recording segments, oldest first (the last hour unless --after)",
		flags: func(fs *flag.FlagSet) { tr.register(fs, "segments that end") },
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "a camera name"); err != nil {
				return err
			}
			after, before, err := tr.parse(a)
			if err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			segs, err := c.Recordings(cctx, args[0], after, before)
			if err != nil {
				return err
			}
			if segs == nil {
				segs = []frigate.Recording{}
			}
			if a.json {
				return printJSON(a.env.Stdout, segs)
			}
			t := newTable(a.env.Stdout, "START", "END", "LENGTH", "SIZE", "MOTION", "OBJECTS")
			for _, s := range segs {
				t.row(a.ts(s.StartTime), a.ts(s.EndTime), secs(s.Duration), fmt.Sprintf("%.1f MiB", s.SegmentSize), fmt.Sprintf("%.0f", s.Motion), fmt.Sprintf("%.0f", s.Objects))
			}
			return t.flush()
		},
	}
}

// zoneName is the IANA zone for day boundaries: --tz, then TZ, then UTC.
func (a *app) zoneName(flagTZ string) (string, error) {
	tz := flagTZ
	if tz == "" && !a.utc {
		if tz = localZone(a.getenv("TZ")); tz == "" {
			return "UTC", nil
		}
	}
	if tz == "" {
		return "UTC", nil
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return "", usagef("unknown time zone %q: want an IANA name such as Europe/Berlin", tz)
	}
	return tz, nil
}

func recordingsSummary() *command {
	var tz string
	return &command{
		name:  "summary",
		args:  "CAMERA",
		short: "show which hours of each day have recordings",
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&tz, "tz", "", "IANA time zone for days and hours (default $TZ, else UTC)")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "a camera name"); err != nil {
				return err
			}
			zone, err := a.zoneName(tz)
			if err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			days, err := c.RecordingsSummary(cctx, args[0], zone)
			if err != nil {
				return err
			}
			if days == nil {
				days = []frigate.RecordingSummaryDay{}
			}
			if a.json {
				return printJSON(a.env.Stdout, days)
			}
			t := newTable(a.env.Stdout, "DAY", "HOURS", "RECORDED", "EVENTS")
			for _, d := range days {
				var total float64
				hours := make([]string, 0, len(d.Hours))
				for i := len(d.Hours) - 1; i >= 0; i-- {
					hours = append(hours, d.Hours[i].Hour)
					total += d.Hours[i].Duration
				}
				t.row(d.Day, compactHours(hours), secs(total), d.Events)
			}
			return t.flush()
		},
	}
}

// compactHours turns ["00","01","02","05"] into "00-02,05".
func compactHours(h []string) string {
	var out []string
	for i := 0; i < len(h); {
		j := i
		for j+1 < len(h) && atoi2(h[j+1]) == atoi2(h[j])+1 {
			j++
		}
		if j > i {
			out = append(out, h[i]+"-"+h[j])
		} else {
			out = append(out, h[i])
		}
		i = j + 1
	}
	return strings.Join(out, ",")
}

func atoi2(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return -100
		}
		n = n*10 + int(r-'0')
	}
	return n
}

func recordingsGaps() *command {
	var (
		cameras listFlag
		tr      timeRange
		scale   time.Duration
	)
	return &command{
		name:  "gaps",
		short: "list time ranges with no recordings (the last hour unless --after)",
		flags: func(fs *flag.FlagSet) {
			fs.Var(&cameras, "camera", "only these cameras (default all)")
			tr.register(fs, "gaps")
			fs.DurationVar(&scale, "scale", 0, "check in steps of this size (Frigate's default is 30s)")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 0, "no arguments"); err != nil {
				return err
			}
			after, before, err := tr.parse(a)
			if err != nil {
				return err
			}
			if scale < 0 {
				return usagef("--scale can't be negative")
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			gaps, err := c.RecordingGaps(cctx, cameras, after, before, scale)
			if err != nil {
				return err
			}
			if gaps == nil {
				gaps = []frigate.RecordingGap{}
			}
			if a.json {
				return printJSON(a.env.Stdout, gaps)
			}
			t := newTable(a.env.Stdout, "START", "END", "LENGTH")
			for _, g := range gaps {
				t.row(a.ts(g.StartTime), a.ts(g.EndTime), secs(float64(g.EndTime-g.StartTime)))
			}
			return t.flush()
		},
	}
}

func recordingsClip() *command {
	var (
		o          outFlags
		start, end string
	)
	return &command{
		name:  "clip",
		args:  "CAMERA",
		short: "save an MP4 of a camera's recordings between two times",
		flags: func(fs *flag.FlagSet) {
			o.register(fs)
			fs.StringVar(&start, "start", "", "start time, such as 10m or 2026-12-01 18:30 (required)")
			fs.StringVar(&end, "end", "", "end time (default now)")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "a camera name"); err != nil {
				return err
			}
			s, e, err := clipRange(a, start, end)
			if err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			def := fmt.Sprintf("%s-%s.mp4", args[0], s.In(a.loc()).Format("20060102-150405"))
			return a.save(ctx, &o, def, func(ctx context.Context) (io.ReadCloser, error) {
				return c.RecordingClip(ctx, args[0], s, e)
			})
		},
	}
}

// clipRange parses --start and --end; end defaults to now.
func clipRange(a *app, start, end string) (s, e time.Time, err error) {
	if start == "" {
		return s, e, usagef("--start is required")
	}
	if s, err = parseAgo(start, a.now(), a.loc()); err != nil {
		return s, e, usagef("--start: %v", err)
	}
	e = a.now()
	if end != "" {
		if e, err = parseAgo(end, a.now(), a.loc()); err != nil {
			return s, e, usagef("--end: %v", err)
		}
	}
	if !e.After(s) {
		return s, e, usagef("--end must be later than --start")
	}
	return s, e, nil
}

// localZone names the local IANA zone from TZ (a leading ":" allowed) or the
// /etc/localtime link, or returns "" when neither gives a usable name.
func localZone(env string) string {
	tz := strings.TrimPrefix(env, ":")
	if tz == "" {
		if l, err := os.Readlink("/etc/localtime"); err == nil {
			if i := strings.LastIndex(l, "zoneinfo/"); i >= 0 {
				tz = l[i+len("zoneinfo/"):]
			}
		}
	}
	if tz == "" || tz == "Local" {
		return ""
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return ""
	}
	return tz
}
