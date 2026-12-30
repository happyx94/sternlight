package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	frigate "github.com/happyx94/frigate-client-go"
)

func eventsGroup() *group {
	return &group{
		name:    "events",
		aliases: []string{"ev"},
		short:   "tracked objects: list, watch, show, timeline, media, labels, plates, delete",
		commands: []*command{
			eventsList(), eventsShow(), eventsSnapshot(), eventsThumbnail(), eventsClip(),
			eventsTimeline(), eventsRetain(true), eventsRetain(false), eventsDescribe(), eventsSubLabel(), eventsPlate(),
			eventsLabels(), eventsSubLabels(), eventsPlates(), eventsCreate(), eventsEnd(), eventsDelete(), eventsWatch(),
		},
	}
}

// timeRange registers --after and --before.
type timeRange struct{ after, before string }

func (r *timeRange) register(fs *flag.FlagSet, what string) {
	fs.StringVar(&r.after, "after", "", what+" after this time, such as 2h or 2026-12-01")
	fs.StringVar(&r.before, "before", "", what+" before this time")
}

func (r *timeRange) parse(a *app) (after, before time.Time, err error) {
	if r.after != "" {
		if after, err = parseAgo(r.after, a.now(), a.loc()); err != nil {
			return after, before, usagef("--after: %v", err)
		}
	}
	if r.before != "" {
		if before, err = parseAgo(r.before, a.now(), a.loc()); err != nil {
			return after, before, usagef("--before: %v", err)
		}
	}
	if !after.IsZero() && !before.IsZero() && !before.After(after) {
		return after, before, usagef("--before must be later than --after")
	}
	return after, before, nil
}

func eventsList() *command {
	var (
		cameras, labels, subLabels, zones listFlag
		tr                                timeRange
		limit                             int
		minScore                          float64
		hasClip, hasSnapshot, inProgress  triBool
		retained                          bool
		sortBy                            string
	)
	return &command{
		name:  "list",
		short: "list tracked objects, newest first",
		flags: func(fs *flag.FlagSet) {
			fs.Var(&cameras, "camera", "only these cameras (repeat or comma list)")
			fs.Var(&labels, "label", "only these labels, such as person,car")
			fs.Var(&subLabels, "sub-label", "only these sub labels")
			fs.Var(&zones, "zone", "only objects that entered these zones")
			tr.register(fs, "started")
			fs.IntVar(&limit, "limit", 50, "at most this many")
			fs.Float64Var(&minScore, "min-score", 0, "only objects with at least this score (0 to 1)")
			fs.Var(&hasClip, "has-clip", "only objects with (true) or without (false) a clip")
			fs.Var(&hasSnapshot, "has-snapshot", "only objects with or without a snapshot")
			fs.Var(&inProgress, "in-progress", "only objects still tracked (true) or ended (false)")
			fs.BoolVar(&retained, "retained", false, "only objects kept with retain")
			fs.StringVar(&sortBy, "sort", "", "date_desc (default), date_asc, score_desc or score_asc")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 0, "no arguments"); err != nil {
				return err
			}
			if limit <= 0 {
				return usagef("--limit must be more than 0")
			}
			if minScore < 0 || minScore > 1 {
				return usagef("--min-score is between 0 and 1")
			}
			after, before, err := tr.parse(a)
			if err != nil {
				return err
			}
			q := frigate.EventsQuery{
				Cameras: cameras, Labels: labels, SubLabels: subLabels, Zones: zones,
				After: after, Before: before, Limit: limit, MinScore: minScore,
				HasClip: hasClip.v, HasSnapshot: hasSnapshot.v, InProgress: inProgress.v,
				Sort: sortBy,
			}
			if retained {
				q.Favorites = frigate.Bool(true)
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			evs, err := c.Events(cctx, q)
			if err != nil {
				return err
			}
			if evs == nil {
				evs = []frigate.Event{}
			}
			if a.json {
				return printJSON(a.env.Stdout, evs)
			}
			t := newTable(a.env.Stdout, "ID", "CAMERA", "LABEL", "SCORE", "START", "LENGTH", "ZONES", "MEDIA")
			for _, e := range evs {
				t.row(e.ID, e.Camera, label(e), score(e.Data.TopScore), a.ts(e.StartTime), length(&e), strings.Join(e.Zones, ","), media(e))
			}
			return t.flush()
		},
	}
}

func label(e frigate.Event) string {
	if e.SubLabel != "" {
		return e.Label + " (" + e.SubLabel + ")"
	}
	return e.Label
}

func score(f float64) string {
	if f <= 0 {
		return ""
	}
	return strconv.Itoa(int(f*100+0.5)) + "%"
}

func length(e *frigate.Event) string {
	if e.InProgress() {
		return "ongoing"
	}
	return e.Duration().Round(time.Second).String()
}

func media(e frigate.Event) string {
	var m []string
	if e.HasSnapshot {
		m = append(m, "snapshot")
	}
	if e.HasClip {
		m = append(m, "clip")
	}
	if e.RetainIndefinitely {
		m = append(m, "retained")
	}
	return strings.Join(m, ",")
}

func eventsShow() *command {
	return &command{
		name:  "show",
		args:  "ID",
		short: "show one tracked object",
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "an event ID"); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			e, err := c.Event(cctx, args[0])
			if err != nil {
				return err
			}
			if a.json {
				return printJSON(a.env.Stdout, e)
			}
			pairs := []any{
				"id", e.ID,
				"camera", e.Camera,
				"label", e.Label,
				"sub label", e.SubLabel,
				"score", score(e.Data.Score),
				"top score", score(e.Data.TopScore),
				"start", a.ts(e.StartTime),
				"end", a.tsPtr(e.EndTime),
				"length", length(e),
				"zones", strings.Join(e.Zones, ", "),
				"snapshot", yesNo(e.HasSnapshot),
				"clip", yesNo(e.HasClip),
				"retained", yesNo(e.RetainIndefinitely),
			}
			if e.Data.RecognizedLicensePlate != "" {
				pairs = append(pairs, "plate", e.Data.RecognizedLicensePlate)
			}
			if e.Data.Description != "" {
				pairs = append(pairs, "description", e.Data.Description)
			}
			return kv(a.env.Stdout, pairs...)
		},
	}
}

func eventsSnapshot() *command {
	var (
		o                 outFlags
		bbox, stamp, crop bool
		height, quality   int
	)
	return &command{
		name:  "snapshot",
		args:  "ID",
		short: "save the best JPEG snapshot of a tracked object",
		flags: func(fs *flag.FlagSet) {
			o.register(fs)
			fs.BoolVar(&bbox, "bbox", false, "draw the bounding box")
			fs.BoolVar(&stamp, "timestamp", false, "draw the timestamp")
			fs.BoolVar(&crop, "crop", false, "crop to the object")
			fs.IntVar(&height, "height", 0, "resize to this height in pixels")
			fs.IntVar(&quality, "quality", 0, "JPEG quality, 1 to 100")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "an event ID"); err != nil {
				return err
			}
			if quality < 0 || quality > 100 || height < 0 {
				return usagef("--quality is 1 to 100 and --height can't be negative")
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			opt := &frigate.SnapshotOptions{BoundingBox: bbox, Timestamp: stamp, Crop: crop, Height: height, Quality: quality}
			return a.save(ctx, &o, args[0]+".jpg", func(ctx context.Context) (io.ReadCloser, error) {
				cctx, cancel := a.call(ctx)
				defer cancel()
				return bytesReader(c.EventSnapshot(cctx, args[0], opt))
			})
		},
	}
}

func eventsThumbnail() *command {
	var (
		o   outFlags
		ext string
	)
	return &command{
		name:  "thumbnail",
		args:  "ID",
		short: "save the small thumbnail of a tracked object",
		flags: func(fs *flag.FlagSet) {
			o.register(fs)
			fs.StringVar(&ext, "format", "webp", "webp, jpg or png")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "an event ID"); err != nil {
				return err
			}
			switch ext {
			case "webp", "jpg", "png":
			default:
				return usagef("--format is webp, jpg or png")
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			return a.save(ctx, &o, args[0]+"."+ext, func(ctx context.Context) (io.ReadCloser, error) {
				cctx, cancel := a.call(ctx)
				defer cancel()
				return bytesReader(c.EventThumbnail(cctx, args[0], ext))
			})
		},
	}
}

func eventsClip() *command {
	var o outFlags
	return &command{
		name:  "clip",
		args:  "ID",
		short: "save the MP4 clip of a tracked object",
		flags: o.register,
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "an event ID"); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			return a.save(ctx, &o, args[0]+".mp4", func(ctx context.Context) (io.ReadCloser, error) {
				return c.EventClip(ctx, args[0])
			})
		},
	}
}

func eventsRetain(on bool) *command {
	name, short := "retain", "keep tracked objects until unretained"
	if !on {
		name, short = "unretain", "let tracked objects expire again"
	}
	return &command{
		name:  name,
		args:  "ID...",
		short: short,
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantSome(args, "one or more event IDs"); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			for _, id := range args {
				cctx, cancel := a.call(ctx)
				err := c.RetainEvent(cctx, id, on)
				cancel()
				if err != nil {
					return fmt.Errorf("%s: %w", id, err)
				}
			}
			return a.done(len(args), name)
		},
	}
}

// done reports how many items a write touched.
func (a *app) done(n int, verb string) error {
	if a.json {
		return printJSON(a.env.Stdout, map[string]any{"ok": true, "count": n})
	}
	fmt.Fprintf(a.env.Stdout, "%s: %d\n", verb, n)
	return nil
}

func eventsDescribe() *command {
	return &command{
		name:  "describe",
		args:  "ID TEXT",
		short: "set the description of a tracked object",
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 2, "an event ID and the text"); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			if err := c.SetDescription(cctx, args[0], args[1]); err != nil {
				return err
			}
			return a.done(1, "described")
		},
	}
}

func eventsSubLabel() *command {
	var sc float64
	return &command{
		name:  "sublabel",
		args:  "ID NAME",
		short: "set the sub label of a tracked object (empty NAME clears it)",
		flags: func(fs *flag.FlagSet) {
			fs.Float64Var(&sc, "score", 0, "score to store with it, 0 to 1")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 2, "an event ID and a name"); err != nil {
				return err
			}
			if sc < 0 || sc > 1 {
				return usagef("--score is between 0 and 1")
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			if err := c.SetSubLabel(cctx, args[0], args[1], sc); err != nil {
				return err
			}
			return a.done(1, "labeled")
		},
	}
}

func eventsCreate() *command {
	var (
		subLabel    string
		sc          float64
		dur, pre    time.Duration
		open, norec bool
	)
	return &command{
		name:  "create",
		args:  "CAMERA LABEL",
		short: "start a manual event, for example from a doorbell or a script",
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&subLabel, "sub-label", "", "sub label")
			fs.Float64Var(&sc, "score", 0, "score, 0 to 1")
			fs.DurationVar(&dur, "duration", 0, "how long it lasts (Frigate's default is 30s)")
			fs.BoolVar(&open, "open", false, "keep it going until \"events end\"")
			fs.DurationVar(&pre, "pre-capture", 0, "video to keep from before now")
			fs.BoolVar(&norec, "no-recording", false, "don't keep a recording for it")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 2, "a camera and a label"); err != nil {
				return err
			}
			if sc < 0 || sc > 1 {
				return usagef("--score is between 0 and 1")
			}
			if dur < 0 || pre < 0 {
				return usagef("durations can't be negative")
			}
			if open && dur > 0 {
				return usagef("--open and --duration don't go together")
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			id, err := c.CreateEvent(cctx, args[0], args[1], &frigate.CreateEventOptions{
				SubLabel: subLabel, Score: sc, Duration: dur, Open: open, PreCapture: pre, SkipRecording: norec,
			})
			if err != nil {
				return err
			}
			if a.json {
				return printJSON(a.env.Stdout, map[string]string{"id": id})
			}
			fmt.Fprintln(a.env.Stdout, id)
			return nil
		},
	}
}

func eventsEnd() *command {
	var at string
	return &command{
		name:  "end",
		args:  "ID",
		short: "end a manual event",
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&at, "at", "", "end time (default now)")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "an event ID"); err != nil {
				return err
			}
			var end time.Time
			if at != "" {
				var err error
				if end, err = parseAgo(at, a.now(), a.loc()); err != nil {
					return usagef("--at: %v", err)
				}
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			if err := c.EndEvent(cctx, args[0], end); err != nil {
				return err
			}
			return a.done(1, "ended")
		},
	}
}

func eventsDelete() *command {
	var yes bool
	return &command{
		name:  "delete",
		args:  "ID...",
		short: "delete tracked objects with their snapshots and clips",
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&yes, "yes", false, "confirm the delete")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantSome(args, "one or more event IDs"); err != nil {
				return err
			}
			if !yes {
				return errors.New("delete can't be undone; pass --yes to go ahead")
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			for i, id := range args {
				cctx, cancel := a.call(ctx)
				err := c.DeleteEvent(cctx, id)
				cancel()
				if err != nil {
					return fmt.Errorf("%s (deleted %d of %d before it): %w", id, i, len(args), err)
				}
			}
			return a.done(len(args), "deleted")
		},
	}
}
