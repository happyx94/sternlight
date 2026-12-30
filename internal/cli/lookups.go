package cli

import (
	"context"
	"flag"
	"fmt"
	"strings"
	"unicode/utf8"

	frigate "github.com/happyx94/frigate-client-go"
)

func eventsTimeline() *command {
	var (
		camera string
		limit  int
	)
	return &command{
		name:  "timeline",
		args:  "[ID...]",
		short: "show what happened to tracked objects, oldest first: seen, zones, stopped, gone (best with IDs)",
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&camera, "camera", "", "only this camera")
			fs.IntVar(&limit, "limit", 0, "at most this many entries, counted from the oldest (Frigate's default is 100)")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if limit < 0 {
				return usagef("--limit can't be negative")
			}
			if len(args) == 0 && camera == "" {
				return usagef("give one or more event IDs or --camera")
			}
			for _, id := range args {
				if id == "" {
					return usagef("event IDs can't be empty")
				}
			}
			if err := oneCamera(camera); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			entries, err := c.Timeline(cctx, frigate.TimelineQuery{Camera: camera, SourceIDs: args, Limit: limit})
			if err != nil {
				return err
			}
			if entries == nil {
				entries = []frigate.TimelineEntry{}
			}
			if a.json {
				return printJSON(a.env.Stdout, entries)
			}
			t := newTable(a.env.Stdout, "TIME", "CAMERA", "ID", "WHAT", "OBJECT", "DETAIL")
			for _, e := range entries {
				t.row(a.ts(e.Timestamp), e.Camera, e.SourceID, string(e.ClassType), timelineObject(e.Data), timelineDetail(e))
			}
			return t.flush()
		},
	}
}

func timelineObject(d frigate.TimelineData) string {
	if !d.SubLabel.IsZero() {
		return d.Label + " (" + d.SubLabel.Name + ")"
	}
	return d.Label
}

func timelineDetail(e frigate.TimelineEntry) string {
	switch e.ClassType {
	case frigate.TimelineEnteredZone:
		return strings.Join(e.Data.Zones, ",")
	case frigate.TimelineAttribute:
		return strings.Join(e.Data.Attribute, ",")
	}
	if s := score(e.Data.Score); s != "" {
		return "score " + s
	}
	return ""
}

// lookupList prints a list of names, one per line, or a JSON array.
func lookupList(a *app, l []string) error {
	if l == nil {
		l = []string{}
	}
	if a.json {
		return printJSON(a.env.Stdout, l)
	}
	for _, s := range l {
		fmt.Fprintln(a.env.Stdout, clean(s))
	}
	return nil
}

func eventsLabels() *command {
	var camera string
	return &command{
		name:  "labels",
		short: "list the labels that have tracked objects",
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&camera, "camera", "", "only this camera")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 0, "no arguments"); err != nil {
				return err
			}
			if err := oneCamera(camera); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			l, err := c.Labels(cctx, camera)
			if err != nil {
				return err
			}
			return lookupList(a, l)
		},
	}
}

func eventsSubLabels() *command {
	var split bool
	return &command{
		name:  "sublabels",
		short: "list the sub labels in use",
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&split, "split", false, "split names stored together, like \"Alice, Bob\", into one per entry")
		},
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
			l, err := c.SubLabels(cctx, split)
			if err != nil {
				return err
			}
			return lookupList(a, l)
		},
	}
}

func eventsPlates() *command {
	var split bool
	return &command{
		name:  "plates",
		short: "list the recognized license plates in use (Frigate 0.16 and later)",
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&split, "split", false, "split plates stored together into one per entry")
		},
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
			l, err := c.RecognizedLicensePlates(cctx, split)
			if err != nil {
				return err
			}
			return lookupList(a, l)
		},
	}
}

func eventsPlate() *command {
	var sc float64
	return &command{
		name:  "plate",
		args:  "ID PLATE",
		short: "set the recognized license plate of a tracked object (empty PLATE clears it; admin)",
		flags: func(fs *flag.FlagSet) {
			fs.Float64Var(&sc, "score", 0, "score to store with it, 0 to 1")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 2, "an event ID and a plate"); err != nil {
				return err
			}
			if sc < 0 || sc > 1 {
				return usagef("--score is between 0 and 1")
			}
			if args[1] == "" && sc != 0 {
				return usagef("--score needs a plate")
			}
			if utf8.RuneCountInString(args[1]) > 100 {
				return usagef("a plate is at most 100 characters")
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			if err := c.SetRecognizedLicensePlate(cctx, args[0], args[1], sc); err != nil {
				return err
			}
			return a.done(1, "set")
		},
	}
}

// oneCamera rejects a comma list where the API takes a single camera.
func oneCamera(camera string) error {
	if strings.Contains(camera, ",") {
		return usagef("--camera takes one camera here")
	}
	return nil
}
