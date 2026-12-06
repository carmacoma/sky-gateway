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

// writeGatewayDay writes a gateway day file as the gateway does (gateway/record.go): one JSON line to a gzip member, each line with upstream, url, status, at, the
// answer as JSON in body or as text.
func writeGatewayDay(t *testing.T, path string, lines ...string) {
	t.Helper()
	var buf bytes.Buffer
	for _, line := range lines {
		zw := gzip.NewWriter(&buf)
		if _, err := zw.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

const gwBase = "https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/2026-10-14/meetings"

// The gateway's own recording is a recording: a folder of <upstream>-<day>.jsonl.gz, TAB's files and TAB's 200 lines with a JSON body used, the latest answer for a URL
// last (the sim keeps the last), what other upstreams said left out, and the links in an answer as TAB sent them (the gateway records below its own rewriting), which the
// sim points at itself like any other.
func TestTheGatewaysRecordingIsARecording(t *testing.T) {
	dir := t.TempDir()
	// two days, written out of order by name, with a failure, a text line, a line of another upstream in a tab file and a digiapi file
	writeGatewayDay(t, filepath.Join(dir, "tab-2026-10-15.jsonl.gz"),
		`{"at":"2026-10-15T00:00:05.250Z","upstream":"tab","url":"`+gwBase+`/R/EAG/races/1?jurisdiction=NSW","status":200,"ms":120,"contentType":"application/json","bytes":60,"body":{"raceNumber":1,"runners":[{"runnerNumber":1,"runnerName":"SECOND"}]}}`)
	writeGatewayDay(t, filepath.Join(dir, "tab-2026-10-14.jsonl.gz"),
		`{"at":"2026-10-14T23:59:00Z","upstream":"tab","url":"`+gwBase+`?jurisdiction=NSW","status":200,"ms":90,"contentType":"application/json","bytes":200,"body":{"meetings":[{"meetingName":"EAGLE FARM","location":"QLD","raceType":"R","venueMnemonic":"EAG","_links":{"self":"https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/2026-10-14/meetings/R/EAG"},"races":[{"raceNumber":1}]}]}}`,
		`{"at":"2026-10-14T23:59:01Z","upstream":"tab","url":"`+gwBase+`/R/EAG/races/1?jurisdiction=NSW","status":200,"ms":80,"contentType":"application/json","bytes":60,"body":{"raceNumber":1,"runners":[{"runnerNumber":1,"runnerName":"FIRST"}]}}`,
		`{"at":"2026-10-14T23:59:02Z","upstream":"tab","url":"`+gwBase+`/R/EAG/races/2?jurisdiction=NSW","status":503,"ms":3,"error":"upstream said 503","bytes":0}`,
		`{"at":"2026-10-14T23:59:03Z","upstream":"tab","url":"`+gwBase+`/R/EAG/races/3?jurisdiction=NSW","status":200,"ms":3,"contentType":"text/plain","bytes":2,"text":"ok"}`,
		`{"at":"2026-10-14T23:59:04Z","upstream":"ras","url":"https://demogql.dev.racingandsports.com/query?x=1","status":200,"ms":3,"contentType":"application/json","bytes":2,"body":{"data":{}}}`)
	writeGatewayDay(t, filepath.Join(dir, "digiapi-2026-10-14.jsonl.gz"),
		`{"at":"2026-10-14T23:59:05Z","upstream":"digiapi","url":"http://digi.example/meetings?date=2026-10-14","status":200,"ms":3,"contentType":"application/json","bytes":2,"body":{"data":[]}}`)

	entries, err := readRecording(dir)
	if err != nil || len(entries) != 3 {
		t.Fatalf("%d entries, %v: want the tab meetings and the race twice (the 503, the text, RAS and the digiapi file are left out)", len(entries), err)
	}
	for i := 1; i < len(entries); i++ {
		if entries[i].SavedAt.Before(entries[i-1].SavedAt) {
			t.Errorf("not oldest first at %d: %v", i, entries)
		}
	}

	tab := newTab(NewWorld().Now, "http://sim:8095", dir, t.TempDir(), false, false, false)
	h := newRouter(NewWorld(), tab, newTipsFeed(tab, 0))
	race := do(h, "GET", "/v1/tab-info-service/racing/dates/2026-10-14/meetings/R/EAG/races/1?jurisdiction=NSW", "")
	if race.Code != 200 || !bytes.Contains(race.Body.Bytes(), []byte("SECOND")) || bytes.Contains(race.Body.Bytes(), []byte("FIRST")) {
		t.Errorf("the latest answer for a URL wins: %d %s", race.Code, race.Body.String())
	}
	list := do(h, "GET", "/v1/tab-info-service/racing/dates/2026-10-14/meetings?jurisdiction=NSW", "")
	if list.Code != 200 || !bytes.Contains(list.Body.Bytes(), []byte("http://sim:8095/v1/tab-info-service/racing/dates/2026-10-14/meetings/R/EAG")) || bytes.Contains(list.Body.Bytes(), []byte("api.beta.tab.com.au")) {
		t.Errorf("TAB's links must point at the sim: %d %s", list.Code, list.Body.String())
	}
	if gone := do(h, "GET", "/v1/tab-info-service/racing/dates/2026-10-14/meetings/R/EAG/races/2?jurisdiction=NSW", ""); gone.Code != 404 {
		t.Errorf("a recorded failure is not an answer: %d", gone.Code)
	}
	if n := tab.count; n != 3 {
		t.Errorf("count %d", n)
	}

	// one day's file by name, and several, comma separated (as crawls are), read the same way
	one := filepath.Join(dir, "tab-2026-10-14.jsonl.gz")
	if e, err := readRecording(one); err != nil || len(e) != 2 {
		t.Errorf("one day file: %d entries, %v", len(e), err)
	}
	if e, err := readRecording(one + "," + filepath.Join(dir, "tab-2026-10-15.jsonl.gz")); err != nil || len(e) != 3 || !e[2].SavedAt.After(e[1].SavedAt) {
		t.Errorf("two day files: %d entries, %v", len(e), err)
	}
}
