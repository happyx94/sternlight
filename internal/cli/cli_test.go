package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	frigate "github.com/happyx94/frigate-client-go"
)

const testToken = "eyJhbGciOiJIUzI1NiJ9.test.sig"

type req struct {
	method, path, query, body, auth string
	header                          http.Header
}

// fake is a minimal Frigate API. Routes are "METHOD /path" without /api.
type fake struct {
	t      *testing.T
	mu     sync.Mutex
	reqs   []req
	routes map[string]func(w http.ResponseWriter, r *http.Request)
	srv    *httptest.Server
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, routes: map[string]func(http.ResponseWriter, *http.Request){}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		p := strings.TrimPrefix(r.URL.EscapedPath(), "/api")
		f.mu.Lock()
		f.reqs = append(f.reqs, req{r.Method, p, r.URL.RawQuery, string(b), r.Header.Get("Authorization"), r.Header.Clone()})
		h := f.routes[r.Method+" "+p]
		f.mu.Unlock()
		if h == nil {
			w.WriteHeader(404)
			io.WriteString(w, `{"success":false,"message":"not found"}`)
			return
		}
		h(w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) on(route string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[route] = func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(body, "{") || strings.HasPrefix(body, "[") {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

func (f *fake) requests() []req {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]req(nil), f.reqs...)
}

func (f *fake) last(route string) *req {
	rs := f.requests()
	for i := len(rs) - 1; i >= 0; i-- {
		if rs[i].method+" "+rs[i].path == route {
			return &rs[i]
		}
	}
	f.t.Fatalf("no request for %s; got %v", route, rs)
	return nil
}

type result struct {
	code           int
	stdout, stderr string
}

var fixedNow = time.Date(2025, 12, 20, 12, 0, 0, 0, time.UTC)

func (f *fake) run(t *testing.T, args ...string) result {
	return runWith(t, map[string]string{"FRIGATE_URL": f.srv.URL}, args...)
}

func runWith(t *testing.T, env map[string]string, args ...string) result {
	t.Helper()
	var out, errb bytes.Buffer
	code := Run(context.Background(), args, Env{
		Stdout: &out,
		Stderr: &errb,
		Getenv: func(k string) string { return env[k] },
		Now:    func() time.Time { return fixedNow },
	})
	return result{code, out.String(), errb.String()}
}

func TestUsageAndVersion(t *testing.T) {
	r := runWith(t, nil)
	if r.code != exitUsage || !strings.Contains(r.stderr, "Groups:") {
		t.Fatalf("no args: %+v", r)
	}
	r = runWith(t, nil, "--help")
	if r.code != 0 || !strings.Contains(r.stdout, "events (ev)") {
		t.Fatalf("help: %+v", r)
	}
	r = runWith(t, nil, "version")
	if r.code != 0 || !strings.HasPrefix(r.stdout, "sternlight ") {
		t.Fatalf("version: %+v", r)
	}
	r = runWith(t, nil, "nope")
	if r.code != exitUsage || !strings.Contains(r.stderr, `unknown group "nope"`) {
		t.Fatalf("unknown group: %+v", r)
	}
	r = runWith(t, nil, "events")
	if r.code != exitUsage || !strings.Contains(r.stderr, "snapshot") {
		t.Fatalf("group usage: %+v", r)
	}
	r = runWith(t, nil, "events", "nope")
	if r.code != exitUsage || !strings.Contains(r.stderr, `unknown command "nope"`) {
		t.Fatalf("unknown command: %+v", r)
	}
	r = runWith(t, nil, "events", "list", "-h")
	if r.code != 0 || !strings.Contains(r.stdout, "--label") || strings.Contains(r.stdout, "--token-file") {
		t.Fatalf("command help: %+v", r)
	}
	r = runWith(t, nil, "events", "list")
	if r.code != exitError || !strings.Contains(r.stderr, "FRIGATE_URL") {
		t.Fatalf("no url: %+v", r)
	}
}

func TestEventsListQueryAndTable(t *testing.T) {
	f := newFake(t)
	f.on("GET /events", 200, `[{"id":"1766232000.5-abc","camera":"front","label":"person","sub_label":"bob",
		"start_time":1766232000.5,"end_time":1766232012.5,"zones":["porch"],"has_clip":true,"has_snapshot":true,
		"data":{"top_score":0.874}}]`)
	r := f.run(t, "events", "list", "--camera", "front,back", "--label", "person", "--after", "2h", "--limit", "5", "--has-clip", "--utc")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	q := f.last("GET /events").query
	for _, want := range []string{"cameras=front%2Cback", "labels=person", "limit=5", "has_clip=1", "after=1766224800"} {
		if !strings.Contains(q, want) {
			t.Errorf("query %q lacks %q", q, want)
		}
	}
	for _, want := range []string{"1766232000.5-abc", "person (bob)", "87%", "2025-12-20 12:00:00", "12s", "porch", "snapshot,clip"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("table lacks %q:\n%s", want, r.stdout)
		}
	}
}

func TestEmptyListIsJSONArray(t *testing.T) {
	f := newFake(t)
	f.on("GET /events", 200, `[]`)
	r := f.run(t, "events", "list", "--json")
	if r.code != 0 || strings.TrimSpace(r.stdout) != "[]" {
		t.Fatalf("%+v", r)
	}
}

func TestNotFoundExit3(t *testing.T) {
	f := newFake(t)
	r := f.run(t, "events", "show", "missing")
	if r.code != exitNotFound {
		t.Fatalf("%+v", r)
	}
}

func TestBadArgsAreUsage(t *testing.T) {
	f := newFake(t)
	for _, args := range [][]string{
		{"events", "show"},
		{"events", "list", "--after", "yesterday-ish"},
		{"events", "list", "--after", "1h", "--before", "2h"},
		{"events", "list", "--min-score", "2"},
		{"reviews", "list", "--severity", "big"},
		{"recordings", "clip", "front"},
		{"exports", "list", "--case", "x", "--no-case"},
		{"cases", "edit", "x"},
	} {
		if r := f.run(t, args...); r.code != exitUsage {
			t.Errorf("%v: %+v", args, r)
		}
	}
	if n := len(f.requests()); n != 0 {
		t.Errorf("usage errors sent %d requests", n)
	}
}

func TestTokenFileAndEnv(t *testing.T) {
	f := newFake(t)
	f.on("GET /version", 200, `0.18.4-abc`)
	dir := t.TempDir()
	tf := filepath.Join(dir, "tok")
	os.WriteFile(tf, []byte("  "+testToken+"\n"), 0o600)
	r := runWith(t, map[string]string{"FRIGATE_URL": f.srv.URL, "FRIGATE_TOKEN": "envtoken"}, "--token-file", tf, "system", "version")
	if r.code != 0 || strings.TrimSpace(r.stdout) != "0.18.4-abc" {
		t.Fatalf("%+v", r)
	}
	if got := f.last("GET /version").auth; got != "Bearer "+testToken {
		t.Fatalf("auth %q", got)
	}
	r = runWith(t, map[string]string{"FRIGATE_URL": f.srv.URL, "FRIGATE_TOKEN": "envtoken"}, "system", "version")
	if r.code != 0 || f.last("GET /version").auth != "Bearer envtoken" {
		t.Fatalf("env token: %+v", r)
	}
	os.WriteFile(tf, []byte(""), 0o600)
	r = runWith(t, map[string]string{"FRIGATE_URL": f.srv.URL}, "system", "version", "--token-file", tf)
	if r.code != exitError || !strings.Contains(r.stderr, "empty") {
		t.Fatalf("empty token file: %+v", r)
	}
}

func TestUserNeedsPassword(t *testing.T) {
	f := newFake(t)
	r := runWith(t, map[string]string{"FRIGATE_URL": f.srv.URL, "FRIGATE_USER": "viewer"}, "system", "version")
	if r.code != exitError || !strings.Contains(r.stderr, "password") {
		t.Fatalf("%+v", r)
	}
}

func TestLoginWithPasswordFile(t *testing.T) {
	f := newFake(t)
	var calls int
	f.mu.Lock()
	f.routes["GET /version"] = func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(401)
			return
		}
		io.WriteString(w, "0.18.4")
	}
	f.routes["POST /login"] = func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "frigate_token", Value: testToken})
		w.WriteHeader(200)
		io.WriteString(w, "{}")
	}
	f.mu.Unlock()
	pf := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pf, []byte("hunter2 with spaces\n"), 0o600)
	r := runWith(t, map[string]string{"FRIGATE_URL": f.srv.URL}, "--user", "viewer", "--password-file", pf, "system", "version")
	if r.code != 0 || strings.TrimSpace(r.stdout) != "0.18.4" {
		t.Fatalf("%+v", r)
	}
	var body map[string]string
	json.Unmarshal([]byte(f.last("POST /login").body), &body)
	if body["user"] != "viewer" || body["password"] != "hunter2 with spaces" {
		t.Fatalf("login body %v", body)
	}
}

func TestHeaderFile(t *testing.T) {
	f := newFake(t)
	f.on("GET /version", 200, `0.18.4`)
	hf := filepath.Join(t.TempDir(), "h")
	os.WriteFile(hf, []byte("# access\nCF-Access-Client-Id: abc.access\n\nCF-Access-Client-Secret: s3cr3t-value\n"), 0o600)
	r := runWith(t, map[string]string{"FRIGATE_URL": f.srv.URL, "FRIGATE_HEADER_FILE": hf}, "system", "version")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	h := f.last("GET /version").header
	if h.Get("Cf-Access-Client-Id") != "abc.access" || h.Get("Cf-Access-Client-Secret") != "s3cr3t-value" {
		t.Fatalf("headers %v", h)
	}
	os.WriteFile(hf, []byte("no colon s3cr3t-value\n"), 0o600)
	r = runWith(t, map[string]string{"FRIGATE_URL": f.srv.URL, "FRIGATE_HEADER_FILE": hf}, "system", "version")
	if r.code != exitError || strings.Contains(r.stderr, "s3cr3t") || !strings.Contains(r.stderr, "line 1") {
		t.Fatalf("bad header line: %+v", r)
	}
}

func TestSecretsNotInErrors(t *testing.T) {
	f := newFake(t)
	f.on("GET /version", 500, `{"message":"boom"}`)
	r := runWith(t, map[string]string{"FRIGATE_URL": f.srv.URL, "FRIGATE_TOKEN": testToken}, "system", "version")
	if r.code != exitError || strings.Contains(r.stderr+r.stdout, testToken) {
		t.Fatalf("%+v", r)
	}
}

func TestSnapshotSave(t *testing.T) {
	f := newFake(t)
	f.on("GET /events/ev..1/snapshot.jpg", 200, "JPEGDATA")
	dir := t.TempDir()
	wd, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(wd)

	r := f.run(t, "events", "snapshot", "ev..1", "--bbox", "--height", "240")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	if q := f.last("GET /events/ev..1/snapshot.jpg").query; !strings.Contains(q, "bbox=1") || !strings.Contains(q, "height=240") {
		t.Errorf("query %q", q)
	}
	b, err := os.ReadFile(filepath.Join(dir, "ev..1.jpg"))
	if err != nil || string(b) != "JPEGDATA" {
		t.Fatalf("file %q %v", b, err)
	}
	r = f.run(t, "events", "snapshot", "ev..1")
	if r.code != exitError || !strings.Contains(r.stderr, "--force") {
		t.Fatalf("existing file: %+v", r)
	}
	r = f.run(t, "events", "snapshot", "ev..1", "--force", "--json")
	if r.code != 0 || !strings.Contains(r.stdout, `"bytes": 8`) {
		t.Fatalf("force: %+v", r)
	}
}

func TestSaveToStdout(t *testing.T) {
	f := newFake(t)
	f.on("GET /front/latest.jpg", 200, "FRAME")
	r := f.run(t, "cameras", "snapshot", "front", "-o", "-")
	if r.code != 0 || r.stdout != "FRAME" {
		t.Fatalf("%+v", r)
	}
}

func TestFailedDownloadLeavesNoFile(t *testing.T) {
	f := newFake(t)
	f.on("GET /events/x/clip.mp4", 500, `{"message":"no recordings"}`)
	out := filepath.Join(t.TempDir(), "clip.mp4")
	r := f.run(t, "events", "clip", "x", "-o", out)
	if r.code != exitError {
		t.Fatalf("%+v", r)
	}
	entries, _ := os.ReadDir(filepath.Dir(out))
	if len(entries) != 0 {
		t.Fatalf("left files behind: %v", entries)
	}
}

func TestSafeName(t *testing.T) {
	for in, want := range map[string]string{
		"1766232000.5-abc.jpg": "1766232000.5-abc.jpg",
		"../../etc/passwd":     "_.._etc_passwd",
		"a/b c":                "a_b_c",
		"...":                  "out",
	} {
		if got := safeName(in); got != want {
			t.Errorf("safeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDeleteNeedsYes(t *testing.T) {
	f := newFake(t)
	f.on("DELETE /events/a", 200, `{"success":true}`)
	f.on("DELETE /events/b", 200, `{"success":true}`)
	r := f.run(t, "events", "delete", "a", "b")
	if r.code != exitError || len(f.requests()) != 0 {
		t.Fatalf("%+v", r)
	}
	r = f.run(t, "events", "delete", "a", "b", "--yes")
	if r.code != 0 || !strings.Contains(r.stdout, "deleted: 2") {
		t.Fatalf("%+v", r)
	}
	if r := f.run(t, "exports", "delete", "x"); r.code != exitError {
		t.Fatalf("exports delete without --yes: %+v", r)
	}
	if r := f.run(t, "cases", "delete", "x"); r.code != exitError {
		t.Fatalf("cases delete without --yes: %+v", r)
	}
}

func TestReviewsMark(t *testing.T) {
	f := newFake(t)
	f.on("POST /reviews/viewed", 200, `{"success":true}`)
	r := f.run(t, "reviews", "mark", "r1", "r2")
	if r.code != 0 || !strings.Contains(r.stdout, "marked: 2") {
		t.Fatalf("%+v", r)
	}
	var body struct {
		IDs      []string `json:"ids"`
		Reviewed bool     `json:"reviewed"`
	}
	json.Unmarshal([]byte(f.last("POST /reviews/viewed").body), &body)
	if len(body.IDs) != 2 || !body.Reviewed {
		t.Fatalf("body %+v", body)
	}
	r = f.run(t, "reviews", "unmark", "r1")
	json.Unmarshal([]byte(f.last("POST /reviews/viewed").body), &body)
	if r.code != 0 || body.Reviewed {
		t.Fatalf("unmark: %+v %+v", r, body)
	}
}

func TestReviewsList(t *testing.T) {
	f := newFake(t)
	f.on("GET /review", 200, `[{"id":"r1","camera":"front","start_time":1766232000,"end_time":1766232090,
		"severity":"alert","data":{"objects":["person"],"audio":["speech"],"zones":["porch"]},"has_been_reviewed":false}]`)
	r := f.run(t, "reviews", "list", "--severity", "alert", "--reviewed=false")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	q := f.last("GET /review").query
	if !strings.Contains(q, "severity=alert") || !strings.Contains(q, "reviewed=0") {
		t.Errorf("query %q", q)
	}
	for _, want := range []string{"r1", "alert", "person,speech", "1m30s", "porch", "no"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("table lacks %q:\n%s", want, r.stdout)
		}
	}
}

func TestCamerasList(t *testing.T) {
	f := newFake(t)
	f.on("GET /config", 200, `{"cameras":{"back":{},"front":{}}}`)
	f.on("GET /stats", 200, `{"cameras":{"front":{"camera_fps":5.1,"detection_fps":1.0,"detection_enabled":true}}}`)
	r := f.run(t, "cameras", "list", "--json")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	var rows []cameraRow
	if err := json.Unmarshal([]byte(r.stdout), &rows); err != nil || len(rows) != 2 {
		t.Fatalf("%v %s", err, r.stdout)
	}
	if rows[0].Name != "back" || rows[0].Online || !rows[1].Online || !rows[1].DetectionEnabled {
		t.Fatalf("rows %+v", rows)
	}
}

func TestRecordingsSummaryCompactsHours(t *testing.T) {
	f := newFake(t)
	f.on("GET /front/recordings/summary", 200, `[{"day":"2026-12-19","events":3,"hours":[
		{"hour":"05","duration":3600},{"hour":"02","duration":3600},{"hour":"01","duration":3600},{"hour":"00","duration":1800}]}]`)
	r := runWith(t, map[string]string{"FRIGATE_URL": f.srv.URL, "TZ": "Europe/Berlin"}, "recordings", "summary", "front")
	if r.code != 0 || !strings.Contains(r.stdout, "00-02,05") || !strings.Contains(r.stdout, "3h30m0s") {
		t.Fatalf("%+v", r)
	}
	if q := f.last("GET /front/recordings/summary").query; !strings.Contains(q, "timezone=Europe%2FBerlin") {
		t.Errorf("query %q", q)
	}
	if r := f.run(t, "recordings", "summary", "front", "--tz", "Mars/Base"); r.code != exitUsage {
		t.Fatalf("bad tz: %+v", r)
	}
}

func TestRecordingClipRange(t *testing.T) {
	f := newFake(t)
	f.on("GET /front/start/1766228400/end/1766232000/clip.mp4", 200, "MP4")
	out := filepath.Join(t.TempDir(), "c.mp4")
	r := f.run(t, "recordings", "clip", "front", "--start", "1h", "-o", out)
	if r.code != 0 {
		t.Fatalf("%+v %v", r, f.requests())
	}
}

func TestExportsStartWaitDownload(t *testing.T) {
	f := newFake(t)
	f.on("POST /export/front/start/1766228400/end/1766232000", 200, `{"success":true,"export_id":"front_abc"}`)
	var polls int
	f.mu.Lock()
	f.routes["GET /exports/front_abc"] = func(w http.ResponseWriter, r *http.Request) {
		polls++
		inProgress := polls < 2
		json.NewEncoder(w).Encode(map[string]any{"id": "front_abc", "camera": "front", "name": "x",
			"date": 1766228400, "video_path": "/media/frigate/exports/front_abc.mp4", "in_progress": inProgress})
	}
	f.mu.Unlock()
	f.on("GET /exports/front_abc.mp4", 200, "VIDEO")
	out := filepath.Join(t.TempDir(), "e.mp4")
	r := f.run(t, "exports", "start", "front", "--start", "1h", "--name", "porch", "--download", "-o", out)
	if r.code != 0 {
		t.Fatalf("%+v %v", r, f.requests())
	}
	var body map[string]string
	json.Unmarshal([]byte(f.last("POST /export/front/start/1766228400/end/1766232000").body), &body)
	if body["name"] != "porch" || body["source"] != "recordings" {
		t.Fatalf("body %v", body)
	}
	if b, _ := os.ReadFile(out); string(b) != "VIDEO" || polls < 2 {
		t.Fatalf("file %q polls %d", b, polls)
	}
}

func TestExportDownloadInProgress(t *testing.T) {
	f := newFake(t)
	f.on("GET /exports/e1", 200, `{"id":"e1","video_path":"/media/frigate/exports/e1.mp4","in_progress":true}`)
	r := f.run(t, "exports", "download", "e1", "-o", filepath.Join(t.TempDir(), "x"))
	if r.code != exitError || !strings.Contains(r.stderr, "exports wait e1") {
		t.Fatalf("%+v", r)
	}
}

func TestCasesEditSendsOnlyGivenFields(t *testing.T) {
	f := newFake(t)
	f.on("PATCH /cases/c1", 200, `{"success":true}`)
	r := f.run(t, "cases", "edit", "c1", "--description", "")
	if r.code != 0 {
		t.Fatalf("%+v %v", r, f.requests())
	}
	var body map[string]any
	json.Unmarshal([]byte(f.last("PATCH /cases/c1").body), &body)
	if _, ok := body["name"]; ok {
		t.Fatalf("name sent: %v", body)
	}
	if v, ok := body["description"]; !ok || v != "" {
		t.Fatalf("description: %v", body)
	}
}

func TestCleanStripsControlChars(t *testing.T) {
	f := newFake(t)
	f.on("GET /events", 200, `[{"id":"e1","camera":"front","label":"person\u001b[31m","sub_label":"\u202eevil","start_time":1}]`)
	r := f.run(t, "events", "list")
	if r.code != 0 || strings.ContainsAny(r.stdout, "\x1b\u202e") {
		t.Fatalf("%q", r.stdout)
	}
}

func TestFlagsAfterArgsAndGlobalsAfterGroup(t *testing.T) {
	f := newFake(t)
	f.on("GET /events/e1", 200, `{"id":"e1","camera":"front","label":"car","start_time":1}`)
	r := runWith(t, map[string]string{}, "events", "--url", f.srv.URL, "show", "e1", "--json")
	if r.code != 0 || !strings.Contains(r.stdout, `"label": "car"`) {
		t.Fatalf("%+v", r)
	}
}

func TestParseAgo(t *testing.T) {
	berlin, _ := time.LoadLocation("Europe/Berlin")
	cases := map[string]time.Time{
		"2h":                   fixedNow.Add(-2 * time.Hour),
		"1.5d":                 fixedNow.Add(-36 * time.Hour),
		"2026-12-01":           time.Date(2026, 12, 1, 0, 0, 0, 0, berlin),
		"2026-12-01 18:30":     time.Date(2026, 12, 1, 18, 30, 0, 0, berlin),
		"2026-12-01T18:30:15":  time.Date(2026, 12, 1, 18, 30, 15, 0, berlin),
		"2026-12-01T18:30:00Z": time.Date(2026, 12, 1, 18, 30, 0, 0, time.UTC),
		"1766232000":           time.Unix(1766232000, 0),
		"1766232000.5":         time.Unix(1766232000, 500_000_000),
		"36500d":               fixedNow.Add(-36500 * 24 * time.Hour),
	}
	for in, want := range cases {
		got, err := parseAgo(in, fixedNow, berlin)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseAgo(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "soon", "-2h", "0d", "40000d", "36501d", "NaNd", "nand", "+Infd", "NaN", "0", "253402300800", "2026-02-30", "2026-12-01 25:00"} {
		if _, err := parseAgo(bad, fixedNow, berlin); err == nil {
			t.Errorf("parseAgo(%q) should fail", bad)
		}
	}
}

func TestURLCredentialsRefused(t *testing.T) {
	f := newFake(t)
	u := strings.Replace(f.srv.URL, "://", "://bob:hunter2pw@", 1)
	r := runWith(t, map[string]string{"FRIGATE_URL": u}, "system", "version")
	if r.code != exitError || strings.Contains(r.stdout+r.stderr, "hunter2pw") || len(f.requests()) != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestAuthorizationHeaderWithToken(t *testing.T) {
	f := newFake(t)
	f.on("GET /version", 200, "0.18.4")
	dir := t.TempDir()
	hf := filepath.Join(dir, "h")
	os.WriteFile(hf, []byte("Authorization: Basic cHJveHk6cHc=\n"), 0o600)
	r := runWith(t, map[string]string{"FRIGATE_URL": f.srv.URL, "FRIGATE_TOKEN": testToken, "FRIGATE_HEADER_FILE": hf}, "system", "version")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	h := f.last("GET /version").header
	if h.Get("Authorization") != "Basic cHJveHk6cHc=" || !strings.Contains(h.Get("Cookie"), "frigate_token=") {
		t.Fatalf("headers %v", h)
	}
}

func TestExportStartOutputChecks(t *testing.T) {
	f := newFake(t)
	if r := f.run(t, "exports", "start", "front", "--start", "1h", "-o", "x.mp4"); r.code != exitUsage {
		t.Fatalf("-o without --download: %+v", r)
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "have.mp4")
	os.WriteFile(out, []byte("x"), 0o644)
	if r := f.run(t, "exports", "start", "front", "--start", "1h", "--download", "-o", out); r.code != exitError || !strings.Contains(r.stderr, "exists") {
		t.Fatalf("existing file: %+v", r)
	}
	if r := f.run(t, "exports", "start", "front", "--start", "1h", "--download", "-o", filepath.Join(dir, "nope", "a.mp4")); r.code != exitError {
		t.Fatalf("missing dir: %+v", r)
	}
	if n := len(f.requests()); n != 0 {
		t.Fatalf("export started anyway: %d requests", n)
	}
}

func TestLocalZone(t *testing.T) {
	if z := localZone(":Europe/Berlin"); z != "Europe/Berlin" {
		t.Fatalf("colon form: %q", z)
	}
	if z := localZone("Not/AZone"); z != "" {
		t.Fatalf("bad zone: %q", z)
	}
}

func TestReviewClipUsesRecordings(t *testing.T) {
	f := newFake(t)
	f.on("GET /review/r1", 200, `{"id":"r1","camera":"front door","start_time":1766228400.25,"end_time":1766228460.5,"severity":"alert"}`)
	f.on("GET /front%20door/start/1766228395/end/1766228466/clip.mp4", 200, "MP4")
	out := filepath.Join(t.TempDir(), "r.mp4")
	r := f.run(t, "reviews", "clip", "r1", "--padding", "5s", "-o", out)
	if r.code != 0 {
		t.Fatalf("%+v %v", r, f.requests())
	}
	if b, _ := os.ReadFile(out); string(b) != "MP4" {
		t.Fatalf("clip %q", b)
	}
	for _, q := range f.requests() {
		if strings.HasPrefix(q.path, "/review/r1/clip") {
			t.Fatalf("asked for the 0.18-only review clip: %v", f.requests())
		}
	}
}

func TestReviewClipOngoingRunsToNow(t *testing.T) {
	f := newFake(t)
	f.on("GET /review/r2", 200, `{"id":"r2","camera":"front","start_time":1766231940.5,"end_time":null,"severity":"alert"}`)
	// padding moves the start back; the end stays at now
	f.on("GET /front/start/1766231935/end/1766232000/clip.mp4", 200, "MP4")
	out := filepath.Join(t.TempDir(), "r.mp4")
	if r := f.run(t, "reviews", "clip", "r2", "--padding", "5s", "-o", out); r.code != 0 {
		t.Fatalf("%+v %v", r, f.requests())
	}
}

func TestReviewClipRangeWholeSeconds(t *testing.T) {
	now := time.Unix(1766232000, 300_000_000)
	end := frigate.Timestamp(1766228460.2)
	for _, tc := range []struct {
		name       string
		r          frigate.ReviewSegment
		start, end int64
	}{
		{"whole start, fractional end", frigate.ReviewSegment{StartTime: 1766228400, EndTime: &end}, 1766228400, 1766228461},
		{"ongoing, fractional now", frigate.ReviewSegment{StartTime: 1766231940}, 1766231940, 1766232001},
		{"ongoing, clock behind", frigate.ReviewSegment{StartTime: 1766232100}, 1766232100, 1766232160},
	} {
		s, e := reviewClipRange(&tc.r, 0, now)
		if s.Unix() != tc.start || e.Unix() != tc.end || s.Nanosecond() != 0 || e.Nanosecond() != 0 {
			t.Errorf("%s: got %v..%v", tc.name, frigate.TimestampOf(s), frigate.TimestampOf(e))
		}
	}
}

func TestReviewClipChecksFileFirst(t *testing.T) {
	f := newFake(t)
	out := filepath.Join(t.TempDir(), "r.mp4")
	os.WriteFile(out, []byte("old"), 0o600)
	if r := f.run(t, "reviews", "clip", "r1", "-o", out); r.code != exitError || len(f.requests()) != 0 {
		t.Fatalf("%+v %v", r, f.requests())
	}
}

func TestReviewClipErrors(t *testing.T) {
	f := newFake(t)
	f.on("GET /review/gone", 404, `{"success":false,"message":"Review not found"}`)
	f.on("GET /review/flat", 200, `{"id":"flat","camera":"front","start_time":1766228400,"end_time":1766228400,"severity":"alert"}`)
	f.on("GET /review/norec", 200, `{"id":"norec","camera":"front","start_time":1766228400,"end_time":1766228460,"severity":"alert"}`)
	f.on("GET /front/start/1766228400/end/1766228460/clip.mp4", 400, `{"success":false,"message":"No recordings found for the specified time range"}`)
	dir := t.TempDir()
	for id, want := range map[string]int{"gone": exitNotFound, "flat": exitError, "norec": exitError} {
		r := f.run(t, "reviews", "clip", id, "-o", filepath.Join(dir, id+".mp4"))
		if r.code != want {
			t.Errorf("%s: want exit %d, got %+v", id, want, r)
		}
	}
	before := len(f.requests())
	if r := f.run(t, "reviews", "clip", "norec", "--padding", "-1s"); r.code != exitUsage || len(f.requests()) != before {
		t.Errorf("negative padding: %+v", r)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("left files behind: %v", entries)
	}
}
