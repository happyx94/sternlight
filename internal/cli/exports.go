package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path"
	"time"

	frigate "github.com/happyx94/frigate-client-go"
)

func exportsGroup() *group {
	return &group{
		name:    "exports",
		aliases: []string{"ex"},
		short:   "saved exports: list, start, wait, download, rename, delete",
		commands: []*command{
			exportsList(), exportsShow(), exportsStart(), exportsWait(), exportsDownload(),
			exportsRename(), exportsDelete(),
		},
	}
}

func (a *app) exportRows(w io.Writer, exps []frigate.Export) error {
	if exps == nil {
		exps = []frigate.Export{}
	}
	if a.json {
		return printJSON(w, exps)
	}
	t := newTable(w, "ID", "CAMERA", "NAME", "FROM", "CASE", "STATE")
	for _, e := range exps {
		state := "ready"
		if e.InProgress {
			state = "in progress"
		}
		t.row(e.ID, e.Camera, e.Name, a.ts(e.Date), e.CaseID, state)
	}
	return t.flush()
}

func exportsList() *command {
	var (
		cameras listFlag
		tr      timeRange
		caseID  string
		noCase  bool
	)
	return &command{
		name:  "list",
		short: "list saved exports",
		flags: func(fs *flag.FlagSet) {
			fs.Var(&cameras, "camera", "only these cameras")
			tr.register(fs, "exported ranges that start")
			fs.StringVar(&caseID, "case", "", "only exports in this case")
			fs.BoolVar(&noCase, "no-case", false, "only exports in no case")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 0, "no arguments"); err != nil {
				return err
			}
			if noCase && caseID != "" {
				return usagef("--case and --no-case don't go together")
			}
			after, before, err := tr.parse(a)
			if err != nil {
				return err
			}
			q := frigate.ExportsQuery{CaseID: caseID, Cameras: cameras, After: after, Before: before}
			if noCase {
				q.CaseID = frigate.ExportsUnassigned
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			var exps []frigate.Export
			if q.CaseID == "" && len(q.Cameras) == 0 && after.IsZero() && before.IsZero() {
				exps, err = c.Exports(cctx)
			} else {
				exps, err = c.FindExports(cctx, q)
			}
			if err != nil {
				return err
			}
			return a.exportRows(a.env.Stdout, exps)
		},
	}
}

func exportsShow() *command {
	return &command{
		name:  "show",
		args:  "ID",
		short: "show one export, or the job of one that is still queued",
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "an export ID"); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			e, err := c.Export(cctx, args[0])
			if frigate.IsNotFound(err) {
				// A queued export has no row yet; Frigate 0.18 knows its job.
				if job, jerr := c.ExportJob(cctx, args[0]); jerr == nil && (job.Status == "queued" || job.Status == "running") {
					if a.json {
						return printJSON(a.env.Stdout, job)
					}
					return kv(a.env.Stdout,
						"id", job.ID,
						"camera", job.Camera,
						"name", job.Name,
						"status", job.Status,
						"step", job.CurrentStep,
						"progress", fmt.Sprintf("%.0f%%", job.ProgressPercent),
						"error", job.ErrorMessage,
					)
				}
			}
			if err != nil {
				return err
			}
			if a.json {
				return printJSON(a.env.Stdout, e)
			}
			return kv(a.env.Stdout,
				"id", e.ID,
				"camera", e.Camera,
				"name", e.Name,
				"from", a.ts(e.Date),
				"case", e.CaseID,
				"in progress", yesNo(e.InProgress),
				"video", c.ExportVideoURL(*e),
			)
		},
	}
}

// waitFlags registers --wait and --wait-timeout.
type waitFlags struct {
	wait    bool
	timeout time.Duration
}

func (w *waitFlags) register(fs *flag.FlagSet, withWait bool) {
	if withWait {
		fs.BoolVar(&w.wait, "wait", false, "wait until the export is done")
	}
	fs.DurationVar(&w.timeout, "wait-timeout", 30*time.Minute, "give up waiting after this long")
}

func (a *app) waitExport(ctx context.Context, c *frigate.Client, id string, limit time.Duration) (*frigate.Export, error) {
	wctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	e, err := c.WaitForExport(wctx, id, 2*time.Second)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return nil, fmt.Errorf("export %s not done after %s", id, limit)
	}
	return e, err
}

func exportsStart() *command {
	var (
		start, end, name, caseID string
		timelapse, preview       bool
		w                        waitFlags
		o                        outFlags
		download                 bool
	)
	return &command{
		name:  "start",
		args:  "CAMERA",
		short: "export a camera's footage between two times",
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&start, "start", "", "start time, such as 1h or 2026-12-01 18:30 (required)")
			fs.StringVar(&end, "end", "", "end time (default now)")
			fs.StringVar(&name, "name", "", "name shown in Frigate")
			fs.StringVar(&caseID, "case", "", "put it in this export case (Frigate 0.18, admin)")
			fs.BoolVar(&timelapse, "timelapse", false, "speed it up 25 times")
			fs.BoolVar(&preview, "preview", false, "export the low resolution preview footage")
			w.register(fs, true)
			fs.BoolVar(&download, "download", false, "wait, then save the MP4 (see -o)")
			o.register(fs)
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "a camera name"); err != nil {
				return err
			}
			s, e, err := clipRange(a, start, end)
			if err != nil {
				return err
			}
			if w.timeout <= 0 {
				return usagef("--wait-timeout must be more than 0")
			}
			if !download && (o.path != "" || o.force) {
				return usagef("-o and --force go with --download")
			}
			if download {
				if err := o.check(o.path); err != nil {
					return err
				}
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			id, err := c.StartExport(cctx, args[0], s, e, &frigate.ExportOptions{Name: name, Preview: preview, Timelapse: timelapse, CaseID: caseID})
			cancel()
			if err != nil {
				return err
			}
			if !w.wait && !download {
				if a.json {
					return printJSON(a.env.Stdout, map[string]string{"id": id})
				}
				fmt.Fprintln(a.env.Stdout, id)
				return nil
			}
			exp, err := a.waitExport(ctx, c, id, w.timeout)
			if err != nil {
				return err
			}
			if download {
				return a.save(ctx, &o, exp.ID+".mp4", func(ctx context.Context) (io.ReadCloser, error) {
					return c.ExportVideo(ctx, *exp)
				})
			}
			return a.exportRows(a.env.Stdout, []frigate.Export{*exp})
		},
	}
}

func exportsWait() *command {
	var w waitFlags
	return &command{
		name:  "wait",
		args:  "ID",
		short: "wait until an export is done",
		flags: func(fs *flag.FlagSet) { w.register(fs, false) },
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "an export ID"); err != nil {
				return err
			}
			if w.timeout <= 0 {
				return usagef("--wait-timeout must be more than 0")
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			exp, err := a.waitExport(ctx, c, args[0], w.timeout)
			if err != nil {
				return err
			}
			return a.exportRows(a.env.Stdout, []frigate.Export{*exp})
		},
	}
}

func exportsDownload() *command {
	var (
		o     outFlags
		thumb bool
	)
	return &command{
		name:  "download",
		args:  "ID",
		short: "save the MP4 of a finished export",
		flags: func(fs *flag.FlagSet) {
			o.register(fs)
			fs.BoolVar(&thumb, "thumbnail", false, "save the thumbnail instead of the video")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "an export ID"); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			e, err := c.Export(cctx, args[0])
			cancel()
			if err != nil {
				return err
			}
			if e.InProgress {
				return fmt.Errorf("export %s is still being written; run \"sternlight exports wait %s\" first", e.ID, e.ID)
			}
			if thumb {
				ext := path.Ext(e.ThumbPath)
				if ext == "" {
					ext = ".webp"
				}
				return a.save(ctx, &o, e.ID+ext, func(ctx context.Context) (io.ReadCloser, error) {
					cctx, cancel := a.call(ctx)
					defer cancel()
					return bytesReader(c.ExportThumbnail(cctx, *e))
				})
			}
			return a.save(ctx, &o, e.ID+".mp4", func(ctx context.Context) (io.ReadCloser, error) {
				return c.ExportVideo(ctx, *e)
			})
		},
	}
}

func exportsRename() *command {
	return &command{
		name:  "rename",
		args:  "ID NAME",
		short: "rename an export (admin)",
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 2, "an export ID and a name"); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			if err := c.RenameExport(cctx, args[0], args[1]); err != nil {
				return err
			}
			return a.done(1, "renamed")
		},
	}
}

func exportsDelete() *command {
	var yes bool
	return &command{
		name:  "delete",
		args:  "ID...",
		short: "delete exports and their files (admin)",
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&yes, "yes", false, "confirm the delete")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantSome(args, "one or more export IDs"); err != nil {
				return err
			}
			if !yes {
				return errors.New("delete can't be undone; pass --yes to go ahead")
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			if err := c.DeleteExports(cctx, args...); err != nil {
				return err
			}
			return a.done(len(args), "deleted")
		},
	}
}
