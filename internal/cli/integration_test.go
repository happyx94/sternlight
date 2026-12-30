//go:build integration

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests run the commands against a real Frigate. CI starts one with
// testdata/frigate.yml and sets:
//
//	FRIGATE_INTERNAL_URL  the unauthenticated port, which acts as admin
//	FRIGATE_AUTH_URL      the login port (self-signed TLS)
//	FRIGATE_USER, FRIGATE_PASSWORD, FRIGATE_PROXY_SECRET

type live struct {
	t   *testing.T
	env map[string]string
	dir string
}

func newLive(t *testing.T) *live {
	t.Helper()
	l := &live{t: t, env: map[string]string{}, dir: t.TempDir()}
	for _, n := range []string{"FRIGATE_INTERNAL_URL", "FRIGATE_AUTH_URL", "FRIGATE_USER", "FRIGATE_PASSWORD", "FRIGATE_PROXY_SECRET"} {
		v := os.Getenv(n)
		if v == "" {
			t.Fatalf("%s is not set", n)
		}
		l.env[n] = v
	}
	return l
}

// admin runs a command on the unauthenticated port.
func (l *live) admin(args ...string) result {
	return l.runEnv(map[string]string{"FRIGATE_URL": l.env["FRIGATE_INTERNAL_URL"]}, args...)
}

func (l *live) runEnv(env map[string]string, args ...string) result {
	l.t.Helper()
	var out, errb bytes.Buffer
	code := Run(context.Background(), args, Env{
		Stdout: &out,
		Stderr: &errb,
		Getenv: func(k string) string { return env[k] },
	})
	return result{code, out.String(), errb.String()}
}

func (l *live) must(r result, what string) result {
	l.t.Helper()
	if r.code != 0 {
		l.t.Fatalf("%s: exit %d\nstdout: %s\nstderr: %s", what, r.code, r.stdout, r.stderr)
	}
	return r
}

func (l *live) decode(r result, v any) {
	l.t.Helper()
	if err := json.Unmarshal([]byte(r.stdout), v); err != nil {
		l.t.Fatalf("decode %q: %v", r.stdout, err)
	}
}

// waitFor retries fn every 2s until it returns true or the time runs out.
func waitFor(t *testing.T, limit time.Duration, what string, fn func() bool) {
	t.Helper()
	end := time.Now().Add(limit)
	for !fn() {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Second)
	}
}

func isJPEG(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil || len(b) < 100 || b[0] != 0xFF || b[1] != 0xD8 {
		t.Fatalf("%s is not a JPEG (%d bytes, %v)", path, len(b), err)
	}
}

func isMP4(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil || len(b) < 1000 || !bytes.Contains(b[:64], []byte("ftyp")) {
		t.Fatalf("%s is not an MP4 (%d bytes, %v)", path, len(b), err)
	}
}

func TestIntegrationLoginPort(t *testing.T) {
	l := newLive(t)
	pw := filepath.Join(l.dir, "pw")
	hf := filepath.Join(l.dir, "headers")
	os.WriteFile(pw, []byte(l.env["FRIGATE_PASSWORD"]+"\n"), 0o600)
	os.WriteFile(hf, []byte("X-Proxy-Secret: "+l.env["FRIGATE_PROXY_SECRET"]+"\n"), 0o600)
	env := map[string]string{"FRIGATE_URL": l.env["FRIGATE_AUTH_URL"], "FRIGATE_HEADER_FILE": hf}

	// Self-signed certificate: refused without --insecure.
	r := l.runEnv(env, "--user", l.env["FRIGATE_USER"], "--password-file", pw, "system", "version")
	if r.code == 0 {
		t.Fatalf("self-signed cert accepted: %+v", r)
	}
	t.Logf("without --insecure: %s", strings.TrimSpace(r.stderr))
	r = l.must(l.runEnv(env, "--insecure", "--user", l.env["FRIGATE_USER"], "--password-file", pw, "system", "version"), "version on login port")
	if !strings.HasPrefix(strings.TrimSpace(r.stdout), "0.18") {
		t.Fatalf("version %q", r.stdout)
	}
	if strings.Contains(r.stdout+r.stderr, l.env["FRIGATE_PASSWORD"]) {
		t.Fatal("password in output")
	}

	// Wrong password: an error that doesn't echo it.
	bad := filepath.Join(l.dir, "bad")
	os.WriteFile(bad, []byte("not-the-password-123"), 0o600)
	r = l.runEnv(env, "--insecure", "--user", l.env["FRIGATE_USER"], "--password-file", bad, "events", "list")
	if r.code != exitError || strings.Contains(r.stderr, "not-the-password-123") {
		t.Fatalf("bad password: %+v", r)
	}

	// The same login through the environment instead of flags.
	env["FRIGATE_USER"] = l.env["FRIGATE_USER"]
	env["FRIGATE_PASSWORD_FILE"] = pw
	env["FRIGATE_INSECURE"] = "1"
	l.must(l.runEnv(env, "recordings", "list", "test_cam", "--json"), "viewer recordings")
}

func TestIntegrationReadAndMedia(t *testing.T) {
	l := newLive(t)
	r := l.must(l.admin("cameras", "list", "--json"), "cameras list")
	var cams []cameraRow
	l.decode(r, &cams)
	if len(cams) != 1 || cams[0].Name != "test_cam" {
		t.Fatalf("cameras %+v", cams)
	}
	l.must(l.admin("cameras", "list"), "cameras table")

	frame := filepath.Join(l.dir, "frame.jpg")
	waitFor(t, 3*time.Minute, "a frame", func() bool {
		return l.admin("cameras", "snapshot", "test_cam", "-o", frame, "--height", "180", "--force").code == 0
	})
	isJPEG(t, frame)

	l.must(l.admin("system", "stats"), "stats")
	r = l.must(l.admin("system", "stats", "--json"), "stats json")
	var st map[string]any
	l.decode(r, &st)
	if _, ok := st["service"]; !ok {
		t.Fatalf("stats json lacks service: %s", r.stdout)
	}
	r = l.must(l.admin("system", "config"), "config")
	if !strings.Contains(r.stdout, "test_cam") {
		t.Fatal("config lacks the camera")
	}

	var segs []map[string]any
	waitFor(t, 3*time.Minute, "two recording segments", func() bool {
		r := l.admin("recordings", "list", "test_cam", "--after", "15m", "--json")
		if r.code != 0 {
			return false
		}
		l.decode(r, &segs)
		return len(segs) >= 2
	})
	l.must(l.admin("recordings", "list", "test_cam"), "recordings table")
	r = l.must(l.admin("recordings", "summary", "test_cam", "--tz", "UTC"), "summary")
	// A segment can land just after midnight UTC.
	now := time.Now().UTC()
	if !strings.Contains(r.stdout, now.Format("2006-01-02")) && !strings.Contains(r.stdout, now.Add(-time.Hour).Format("2006-01-02")) {
		t.Fatalf("summary lacks today: %s", r.stdout)
	}
	l.must(l.admin("recordings", "gaps", "--after", "10m", "--scale", "10s"), "gaps")

	start := fmtTS(segs[0]["start_time"])
	end := fmtTS(segs[1]["end_time"])
	clip := filepath.Join(l.dir, "rec.mp4")
	l.must(l.admin("recordings", "clip", "test_cam", "--start", start, "--end", end, "-o", clip), "recording clip")
	isMP4(t, clip)

	// Lists that may be empty still work in both forms.
	for _, g := range []string{"events", "reviews"} {
		l.must(l.admin(g, "list", "--after", "1h"), g+" list")
		r := l.must(l.admin(g, "list", "--json"), g+" list json")
		var v []any
		l.decode(r, &v)
	}
	if r := l.admin("events", "show", "1000.0-nothere"); r.code != exitNotFound {
		t.Fatalf("missing event: %+v", r)
	}
}

func fmtTS(v any) string {
	f, _ := v.(float64)
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func TestIntegrationEvents(t *testing.T) {
	l := newLive(t)
	// Wait for the camera before making an event on it.
	waitFor(t, 3*time.Minute, "the camera", func() bool {
		return l.admin("cameras", "snapshot", "test_cam", "-o", "-").code == 0
	})
	r := l.admin("events", "create", "test_cam", "doorbell", "--sub-label", "ci", "--duration", "5s", "--json")
	if r.code != 0 {
		// Manual events depend on parts of Frigate this config turns off; say so
		// instead of failing the run.
		t.Skipf("manual events not available here: %s", r.stderr)
	}
	var created struct{ ID string }
	l.decode(r, &created)
	id := created.ID
	if id == "" {
		t.Fatalf("no id: %s", r.stdout)
	}
	t.Cleanup(func() { l.admin("events", "delete", id, "--yes") })

	listed := false
	for end := time.Now().Add(time.Minute); !listed && time.Now().Before(end); time.Sleep(2 * time.Second) {
		r := l.admin("events", "list", "--camera", "test_cam", "--label", "doorbell", "--json")
		listed = r.code == 0 && strings.Contains(r.stdout, id)
	}
	if !listed {
		t.Skipf("manual event %s never showed up in the list here", id)
	}
	l.must(l.admin("events", "describe", id, "front door"), "describe")
	l.must(l.admin("events", "retain", id), "retain")
	waitFor(t, 30*time.Second, "the description and retain flag", func() bool {
		r := l.admin("events", "show", id, "--json")
		return r.code == 0 && strings.Contains(r.stdout, `"front door"`) && strings.Contains(r.stdout, `"retain_indefinitely": true`)
	})
	l.must(l.admin("events", "unretain", id), "unretain")
	r = l.must(l.admin("events", "show", id), "show")
	if !strings.Contains(r.stdout, "doorbell") {
		t.Fatalf("show: %s", r.stdout)
	}
	waitFor(t, 30*time.Second, "the timeline entry", func() bool {
		r := l.admin("events", "timeline", id, "--json")
		return r.code == 0 && strings.Contains(r.stdout, `"source_id": "`+id+`"`)
	})
	l.must(l.admin("events", "plate", id, "CI4242"), "plate")
	waitFor(t, 30*time.Second, "the plate in the lookup", func() bool {
		r := l.admin("events", "plates")
		return r.code == 0 && strings.Contains(r.stdout, "CI4242")
	})
	l.must(l.admin("events", "plate", id, ""), "clear plate")
	l.must(l.admin("events", "delete", id, "--yes"), "delete")
	waitFor(t, 30*time.Second, "the event to go", func() bool {
		return l.admin("events", "show", id).code == exitNotFound
	})
}

func TestIntegrationExportsAndCases(t *testing.T) {
	l := newLive(t)
	var segs []map[string]any
	waitFor(t, 3*time.Minute, "two recording segments", func() bool {
		r := l.admin("recordings", "list", "test_cam", "--after", "15m", "--json")
		if r.code != 0 {
			return false
		}
		l.decode(r, &segs)
		return len(segs) >= 2
	})
	start := fmtTS(segs[0]["start_time"])
	end := fmtTS(segs[1]["end_time"])

	out := filepath.Join(l.dir, "export.mp4")
	r := l.must(l.admin("exports", "start", "test_cam", "--start", start, "--end", end, "--name", "ci export", "--download", "-o", out, "--json"), "export start --download")
	isMP4(t, out)
	var saved struct{ File string }
	l.decode(r, &saved)
	if saved.File != out {
		t.Fatalf("saved %+v", saved)
	}

	r = l.must(l.admin("exports", "list", "--camera", "test_cam", "--json"), "exports list")
	var exps []struct {
		ID, Name string
	}
	l.decode(r, &exps)
	var id string
	for _, e := range exps {
		if e.Name == "ci export" {
			id = e.ID
		}
	}
	if id == "" {
		t.Fatalf("export not listed: %s", r.stdout)
	}
	t.Cleanup(func() { l.admin("exports", "delete", id, "--yes") })
	l.must(l.admin("exports", "show", id), "export show")
	l.must(l.admin("exports", "wait", id), "export wait on a done export")
	again := filepath.Join(l.dir, "again.mp4")
	l.must(l.admin("exports", "download", id, "-o", again), "export download")
	isMP4(t, again)
	l.must(l.admin("exports", "rename", id, "ci renamed"), "rename")

	r = l.must(l.admin("cases", "create", "ci case", "--description", "from CI", "--json"), "case create")
	var kase struct{ ID string }
	l.decode(r, &kase)
	if kase.ID == "" {
		t.Fatalf("case: %s", r.stdout)
	}
	l.must(l.admin("cases", "assign", kase.ID, id), "assign")
	l.must(l.admin("cases", "edit", kase.ID, "--name", "ci case 2"), "case edit")
	waitFor(t, 30*time.Second, "the case to hold the export", func() bool {
		r := l.admin("cases", "show", kase.ID, "--json")
		return r.code == 0 && strings.Contains(r.stdout, id) && strings.Contains(r.stdout, "ci case 2")
	})
	r = l.must(l.admin("exports", "list", "--case", kase.ID, "--json"), "exports in case")
	if !strings.Contains(r.stdout, id) {
		t.Fatalf("case filter: %s", r.stdout)
	}
	zip := filepath.Join(l.dir, "case.zip")
	l.must(l.admin("cases", "archive", kase.ID, "-o", zip), "archive")
	if b, err := os.ReadFile(zip); err != nil || len(b) < 100 || string(b[:2]) != "PK" {
		t.Fatalf("archive is not a zip (%d bytes, %v)", len(b), err)
	}
	l.must(l.admin("cases", "delete", kase.ID, "--yes"), "case delete")
	l.must(l.admin("exports", "delete", id, "--yes"), "export delete")
	if r := l.admin("exports", "show", id); r.code != exitNotFound {
		t.Fatalf("deleted export still there: %+v", r)
	}
}

func TestIntegrationSystemCheck(t *testing.T) {
	l := newLive(t)
	r := l.must(l.admin("system", "check", "--json"), "check on 5000")
	var res checkResult
	l.decode(r, &res)
	if !res.OK || !strings.HasPrefix(res.Version, "0.18") || res.Role == "" || res.FailedStep != "" {
		t.Fatalf("check on 5000: %+v", res)
	}

	pw := filepath.Join(l.dir, "pw")
	hf := filepath.Join(l.dir, "headers")
	writeFile(t, pw, l.env["FRIGATE_PASSWORD"])
	writeFile(t, hf, "X-Proxy-Secret: "+l.env["FRIGATE_PROXY_SECRET"]+"\n")
	env := map[string]string{
		"FRIGATE_URL": l.env["FRIGATE_AUTH_URL"], "FRIGATE_HEADER_FILE": hf, "FRIGATE_INSECURE": "1",
		"FRIGATE_USER": l.env["FRIGATE_USER"], "FRIGATE_PASSWORD_FILE": pw,
	}
	r = l.must(l.runEnv(env, "system", "check"), "check on the login port")
	if !strings.Contains(r.stdout, l.env["FRIGATE_USER"]) || !strings.Contains(r.stdout, "viewer") {
		t.Fatalf("check as viewer: %s", r.stdout)
	}
	if strings.Contains(r.stdout+r.stderr, l.env["FRIGATE_PASSWORD"]) {
		t.Fatal("password in output")
	}

	bad := filepath.Join(l.dir, "bad")
	writeFile(t, bad, "not-the-password-123")
	env["FRIGATE_PASSWORD_FILE"] = bad
	r = l.runEnv(env, "system", "check", "--json")
	if r.code != exitError || strings.Contains(r.stdout+r.stderr, "not-the-password-123") {
		t.Fatalf("bad password: %+v", r)
	}
	res = checkResult{}
	l.decode(r, &res)
	if res.OK || res.FailedStep != "login" {
		t.Fatalf("bad password result: %+v", res)
	}
}

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// lockedBuffer is a bytes.Buffer safe to read while a watch writes to it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func TestIntegrationEventsWatch(t *testing.T) {
	l := newLive(t)
	waitFor(t, 3*time.Minute, "the camera", func() bool {
		return l.admin("cameras", "snapshot", "test_cam", "-o", "-").code == 0
	})
	// --since turns off the quiet first look, so it doesn't matter whether
	// the event lands before or after it. Frigate backdates manual events by
	// the pre-capture time, so reach back well past that.
	since := strconv.FormatInt(time.Now().Add(-2*time.Minute).Unix(), 10)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out, errb lockedBuffer
	done := make(chan int, 1)
	go func() {
		env := map[string]string{"FRIGATE_URL": l.env["FRIGATE_INTERNAL_URL"]}
		done <- Run(ctx, []string{"events", "watch", "--camera", "test_cam", "--label", "doorbell", "--since", since,
			"--interval", "1s", "--json"}, Env{
			Stdout: &out, Stderr: &errb, Getenv: func(k string) string { return env[k] },
		})
	}()
	stop := func() {
		cancel()
		if code := <-done; code != 0 {
			t.Fatalf("watch exit %d: %s", code, errb.String())
		}
	}
	r := l.admin("events", "create", "test_cam", "doorbell", "--duration", "3s", "--json")
	if r.code != 0 {
		stop()
		t.Skipf("manual events not available here: %s", r.stderr)
	}
	var created struct{ ID string }
	l.decode(r, &created)
	t.Cleanup(func() { l.admin("events", "delete", created.ID, "--yes") })

	// Older doorbell events may show up too; look for this one's lines.
	var types []string
	end := time.Now().Add(110 * time.Second)
	for len(types) < 2 && time.Now().Before(end) {
		time.Sleep(time.Second)
		types = types[:0]
		for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			if line == "" {
				continue
			}
			var w struct {
				Type  string
				Event struct{ ID string }
			}
			if err := json.Unmarshal([]byte(line), &w); err != nil {
				t.Fatalf("line %q: %v", line, err)
			}
			if w.Event.ID == created.ID {
				types = append(types, w.Type)
			}
		}
	}
	stop()
	if len(types) < 2 {
		if l.admin("events", "show", created.ID).code == 0 {
			t.Fatalf("event %s exists but watch printed %q for it (all output %q, stderr %q)", created.ID, types, out.String(), errb.String())
		}
		t.Skipf("Frigate never wrote manual event %s here", created.ID)
	}
	if len(types) != 2 || types[0] != "new" || types[1] != "end" {
		t.Fatalf("lines for %s: %q", created.ID, types)
	}
}

func TestIntegrationLookupsAndSummary(t *testing.T) {
	l := newLive(t)
	for _, args := range [][]string{
		{"events", "labels", "--json"},
		{"events", "sublabels", "--split", "--json"},
		{"events", "plates", "--json"},
		{"events", "timeline", "--camera", "test_cam", "--limit", "5", "--json"},
	} {
		var v []any
		l.decode(l.must(l.admin(args...), strings.Join(args, " ")), &v)
	}
	var s struct {
		Last24Hours map[string]int `json:"last24Hours"`
		Days        []any          `json:"days"`
	}
	l.decode(l.must(l.admin("reviews", "summary", "--tz", "UTC", "--json"), "reviews summary"), &s)
	if s.Last24Hours == nil || s.Days == nil {
		t.Fatalf("summary: %+v", s)
	}
	l.must(l.admin("reviews", "summary"), "reviews summary table")
}
