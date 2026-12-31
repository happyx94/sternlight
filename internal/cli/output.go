package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	frigate "github.com/happyx94/frigate-client-go"
)

// printJSON writes v as indented JSON.
func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// table prints rows under a header with aligned columns.
type table struct {
	tw *tabwriter.Writer
}

func newTable(w io.Writer, header ...string) *table {
	t := &table{tw: tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)}
	t.row(toAny(header)...)
	return t
}

func toAny(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

func (t *table) row(cols ...any) {
	parts := make([]string, len(cols))
	for i, c := range cols {
		s := clean(fmt.Sprint(c))
		if s == "" {
			s = "-"
		}
		parts[i] = s
	}
	fmt.Fprintln(t.tw, strings.Join(parts, "\t"))
}

func (t *table) flush() error { return t.tw.Flush() }

// kv prints "key: value" lines for a single object.
func kv(w io.Writer, pairs ...any) error {
	tw := tabwriter.NewWriter(w, 0, 0, 1, ' ', 0)
	for i := 0; i+1 < len(pairs); i += 2 {
		v := clean(fmt.Sprint(pairs[i+1]))
		if v == "" {
			v = "-"
		}
		fmt.Fprintf(tw, "%s:\t%s\n", pairs[i], v)
	}
	return tw.Flush()
}

// clean replaces control characters (escape sequences, newlines, tabs) with
// spaces. Names and topics come from remote servers and must not drive the
// terminal.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || isBidi(r) {
			return ' '
		}
		return r
	}, s)
}

// isBidi matches bidi embedding, override and isolate marks, which can make
// text display in a different order than it is stored.
func isBidi(r rune) bool {
	return (r >= '\u202A' && r <= '\u202E') || (r >= '\u2066' && r <= '\u2069')
}

// ts formats a Frigate timestamp in local time (UTC with --utc); 0 gives "".
func (a *app) ts(t frigate.Timestamp) string {
	if t.IsZero() {
		return ""
	}
	tm := t.Time()
	if a.utc {
		tm = tm.UTC()
	}
	return tm.Format("2006-01-02 15:04:05")
}

// tsPtr is ts for optional end times; nil gives "".
func (a *app) tsPtr(t *frigate.Timestamp) string {
	if t == nil {
		return ""
	}
	return a.ts(*t)
}

// secs formats seconds as a short duration such as 1m30s.
func secs(f float64) string {
	if f <= 0 {
		return ""
	}
	return (time.Duration(f * float64(time.Second))).Round(time.Second).String()
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// parseAgo accepts RFC 3339, a local date or date and time (YYYY-MM-DD,
// "YYYY-MM-DD HH:MM[:SS]" or with a T), Unix seconds, or a duration back from
// now such as 90m, 12h or 30d.
func parseAgo(s string, now time.Time, loc *time.Location) (time.Time, error) {
	if d, ok, err := parseDays(s); ok {
		if err != nil {
			return time.Time{}, err
		}
		return now.Add(-d), nil
	}
	return parseAbs(s, loc)
}

func parseDays(s string) (time.Duration, bool, error) {
	if s == "" {
		return 0, false, nil
	}
	const maxDays = 36500
	if strings.HasSuffix(s, "d") {
		n, err := strconv.ParseFloat(strings.TrimSuffix(s, "d"), 64)
		// Written so NaN fails too: "NaNd" parses as a float.
		if err != nil || !(n > 0 && n <= maxDays) {
			return 0, true, fmt.Errorf("bad duration %q: want more than 0 and at most %dd", s, maxDays)
		}
		return time.Duration(n * float64(24*time.Hour)), true, nil
	}
	if d, err := time.ParseDuration(s); err == nil {
		if d <= 0 || d > maxDays*24*time.Hour {
			return 0, true, fmt.Errorf("bad duration %q: want more than 0 and at most %dd", s, maxDays)
		}
		return d, true, nil
	}
	return 0, false, nil
}

var localLayouts = []string{
	"2006-01-02",
	"2006-01-02 15:04",
	"2006-01-02 15:04:05",
	"2006-01-02T15:04",
	"2006-01-02T15:04:05",
}

func parseAbs(s string, loc *time.Location) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	for _, l := range localLayouts {
		if t, err := time.ParseInLocation(l, s, loc); err == nil {
			return t, nil
		}
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && f > 0 && f < 253402300800 {
		return frigate.Timestamp(f).Time(), nil
	}
	return time.Time{}, fmt.Errorf("bad time %q: want RFC 3339, YYYY-MM-DD[ HH:MM[:SS]], Unix seconds or a duration like 2h or 30d", s)
}
