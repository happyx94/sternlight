package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	frigate "github.com/happyx94/frigate-client-go"
)

// Watching polls the REST API instead of the websocket, so it works on both
// ports, through any proxy and with every login mode the other commands take.
//
// Each poll asks for items that started in the last few minutes plus anything
// still in progress, and remembers which IDs it has already reported. On
// startup it takes a quiet first look so only items that show up after the
// watch begins get printed, unless --since asks for older ones.

const (
	watchWindow     = 5 * time.Minute // look-back on each poll; covers late inserts and clock skew
	watchPage       = 100
	watchMaxPages   = 10
	watchMaxBackoff = time.Minute
)

// watchItem is one event or review item as the watcher sees it.
type watchItem struct {
	id    string
	start float64
	end   float64 // 0 while in progress
	ended bool
	v     any    // the full object, for --json
	line  string // human summary after the time and type
}

// listResult is one poll's worth of items.
type listResult struct {
	items []watchItem
	// full means the server had more matches than one poll fetches. With
	// resumeAt set, the next poll picks up from that start time; without it
	// the oldest matches were left out.
	full     bool
	resumeAt float64
}

type watchSource struct {
	kind string // "event" or "review"
	// list returns items that started after `after` plus every item still in
	// progress. Order doesn't matter.
	list func(ctx context.Context, after time.Time) (listResult, error)
	// one fetches a single item; a deleted item gives (nil, nil).
	one func(ctx context.Context, id string) (*watchItem, error)
}

type watchOpts struct {
	interval time.Duration
	since    string
	count    int
	types    string
}

func (o *watchOpts) register(fs *flag.FlagSet) {
	fs.DurationVar(&o.interval, "interval", 5*time.Second, "time between polls (at least 1s)")
	fs.StringVar(&o.since, "since", "", "also print items that started after this time, such as 10m")
	fs.IntVar(&o.count, "count", 0, "exit after printing this many lines")
	fs.StringVar(&o.types, "type", "all", "new, end or all")
}

func (o *watchOpts) check() error {
	if o.interval < time.Second {
		return usagef("--interval must be at least 1s")
	}
	if o.count < 0 {
		return usagef("--count can't be negative")
	}
	switch o.types {
	case "all", "new", "end":
	default:
		return usagef("--type is new, end or all")
	}
	return nil
}

// watch runs the poll loop until ctx ends, --count is reached or a poll fails
// in a way retrying won't fix.
func (a *app) watch(ctx context.Context, o *watchOpts, src watchSource) error {
	var since time.Time
	if o.since != "" {
		var err error
		if since, err = parseAgo(o.since, a.now(), a.loc()); err != nil {
			return usagef("--since: %v", err)
		}
	}
	w := &watcher{a: a, o: o, src: src, seen: map[string]bool{}, quiet: o.since == ""}
	backoff := o.interval
	failing := ""
	for {
		err := w.poll(ctx, since)
		switch {
		case err == nil:
			if failing != "" {
				fmt.Fprintln(a.env.Stderr, "sternlight: polling works again")
				failing = ""
			}
			backoff = o.interval
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, errWatchDone):
			return nil
		case fatalWatchErr(err):
			return err
		default:
			msg := clean(err.Error())
			if msg != failing {
				fmt.Fprintf(a.env.Stderr, "sternlight: poll failed, will keep trying: %s\n", msg)
				failing = msg
			}
			backoff = min(backoff*2, max(watchMaxBackoff, o.interval))
		}
		wait := o.interval
		if err != nil {
			wait = backoff
		}
		if a.sleep(ctx, wait) != nil {
			return nil
		}
	}
}

var errWatchDone = errors.New("count reached")

// fatalWatchErr is true for errors a retry won't fix: a bad login, no access,
// or a server without the endpoint.
func fatalWatchErr(err error) bool {
	var ae *frigate.APIError
	if !errors.As(err, &ae) {
		return false
	}
	switch ae.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed:
		return true
	}
	return false
}

type watcher struct {
	a        *app
	o        *watchOpts
	src      watchSource
	seen     map[string]bool // id -> ended, for every id reported (or seen in the quiet first look)
	maxStart float64
	after    time.Time // where the last poll started looking; never moves back
	pinned   bool      // the last poll was cut short, so the next starts at after
	quiet    bool      // the first poll only records what is already there
	warned   bool
	printed  int
}

func (w *watcher) poll(ctx context.Context, since time.Time) error {
	var after time.Time
	switch {
	case w.pinned:
		after = w.after
	case w.after.IsZero() && !since.IsZero():
		after = since
	default:
		after = w.a.now().Add(-watchWindow)
		if w.maxStart > 0 {
			if t := frigate.Timestamp(w.maxStart).Time().Add(-watchWindow); t.After(after) {
				after = t
			}
		}
		// The clock can step back; the window must not, or items already
		// reported and forgotten would come back.
		if w.after.After(after) {
			after = w.after
		}
	}
	res, err := w.src.list(ctx, after)
	if err != nil {
		return err
	}
	items := res.items
	w.after, w.pinned = after, false
	if res.full {
		if res.resumeAt > 0 {
			w.after, w.pinned = frigate.Timestamp(res.resumeAt).Time(), true
		} else if !w.warned {
			fmt.Fprintf(w.a.env.Stderr, "sternlight: more than %d items matched, so the oldest were left out; narrow --since or add filters\n", watchPage*watchMaxPages)
			w.warned = true
		}
	}
	got := make(map[string]bool, len(items))
	for _, it := range items {
		got[it.id] = true
	}
	// Items reported as in progress that this poll didn't return have ended
	// (and dropped out of the in-progress list) or were deleted.
	for id, ended := range w.seen {
		if ended || got[id] {
			continue
		}
		one, err := w.src.one(ctx, id)
		if err != nil {
			return err
		}
		if one == nil {
			delete(w.seen, id)
			continue
		}
		items = append(items, *one)
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].start < items[j].start })

	quiet := w.quiet
	// A quiet first look that was cut short stays quiet until it catches up.
	w.quiet = quiet && w.pinned
	for _, it := range items {
		if !since.IsZero() && it.start > 0 && frigate.Timestamp(it.start).Time().Before(since) && !w.known(it.id) {
			continue
		}
		if it.start > w.maxStart {
			w.maxStart = it.start
		}
		ended, known := w.seen[it.id]
		switch {
		case quiet:
			// Already there when the watch started: never reported, so its
			// end isn't either.
			w.seen[it.id] = true
		case !known:
			w.seen[it.id] = it.ended
			if err := w.emit("new", it); err != nil {
				return err
			}
			if it.ended {
				if err := w.emit("end", it); err != nil {
					return err
				}
			}
		case !ended && it.ended:
			w.seen[it.id] = true
			if err := w.emit("end", it); err != nil {
				return err
			}
		}
	}
	// Forget ended items the poll no longer returns. The look-back window only
	// moves forward, so they won't come back.
	for id, ended := range w.seen {
		if ended && !got[id] {
			delete(w.seen, id)
		}
	}
	return nil
}

func (w *watcher) known(id string) bool {
	_, ok := w.seen[id]
	return ok
}

func (w *watcher) emit(typ string, it watchItem) error {
	if w.o.types != "all" && w.o.types != typ {
		return nil
	}
	out := w.a.env.Stdout
	if w.a.json {
		b, err := json.Marshal(map[string]any{"type": typ, w.src.kind: it.v})
		if err != nil {
			return err
		}
		if _, err := out.Write(append(b, '\n')); err != nil {
			return err
		}
	} else {
		t := it.start
		if typ == "end" && it.end > 0 {
			t = it.end
		}
		ts := w.a.ts(frigate.Timestamp(t))
		if _, err := fmt.Fprintf(out, "%s  %-3s  %s\n", ts, typ, clean(it.line)); err != nil {
			return err
		}
	}
	w.printed++
	if w.o.count > 0 && w.printed >= w.o.count {
		return errWatchDone
	}
	return nil
}

// sleep waits d or until ctx ends.
func (a *app) sleep(ctx context.Context, d time.Duration) error {
	if a.env.Sleep != nil {
		return a.env.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func eventItem(e frigate.Event) watchItem {
	parts := []string{e.Camera, label(e)}
	if s := score(e.Data.TopScore); s != "" {
		parts = append(parts, s)
	}
	if len(e.Zones) > 0 {
		parts = append(parts, strings.Join(e.Zones, ","))
	}
	parts = append(parts, e.ID)
	it := watchItem{id: e.ID, start: float64(e.StartTime), ended: !e.InProgress(), v: e, line: strings.Join(parts, "  ")}
	if it.ended {
		it.end = float64(*e.EndTime)
	}
	return it
}

func reviewItem(r frigate.ReviewSegment) watchItem {
	parts := []string{r.Camera, string(r.Severity)}
	if o := objects(r); o != "" {
		parts = append(parts, o)
	}
	if len(r.Data.Zones) > 0 {
		parts = append(parts, strings.Join(r.Data.Zones, ","))
	}
	parts = append(parts, r.ID)
	it := watchItem{id: r.ID, start: float64(r.StartTime), ended: !r.InProgress(), v: r, line: strings.Join(parts, "  ")}
	if it.ended {
		it.end = float64(*r.EndTime)
	}
	return it
}

func eventsWatch() *command {
	var (
		o                     watchOpts
		cameras, labels, zone listFlag
	)
	return &command{
		name:  "watch",
		short: "print tracked objects as they start and end, until stopped",
		flags: func(fs *flag.FlagSet) {
			o.register(fs)
			fs.Var(&cameras, "camera", "only these cameras")
			fs.Var(&labels, "label", "only these labels, such as person,car")
			fs.Var(&zone, "zone", "only objects that entered these zones")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 0, "no arguments"); err != nil {
				return err
			}
			if err := o.check(); err != nil {
				return err
			}
			a.bypassCache = true
			c, err := a.api()
			if err != nil {
				return err
			}
			base := frigate.EventsQuery{Cameras: cameras, Labels: labels, Zones: zone}
			src := watchSource{
				kind: "event",
				list: func(ctx context.Context, after time.Time) (listResult, error) {
					var res listResult
					// pages fetches up to watchMaxPages pages of q and reports
					// whether the last one was full.
					pages := func(q frigate.EventsQuery) (bool, error) {
						q.Limit = watchPage
						for page := 0; page < watchMaxPages; page++ {
							q.Offset = page * watchPage
							cctx, cancel := a.call(ctx)
							evs, err := c.Events(cctx, q)
							cancel()
							if err != nil {
								return false, err
							}
							for _, e := range evs {
								it := eventItem(e)
								res.items = append(res.items, it)
								if q.InProgress == nil && it.start > res.resumeAt {
									res.resumeAt = it.start
								}
							}
							if len(evs) < watchPage {
								return false, nil
							}
						}
						return true, nil
					}
					q := base
					q.After, q.Sort = after, "date_asc"
					full, err := pages(q)
					if err != nil {
						return res, err
					}
					if !full {
						res.resumeAt = 0
					}
					res.full = full
					// Long tracks that started before the window.
					q = base
					q.InProgress, q.Sort = frigate.Bool(true), "date_asc"
					if _, err := pages(q); err != nil {
						return res, err
					}
					return res, nil
				},
				one: func(ctx context.Context, id string) (*watchItem, error) {
					cctx, cancel := a.call(ctx)
					defer cancel()
					e, err := c.Event(cctx, id)
					if frigate.IsNotFound(err) {
						return nil, nil
					}
					if err != nil {
						return nil, err
					}
					it := eventItem(*e)
					return &it, nil
				},
			}
			return a.watch(ctx, &o, src)
		},
	}
}

func reviewsWatch() *command {
	var (
		o                      watchOpts
		cameras, labels, zones listFlag
		severity               string
	)
	return &command{
		name:  "watch",
		short: "print review items as they start and end, until stopped",
		flags: func(fs *flag.FlagSet) {
			o.register(fs)
			fs.Var(&cameras, "camera", "only these cameras")
			fs.Var(&labels, "label", "only items with these labels")
			fs.Var(&zones, "zone", "only items in these zones")
			fs.StringVar(&severity, "severity", "", "alert or detection")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 0, "no arguments"); err != nil {
				return err
			}
			if err := o.check(); err != nil {
				return err
			}
			switch frigate.Severity(severity) {
			case "", frigate.SeverityAlert, frigate.SeverityDetection:
			default:
				return usagef("--severity is alert or detection")
			}
			a.bypassCache = true
			c, err := a.api()
			if err != nil {
				return err
			}
			src := watchSource{
				kind: "review",
				// Frigate's review list matches items that ended after `after`
				// or are still going, so one query covers both.
				list: func(ctx context.Context, after time.Time) (listResult, error) {
					cctx, cancel := a.call(ctx)
					defer cancel()
					limit := watchPage * watchMaxPages
					rs, err := c.Reviews(cctx, frigate.ReviewsQuery{
						Cameras: cameras, Labels: labels, Zones: zones, Severity: frigate.Severity(severity),
						After: after, Limit: limit,
					})
					if err != nil {
						return listResult{}, err
					}
					// The review list has no offset and puts the newest first,
					// so a full page means older items were cut.
					res := listResult{items: make([]watchItem, 0, len(rs)), full: len(rs) >= limit}
					for _, r := range rs {
						res.items = append(res.items, reviewItem(r))
					}
					return res, nil
				},
				one: func(ctx context.Context, id string) (*watchItem, error) {
					cctx, cancel := a.call(ctx)
					defer cancel()
					r, err := c.Review(cctx, id)
					if frigate.IsNotFound(err) {
						return nil, nil
					}
					if err != nil {
						return nil, err
					}
					it := reviewItem(*r)
					return &it, nil
				},
			}
			return a.watch(ctx, &o, src)
		},
	}
}
