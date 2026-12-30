package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReviewsSummary(t *testing.T) {
	f := newFake(t)
	f.on("GET /review/summary", 200, `{"last24Hours":{"reviewed_alert":1,"reviewed_detection":null,"total_alert":3,"total_detection":5},
		"2025-12-19":{"reviewed_alert":2,"reviewed_detection":4,"total_alert":2,"total_detection":4},
		"2025-12-20":{"reviewed_alert":0,"reviewed_detection":1,"total_alert":1,"total_detection":2}}`)
	r := f.run(t, "reviews", "summary", "--camera", "front", "--tz", "America/Chicago")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	q := f.last("GET /review/summary").query
	if !strings.Contains(q, "cameras=front") || !strings.Contains(q, "timezone=America%2FChicago") {
		t.Errorf("query %q", q)
	}
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	if len(lines) != 4 {
		t.Fatalf("want header, 24h and 2 days:\n%s", r.stdout)
	}
	if f := strings.Fields(lines[1]); strings.Join(f, " ") != "24h 3 2 5 5" {
		t.Errorf("24h row %q", lines[1])
	}
	if !strings.HasPrefix(lines[2], "2025-12-20") || !strings.HasPrefix(lines[3], "2025-12-19") {
		t.Errorf("days not newest first:\n%s", r.stdout)
	}
	r = f.run(t, "reviews", "summary", "--days", "1", "--json")
	var s struct {
		Days []struct{ Day string }
	}
	if err := json.Unmarshal([]byte(r.stdout), &s); err != nil || len(s.Days) != 1 || s.Days[0].Day != "2025-12-20" {
		t.Fatalf("--days 1: %v %+v", err, r)
	}
	if r := f.run(t, "reviews", "summary", "--days", "-1"); r.code != exitUsage {
		t.Errorf("negative --days: %+v", r)
	}
}

func TestReviewsDeleteNeedsYes(t *testing.T) {
	f := newFake(t)
	f.on("POST /reviews/delete", 200, `{"success":true}`)
	f.on("GET /review/r1", 200, `{"id":"r1","camera":"front","start_time":1766232000,"end_time":1766232090,"severity":"alert","data":{}}`)
	f.on("GET /review/r2", 200, `{"id":"r2","camera":"front","start_time":1766232000,"end_time":1766232090,"severity":"alert","data":{}}`)
	r := f.run(t, "reviews", "delete", "r1", "r2")
	if r.code != exitError || len(f.requests()) != 0 || !strings.Contains(r.stderr, "recordings") {
		t.Fatalf("without --yes: %+v", r)
	}
	r = f.run(t, "reviews", "delete", "r1", "r2", "r1", "--yes")
	if r.code != 0 || !strings.Contains(r.stdout, "deleted: 2") {
		t.Fatalf("%+v", r)
	}
	var body struct {
		IDs []string `json:"ids"`
	}
	json.Unmarshal([]byte(f.last("POST /reviews/delete").body), &body)
	if strings.Join(body.IDs, ",") != "r1,r2" {
		t.Fatalf("body %+v", body)
	}
}

func TestEventsTimeline(t *testing.T) {
	f := newFake(t)
	f.on("GET /timeline", 200, `[
		{"timestamp":1766232000.5,"camera":"front","source":"tracked_object","source_id":"e1","class_type":"visible","data":{"label":"person","sub_label":["Alice",0.9],"score":0.82}},
		{"timestamp":1766232003,"camera":"front","source":"tracked_object","source_id":"e1","class_type":"entered_zone","data":{"label":"person","zones":["porch","yard"]}},
		{"timestamp":1766232004,"camera":"front","source":"tracked_object","source_id":"e1","class_type":"attribute","data":{"label":"person","attribute":"face"}}]`)
	r := f.run(t, "events", "timeline", "e1", "e2", "--limit", "20", "--utc")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	q := f.last("GET /timeline").query
	if !strings.Contains(q, "source_id=e1%2Ce2") && !strings.Contains(q, "source_id=e1,e2") {
		t.Errorf("query %q", q)
	}
	if !strings.Contains(q, "limit=20") {
		t.Errorf("query %q", q)
	}
	for _, want := range []string{"2025-12-20 12:00:00", "visible", "person (Alice)", "score 82%", "entered_zone", "porch,yard", "attribute", "face"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("table lacks %q:\n%s", want, r.stdout)
		}
	}
	if r := f.run(t, "events", "timeline"); r.code != exitUsage {
		t.Errorf("no IDs or camera: %+v", r)
	}
	f.on("GET /timeline", 200, `[]`)
	r = f.run(t, "events", "timeline", "--camera", "back", "--json")
	if r.code != 0 || strings.TrimSpace(r.stdout) != "[]" {
		t.Errorf("empty: %+v", r)
	}
	if q := f.last("GET /timeline").query; q != "camera=back" {
		t.Errorf("camera query %q", q)
	}
}

func TestEventsLookups(t *testing.T) {
	f := newFake(t)
	f.on("GET /labels", 200, `["car","person"]`)
	f.on("GET /sub_labels", 200, `["Alice","Bob"]`)
	f.on("GET /recognized_license_plates", 200, `["ABC123","XYZ\u001b[2J"]`)
	r := f.run(t, "events", "labels", "--camera", "front")
	if r.code != 0 || r.stdout != "car\nperson\n" {
		t.Fatalf("labels: %+v", r)
	}
	if q := f.last("GET /labels").query; q != "camera=front" {
		t.Errorf("labels query %q", q)
	}
	r = f.run(t, "events", "sublabels", "--split", "--json")
	if r.code != 0 || !strings.Contains(r.stdout, `"Bob"`) {
		t.Fatalf("sublabels: %+v", r)
	}
	if q := f.last("GET /sub_labels").query; q != "split_joined=1" {
		t.Errorf("sublabels query %q", q)
	}
	r = f.run(t, "events", "plates")
	if r.code != 0 || strings.Contains(r.stdout, "\x1b") || !strings.Contains(r.stdout, "ABC123") {
		t.Fatalf("plates: %q", r.stdout)
	}
}

func TestEventsPlatesOldServer(t *testing.T) {
	f := newFake(t)
	f.on("GET /recognized_license_plates", 404, `{"success":false,"message":"Camera not found"}`)
	r := f.run(t, "events", "plates")
	if r.code == 0 || !strings.Contains(r.stderr, "0.16") {
		t.Fatalf("%+v", r)
	}
}

func TestEventsPlate(t *testing.T) {
	f := newFake(t)
	f.on("POST /events/e1/recognized_license_plate", 200, `{"success":true}`)
	r := f.run(t, "events", "plate", "e1", "ABC123", "--score", "0.9")
	if r.code != 0 || !strings.Contains(r.stdout, "set: 1") {
		t.Fatalf("%+v", r)
	}
	if b := f.last("POST /events/e1/recognized_license_plate").body; !strings.Contains(b, `"ABC123"`) {
		t.Errorf("body %q", b)
	}
	if r := f.run(t, "events", "plate", "e1", "X", "--score", "2"); r.code != exitUsage {
		t.Errorf("bad score: %+v", r)
	}
}

func TestReviewsDeleteChecksFirst(t *testing.T) {
	f := newFake(t)
	f.on("POST /reviews/delete", 200, `{"success":true}`)
	f.on("GET /review/r1", 200, `{"id":"r1","camera":"front","start_time":1766232000,"end_time":1766232090,"severity":"alert","data":{}}`)
	f.on("GET /review/live", 200, `{"id":"live","camera":"front","start_time":1766232000,"end_time":null,"severity":"alert","data":{}}`)
	r := f.run(t, "reviews", "delete", "r1", "nope", "--yes")
	if r.code != exitNotFound || !strings.Contains(r.stderr, "nothing deleted") {
		t.Fatalf("unknown ID: %+v", r)
	}
	r = f.run(t, "reviews", "delete", "r1", "live", "--yes")
	if r.code != exitError || !strings.Contains(r.stderr, "in progress") {
		t.Fatalf("in progress: %+v", r)
	}
	for _, q := range f.requests() {
		if q.method == "POST" {
			t.Fatalf("a delete was sent: %+v", q)
		}
	}
	if r := f.run(t, "reviews", "delete", "", "--yes"); r.code != exitUsage {
		t.Errorf("empty ID: %+v", r)
	}
}

func TestLookupArgChecks(t *testing.T) {
	f := newFake(t)
	for _, args := range [][]string{
		{"events", "timeline", ""},
		{"events", "timeline", "--camera", "a,b"},
		{"events", "labels", "--camera", "a,b"},
		{"events", "plate", "e1", "", "--score", "0.5"},
		{"events", "plate", "e1", strings.Repeat("X", 101)},
	} {
		if r := f.run(t, args...); r.code != exitUsage {
			t.Errorf("%v: %+v", args, r)
		}
	}
	if n := len(f.requests()); n != 0 {
		t.Errorf("%d requests sent", n)
	}
}
