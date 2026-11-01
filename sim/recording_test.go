package main

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

// A crawl (`server crawl`) is lines of JSON in gzip members; the 200s with a body are the recording. Made through the gateway, its URLs and links
// carry /tab/v1/..., which the fake answers at /v1/....
func TestACrawlFileIsARecording(t *testing.T) {
	var buf bytes.Buffer
	for _, line := range []string{
		`{"url":"http://localhost:8081/tab/v1/tab-info-service/racing/dates/2026-10-14/meetings?jurisdiction=NSW","status":200,"fetchedAt":"2026-10-14T01:00:00Z","body":{"meetings":[{"meetingName":"EAGLE FARM","location":"QLD","raceType":"R","venueMnemonic":"EAG","races":[{"raceNumber":1,"_links":{"self":"http://localhost:8081/tab/v1/x"}}]}]}}`,
		`{"url":"http://localhost:8081/tab/v1/tab-info-service/racing/dates/2026-10-14/meetings/R/EAG/races/1?jurisdiction=NSW","status":200,"fetchedAt":"2026-10-14T01:00:01Z","body":{"raceNumber":1,"runners":[{"runnerNumber":1,"runnerName":"A"}]}}`,
		`{"url":"http://localhost:8081/tab/v1/tab-info-service/racing/dates/2026-10-14/meetings/R/EAG/races/2?jurisdiction=NSW","status":404,"fetchedAt":"2026-10-14T01:00:02Z"}`,
		`{"url":"http://localhost:8081/tab/v1/tab-info-service/racing/dates/2026-10-30/meetings?jurisdiction=NSW","status":200,"fetchedAt":"2026-10-14T01:00:03Z","body":{"meetings":[{"meetingName":"LATER","fixedOddsOnly":true,"races":[]}]}}`,
	} {
		zw := gzip.NewWriter(&buf) // one member per line, as the crawl writes them
		if _, err := zw.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(t.TempDir(), "crawl.jsonl.gz")
	if err := os.WriteFile(file, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := readRecording(file)
	if err != nil || len(entries) != 3 {
		t.Fatalf("%d entries, %v (the 404 is left out)", len(entries), err)
	}
	tab := newTab(NewWorld().Now, "http://sim:8095", file, t.TempDir(), false, false, false)
	if tab.count != 3 {
		t.Errorf("count %d", tab.count)
	}
	// the day with race details is the one presented, not the later day that only has a listing
	if p, _ := tab.latestMeetingsPath(); p != "/v1/tab-info-service/racing/dates/2026-10-14/meetings" {
		t.Errorf("presented day: %s", p)
	}
	c := tab.card()
	if len(c.Meetings) != 1 || c.Meetings[0].Venue != "EAG" || len(c.Meetings[0].Races[0].Runners) != 1 {
		t.Errorf("card: %+v", c)
	}
	h := newRouter(NewWorld(), tab, newTipsFeed(tab, 0))
	rec := do(h, "GET", "/v1/tab-info-service/racing/dates/2026-10-14/meetings?jurisdiction=NSW", "")
	if rec.Code != 200 || !bytes.Contains(rec.Body.Bytes(), []byte(`"self":"http://sim:8095/v1/x"`)) {
		t.Errorf("links should point at the sim without the gateway's /tab: %d %s", rec.Code, rec.Body)
	}
}
