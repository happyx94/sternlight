package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	frigate "github.com/happyx94/frigate-client-go"
)

func reviewsGroup() *group {
	return &group{
		name:     "reviews",
		aliases:  []string{"rv"},
		short:    "alerts and detections: list, watch, show, summary, mark reviewed, clips, delete",
		commands: []*command{reviewsList(), reviewsShow(), reviewsSummary(), reviewsMark(true), reviewsMark(false), reviewsClip(), reviewsDelete(), reviewsWatch()},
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
	var (
		o       outFlags
		padding time.Duration
	)
	return &command{
		name:  "clip",
		args:  "ID",
		short: "save the MP4 clip of a review item",
		flags: func(fs *flag.FlagSet) {
			o.register(fs)
			fs.DurationVar(&padding, "padding", 0, "also include this much before the start and after the end, such as 5s (an ongoing item runs to now)")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "a review ID"); err != nil {
				return err
			}
			if padding < 0 {
				return usagef("--padding can't be negative")
			}
			def := args[0] + ".mp4"
			target := o.path
			if target == "" {
				target = safeName(def)
			}
			if err := o.check(target); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			r, err := c.Review(cctx, args[0])
			cancel()
			if err != nil {
				return err
			}
			start, end := reviewClipRange(r, padding, a.now())
			if !end.After(start) {
				return fmt.Errorf("review item %s has no length, so there is no clip", args[0])
			}
			// Frigate 0.18 has /review/{id}/clip.mp4, but it only cuts the same range
			// from the camera's recordings. Asking for the range directly works on
			// 0.14 and later too.
			return a.save(ctx, &o, def, func(ctx context.Context) (io.ReadCloser, error) {
				return c.RecordingClip(ctx, r.Camera, start, end)
			})
		},
	}
}

// reviewClipRange returns the recording range Frigate's own review clip uses:
// start to end widened by padding, and up to now while the item is ongoing.
// Both ends are widened to whole seconds: Frigate 0.14 only matches the clip
// route when both times are whole or both have a fraction, and Frigate cuts
// on whole seconds anyway.
func reviewClipRange(r *frigate.ReviewSegment, padding time.Duration, now time.Time) (start, end time.Time) {
	start = r.StartTime.Time().Add(-padding)
	if r.InProgress() {
		end = now
		if !end.After(start) {
			// this clock is behind Frigate's; recordings past the end are ignored
			end = start.Add(time.Minute)
		}
	} else {
		end = r.EndTime.Time().Add(padding)
	}
	start = start.Truncate(time.Second)
	if t := end.Truncate(time.Second); !t.Equal(end) {
		end = t.Add(time.Second)
	}
	return start, end
}

func reviewsSummary() *command {
	var (
		cameras, labels, zones listFlag
		tz                     string
		days                   int
	)
	return &command{
		name:  "summary",
		short: "count alerts and detections, total and unreviewed (for you), for the last 24h and each day",
		flags: func(fs *flag.FlagSet) {
			fs.Var(&cameras, "camera", "only these cameras")
			fs.Var(&labels, "label", "only these labels (audio labels count in the 24h row only)")
			fs.Var(&zones, "zone", "only these zones (Frigate applies this to the 24h row only)")
			fs.StringVar(&tz, "tz", "", "IANA time zone for where days begin (default $TZ, else UTC)")
			fs.IntVar(&days, "days", 14, "show at most this many days, newest first, in the table and --json (0 for all)")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 0, "no arguments"); err != nil {
				return err
			}
			if days < 0 {
				return usagef("--days can't be negative")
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
			s, err := c.ReviewSummary(cctx, frigate.ReviewSummaryQuery{Cameras: cameras, Labels: labels, Zones: zones, Timezone: zone})
			if err != nil {
				return err
			}
			if days > 0 && len(s.Days) > days {
				s.Days = s.Days[:days]
			}
			if a.json {
				return printJSON(a.env.Stdout, s)
			}
			t := newTable(a.env.Stdout, "DAY", "ALERTS", "NEW_ALERTS", "DETECTIONS", "NEW_DETECTIONS")
			counts := func(day string, c frigate.ReviewCounts) {
				t.row(day, c.TotalAlert, unreviewed(c.TotalAlert, c.ReviewedAlert), c.TotalDetection, unreviewed(c.TotalDetection, c.ReviewedDetection))
			}
			counts("24h", s.Last24Hours)
			for _, d := range s.Days {
				counts(d.Day, d.ReviewCounts)
			}
			return t.flush()
		},
	}
}

func unreviewed(total, reviewed int) int {
	if reviewed >= total {
		return 0
	}
	return total - reviewed
}

func reviewsDelete() *command {
	var yes bool
	return &command{
		name:  "delete",
		args:  "ID...",
		short: "delete review items and the recordings they cover, for every user (admin)",
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&yes, "yes", false, "confirm the delete")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantSome(args, "one or more review IDs"); err != nil {
				return err
			}
			ids := []string{}
			seen := map[string]bool{}
			for _, id := range args {
				if id == "" {
					return usagef("review IDs can't be empty")
				}
				if !seen[id] {
					seen[id] = true
					ids = append(ids, id)
				}
			}
			if !yes {
				return errors.New("this also deletes the camera's recordings for those times and can't be undone; pass --yes to go ahead")
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			// Frigate ignores unknown IDs and writes an in-progress item back, so check each one first
			// and delete nothing unless all of them can go.
			for _, id := range ids {
				cctx, cancel := a.call(ctx)
				r, err := c.Review(cctx, id)
				cancel()
				if err != nil {
					return fmt.Errorf("%s (nothing deleted): %w", id, err)
				}
				if r.InProgress() {
					return fmt.Errorf("%s is still in progress and Frigate would write it back; try again once it ends (nothing deleted)", id)
				}
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			if err := c.DeleteReviews(cctx, ids...); err != nil {
				return fmt.Errorf("delete reviews: %w", err)
			}
			return a.done(len(ids), "deleted")
		},
	}
}
