package cli

import (
	"context"
	"flag"
	"io"
	"strings"

	frigate "github.com/happyx94/frigate-client-go"
)

func reviewsGroup() *group {
	return &group{
		name:     "reviews",
		aliases:  []string{"rv"},
		short:    "alerts and detections: list, watch, show, mark reviewed, clips",
		commands: []*command{reviewsList(), reviewsShow(), reviewsMark(true), reviewsMark(false), reviewsClip(), reviewsWatch()},
	}
}

func reviewsList() *command {
	var (
		cameras, labels, zones listFlag
		tr                     timeRange
		severity               string
		reviewed               triBool
		limit                  int
	)
	return &command{
		name:  "list",
		short: "list review items, newest first (the last 24h unless --after or --before)",
		flags: func(fs *flag.FlagSet) {
			fs.Var(&cameras, "camera", "only these cameras")
			fs.Var(&labels, "label", "only items with these labels")
			fs.Var(&zones, "zone", "only items in these zones")
			tr.register(fs, "started")
			fs.StringVar(&severity, "severity", "", "alert or detection")
			fs.Var(&reviewed, "reviewed", "only reviewed (true) or unreviewed (false) items")
			fs.IntVar(&limit, "limit", 50, "at most this many")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 0, "no arguments"); err != nil {
				return err
			}
			switch frigate.Severity(severity) {
			case "", frigate.SeverityAlert, frigate.SeverityDetection:
			default:
				return usagef("--severity is alert or detection")
			}
			if limit <= 0 {
				return usagef("--limit must be more than 0")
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
			items, err := c.Reviews(cctx, frigate.ReviewsQuery{
				Cameras: cameras, Labels: labels, Zones: zones, Severity: frigate.Severity(severity),
				Reviewed: reviewed.v, After: after, Before: before, Limit: limit,
			})
			if err != nil {
				return err
			}
			if items == nil {
				items = []frigate.ReviewSegment{}
			}
			if a.json {
				return printJSON(a.env.Stdout, items)
			}
			t := newTable(a.env.Stdout, "ID", "CAMERA", "SEVERITY", "OBJECTS", "START", "LENGTH", "ZONES", "REVIEWED")
			for _, r := range items {
				t.row(r.ID, r.Camera, string(r.Severity), objects(r), a.ts(r.StartTime), reviewLength(&r), strings.Join(r.Data.Zones, ","), yesNo(r.HasBeenReviewed))
			}
			return t.flush()
		},
	}
}

func objects(r frigate.ReviewSegment) string {
	o := append([]string{}, r.Data.Objects...)
	o = append(o, r.Data.Audio...)
	return strings.Join(o, ",")
}

func reviewLength(r *frigate.ReviewSegment) string {
	if r.InProgress() {
		return "ongoing"
	}
	return secs(float64(*r.EndTime - r.StartTime))
}

func reviewsShow() *command {
	var byEvent bool
	return &command{
		name:  "show",
		args:  "ID",
		short: "show one review item",
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&byEvent, "event", false, "ID is an event ID; show the review item that holds it")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "a review ID"); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			var r *frigate.ReviewSegment
			if byEvent {
				r, err = c.ReviewForEvent(cctx, args[0])
			} else {
				r, err = c.Review(cctx, args[0])
			}
			if err != nil {
				return err
			}
			if a.json {
				return printJSON(a.env.Stdout, r)
			}
			return kv(a.env.Stdout,
				"id", r.ID,
				"camera", r.Camera,
				"severity", string(r.Severity),
				"start", a.ts(r.StartTime),
				"end", a.tsPtr(r.EndTime),
				"length", reviewLength(r),
				"objects", objects(*r),
				"sub labels", strings.Join(r.Data.SubLabels, ", "),
				"zones", strings.Join(r.Data.Zones, ", "),
				"events", strings.Join(r.Data.Detections, " "),
				"reviewed", yesNo(r.HasBeenReviewed),
			)
		},
	}
}

func reviewsMark(on bool) *command {
	name, short := "mark", "mark review items as reviewed"
	if !on {
		name, short = "unmark", "mark review items as not reviewed"
	}
	return &command{
		name:  name,
		args:  "ID...",
		short: short,
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantSome(args, "one or more review IDs"); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			if on {
				err = c.MarkReviewed(cctx, args...)
			} else {
				err = c.MarkUnreviewed(cctx, args...)
			}
			if err != nil {
				return err
			}
			return a.done(len(args), name+"ed")
		},
	}
}

func reviewsClip() *command {
	var o outFlags
	return &command{
		name:  "clip",
		args:  "ID",
		short: "save the MP4 clip of a review item",
		flags: o.register,
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "a review ID"); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			return a.save(ctx, &o, args[0]+".mp4", func(ctx context.Context) (io.ReadCloser, error) {
				return c.ReviewClip(ctx, args[0])
			})
		},
	}
}
