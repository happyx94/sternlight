package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	frigate "github.com/happyx94/frigate-client-go"
)

func casesGroup() *group {
	return &group{
		name:     "cases",
		short:    "export cases (Frigate 0.18): list, create, edit, assign, archive, delete",
		commands: []*command{casesList(), casesShow(), casesCreate(), casesEdit(), casesAssign(), casesArchive(), casesDelete()},
	}
}

func casesList() *command {
	return &command{
		name:  "list",
		short: "list export cases",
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
			cases, err := c.ExportCases(cctx)
			if err != nil {
				return err
			}
			if cases == nil {
				cases = []frigate.ExportCase{}
			}
			if a.json {
				return printJSON(a.env.Stdout, cases)
			}
			t := newTable(a.env.Stdout, "ID", "NAME", "CREATED", "DESCRIPTION")
			for _, k := range cases {
				t.row(k.ID, k.Name, a.ts(k.CreatedAt), k.Description)
			}
			return t.flush()
		},
	}
}

func casesShow() *command {
	return &command{
		name:  "show",
		args:  "ID",
		short: "show a case and its exports",
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "a case ID"); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			k, err := c.ExportCase(cctx, args[0])
			if err != nil {
				return err
			}
			exps, err := c.FindExports(cctx, frigate.ExportsQuery{CaseID: k.ID})
			if err != nil {
				return err
			}
			if exps == nil {
				exps = []frigate.Export{}
			}
			if a.json {
				return printJSON(a.env.Stdout, struct {
					*frigate.ExportCase
					Exports []frigate.Export `json:"exports"`
				}{k, exps})
			}
			if err := kv(a.env.Stdout,
				"id", k.ID,
				"name", k.Name,
				"description", k.Description,
				"created", a.ts(k.CreatedAt),
				"updated", a.ts(k.UpdatedAt),
				"exports", len(exps),
			); err != nil {
				return err
			}
			if len(exps) == 0 {
				return nil
			}
			fmt.Fprintln(a.env.Stdout)
			return a.exportRows(a.env.Stdout, exps)
		},
	}
}

func casesCreate() *command {
	var desc string
	return &command{
		name:  "create",
		args:  "NAME",
		short: "create an export case (admin)",
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&desc, "description", "", "description")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "a case name"); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			k, err := c.CreateExportCase(cctx, args[0], desc)
			if err != nil {
				return err
			}
			if a.json {
				return printJSON(a.env.Stdout, k)
			}
			fmt.Fprintln(a.env.Stdout, k.ID)
			return nil
		},
	}
}

func casesEdit() *command {
	var name, desc optString
	return &command{
		name:  "edit",
		args:  "ID",
		short: "change a case's name or description (admin)",
		flags: func(fs *flag.FlagSet) {
			fs.Var(&name, "name", "new name")
			fs.Var(&desc, "description", "new description (empty clears it)")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "a case ID"); err != nil {
				return err
			}
			if name.v == nil && desc.v == nil {
				return usagef("nothing to change: pass --name or --description")
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			if err := c.UpdateExportCase(cctx, args[0], frigate.ExportCaseUpdate{Name: name.v, Description: desc.v}); err != nil {
				return err
			}
			return a.done(1, "updated")
		},
	}
}

// optString is a string flag that knows whether it was given.
type optString struct{ v *string }

func (o *optString) String() string {
	if o == nil || o.v == nil {
		return ""
	}
	return *o.v
}

func (o *optString) Set(s string) error {
	o.v = &s
	return nil
}

func casesAssign() *command {
	return &command{
		name:  "assign",
		args:  "CASE-ID EXPORT-ID...",
		short: "move exports into a case (admin)",
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if len(args) < 2 {
				return usagef("want a case ID and one or more export IDs")
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			if err := c.AssignExports(cctx, args[0], args[1:]...); err != nil {
				return err
			}
			return a.done(len(args)-1, "assigned")
		},
	}
}

func casesArchive() *command {
	var o outFlags
	return &command{
		name:  "archive",
		args:  "ID",
		short: "save all of a case's exports as one zip file",
		flags: o.register,
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "a case ID"); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			return a.save(ctx, &o, "case-"+args[0]+".zip", func(ctx context.Context) (io.ReadCloser, error) {
				return c.ExportCaseArchive(ctx, args[0])
			})
		},
	}
}

func casesDelete() *command {
	var yes, withExports bool
	return &command{
		name:  "delete",
		args:  "ID",
		short: "delete a case; its exports stay unless --with-exports (admin)",
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&yes, "yes", false, "confirm the delete")
			fs.BoolVar(&withExports, "with-exports", false, "delete the case's exports and files too")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "a case ID"); err != nil {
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
			if err := c.DeleteExportCase(cctx, args[0], withExports); err != nil {
				return err
			}
			return a.done(1, "deleted")
		},
	}
}
