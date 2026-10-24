package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testSim(t *testing.T) (*World, *tabAPI, http.Handler) {
	t.Helper()
	w := NewWorld()
	tab := newTab(w.Now, "http://sim:8095", t.TempDir(), t.TempDir(), false, false)
	tab.add("/v1/tab-info-service/racing/dates/2026-10-24/meetings", "jurisdiction=NSW",
		[]byte(`{"meetings":[{"meetingName":"ROYAL RANDWICK","location":"NSW","raceType":"R","venueMnemonic":"RAN","races":[{"raceNumber":1,"raceStatus":"Normal","scratchings":[{"runnerNumber":6,"bettingStatus":"Scratched"}]},{"raceNumber":2,"raceStatus":"Normal"}]},
		{"meetingName":"AINTREE","location":"UK","raceType":"R","venueMnemonic":"AIN","races":[{"raceNumber":1,"raceStatus":"Normal"}]}]}`))
	for _, n := range []string{"1", "2"} {
		var runners []string
		for i := 1; i <= 8; i++ {
			runners = append(runners, fmt.Sprintf(`{"runnerNumber":%d,"runnerName":"RUNNER %d","fixedOdds":{"bettingStatus":"Open"}}`, i, i))
		}
		tab.add("/v1/tab-info-service/racing/dates/2026-10-24/meetings/R/RAN/races/"+n, "jurisdiction=NSW", []byte(`{"raceNumber":`+n+`,"raceStatus":"Normal","runners":[`+strings.Join(runners, ",")+`]}`))
	}
	return w, tab, newRouter(w, tab, newTipsFeed(tab, 0))
}

func do(h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, strings.NewReader(body)))
	return rec
}

const meetingsURL = "/v1/tab-info-service/racing/dates/2026-10-24/meetings?jurisdiction=NSW"

func raceStatuses(t *testing.T, h http.Handler) []string {
	t.Helper()
	rec := do(h, "GET", meetingsURL, "")
	var v struct {
		Meetings []struct {
			Races []struct {
				Status string `json:"raceStatus"`
			} `json:"races"`
		} `json:"meetings"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &v) != nil {
		t.Fatalf("meetings: %d %s", rec.Code, rec.Body)
	}
	var out []string
	for _, r := range v.Meetings[0].Races {
		out = append(out, r.Status)
	}
	return out
}

func TestEachAPIIsServedAtItsRealPaths(t *testing.T) {
	_, _, h := testSim(t)
	if got := raceStatuses(t, h); got[0] != "Normal" {
		t.Fatalf("tab meetings: %v", got)
	}
	for _, p := range []string{"/racetips?date=2026-10-24", "/meetings?date=2026-10-24"} {
		if rec := do(h, "GET", p, ""); rec.Code != http.StatusNotImplemented {
			t.Errorf("%s: %d, want 501 for a fake not built yet", p, rec.Code)
		}
	}
	if rec := do(h, "GET", "/nothing-here", ""); rec.Code != 404 || !strings.Contains(rec.Body.String(), "no fake API serves") {
		t.Errorf("unknown path: %d %s", rec.Code, rec.Body)
	}
}

func TestFailureSwitchesAreOnePerAPIAndEndByThemselves(t *testing.T) {
	w, _, h := testSim(t)
	if rec := do(h, "POST", "/__sim/fail?api=tipsfeed&mode=down&seconds=30", ""); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	if rec := do(h, "GET", "/ott-tips", ""); rec.Code != 503 {
		t.Errorf("down: %d", rec.Code)
	}
	if got := raceStatuses(t, h); got[0] != "Normal" { // another API is not affected
		t.Errorf("tab affected by the tips feed's switch")
	}
	w.SetClock(time.Minute, time.Time{}) // past the 30 seconds
	if rec := do(h, "GET", "/ott-tips", ""); rec.Code != 200 {
		t.Errorf("after the switch ended: %d", rec.Code)
	}

	do(h, "POST", "/__sim/fail?api=tab&mode=empty", "")
	if rec := do(h, "GET", meetingsURL, ""); rec.Code != 200 || rec.Body.String() != `{"meetings":[]}` {
		t.Errorf("empty: %d %s", rec.Code, rec.Body)
	}
	do(h, "POST", "/__sim/fail?api=tab&mode=error", "")
	if rec := do(h, "GET", meetingsURL, ""); rec.Code != 500 {
		t.Errorf("error: %d", rec.Code)
	}
	do(h, "POST", "/__sim/fail?api=tab&mode=delay&delay=150ms", "")
	start := time.Now()
	if rec := do(h, "GET", meetingsURL, ""); rec.Code != 200 || time.Since(start) < 150*time.Millisecond {
		t.Errorf("delay: %d after %s", rec.Code, time.Since(start))
	}
	if rec := do(h, "POST", "/__sim/fail?api=tab&mode=sideways", ""); rec.Code != 400 {
		t.Errorf("bad mode: %d", rec.Code)
	}
	if rec := do(h, "POST", "/__sim/fail?api=nobody&mode=down", ""); rec.Code != 400 {
		t.Errorf("bad api: %d", rec.Code)
	}
	if rec := do(h, "GET", "/__sim/fail?api=tab&mode=down", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("a change must be a POST: %d", rec.Code)
	}
}

func TestTimelineChangesTheWorldAtTheRightTimeAndResetPutsItBack(t *testing.T) {
	w, _, h := testSim(t)
	body := `[{"at":"+10s","api":"tab","kind":"race-status","params":{"meeting":"R/RAN","race":"2","status":"Closed"}},{"at":"+1h","api":"tab","kind":"race-status","params":{"meeting":"R/RAN","race":"2","status":"Paying"}}]`
	if rec := do(h, "POST", "/__sim/timeline", body); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	w.Tick()
	if got := raceStatuses(t, h); got[1] != "Normal" {
		t.Fatalf("nothing is due yet: %v", got)
	}
	do(h, "POST", "/__sim/clock?offset=%2B30s", "")
	w.Tick()
	if got := raceStatuses(t, h); got[0] != "Normal" || got[1] != "Closed" {
		t.Fatalf("after 30s: %v", got)
	}
	do(h, "POST", "/__sim/clock?offset=%2B2h", "")
	w.Tick()
	if got := raceStatuses(t, h); got[1] != "Paying" {
		t.Fatalf("after 2h: %v", got)
	}
	tl := w.Timeline()
	if len(tl) != 2 || !tl[0].Done || !tl[1].Done {
		t.Fatalf("timeline: %+v", tl)
	}
	if rec := do(h, "POST", "/__sim/reset", ""); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	if got := raceStatuses(t, h); got[1] != "Normal" || len(w.Timeline()) != 0 {
		t.Fatalf("after reset: %v %v", got, w.Timeline())
	}
	if d := time.Since(w.Now()); d > time.Second || d < -time.Second {
		t.Errorf("the clock was not put back: %s", d)
	}
}

func TestEventsAreChecked(t *testing.T) {
	_, _, h := testSim(t)
	for name, c := range map[string]struct{ path, body string }{
		"unknown api":          {"/__sim/event", `{"api":"nobody","kind":"x"}`},
		"kind the api lacks":   {"/__sim/event", `{"api":"tab","kind":"scratch"}`},
		"fake not built":       {"/__sim/event", `{"api":"digiapi","kind":"x"}`},
		"missing params":       {"/__sim/event", `{"api":"tab","kind":"race-status","params":{"race":"1"}}`},
		"bad time in timeline": {"/__sim/timeline", `[{"at":"soon","api":"tab","kind":"race-status"}]`},
		"not a list":           {"/__sim/timeline", `{"at":"+1s"}`},
	} {
		if rec := do(h, "POST", c.path, c.body); rec.Code != 400 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if rec := do(h, "POST", "/__sim/event", `{"api":"tab","kind":"race-status","params":{"meeting":"R/RAN","race":"1","status":"Closed"}}`); rec.Code != 200 {
		t.Errorf("a good event: %d %s", rec.Code, rec.Body)
	}
	if got := raceStatuses(t, h); got[0] != "Closed" {
		t.Errorf("event not applied: %v", got)
	}
	rec := do(h, "GET", "/__sim/info", "")
	var info struct {
		APIs map[string]map[string]any `json:"apis"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &info) != nil || info.APIs["tab"]["built"] != true || info.APIs["digiapi"]["built"] != false || info.APIs["tipsfeed"]["built"] != true {
		t.Errorf("info: %d %s", rec.Code, rec.Body)
	}
}

func TestTheRecordedDayIsPresentedAsToday(t *testing.T) {
	fixed := time.Date(2026, 10, 24, 11, 0, 0, 0, sydney) // a Saturday; the recording is from the 7th
	tab := newTab(func() time.Time { return fixed }, "http://sim:8095", t.TempDir(), t.TempDir(), false, false)
	tab.add("/v1/tab-info-service/racing/dates/2026-10-07/meetings", "jurisdiction=NSW",
		[]byte(`{"meetings":[{"meetingName":"RANDWICK","location":"NSW","raceType":"R","venueMnemonic":"RAN","meetingDate":"2026-10-07","races":[{"raceNumber":1,"raceStartTime":"2026-10-07T03:20:00.000Z","raceStatus":"Normal"}]}]}`))
	tab.fromDate, tab.shift = "2026-10-07", 17*24*time.Hour
	if !tab.dayShifted() {
		t.Fatal("not shifted")
	}
	h := newRouter(NewWorld(), tab, newTipsFeed(tab, 0))
	rec := do(h, "GET", "/v1/tab-info-service/racing/dates/2026-10-24/meetings?jurisdiction=NSW", "")
	got := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(got, `"meetingDate":"2026-10-24"`) || !strings.Contains(got, "2026-10-24T03:20:00.000Z") || strings.Contains(got, "2026-10-07") {
		t.Fatalf("today's meetings: %d %s", rec.Code, got)
	}
	if rec := do(h, "GET", "/v1/tab-info-service/racing/dates/2026-10-07/meetings?jurisdiction=NSW", ""); rec.Code != 404 {
		t.Errorf("the recorded day under its old date is gone (it is today now): %d", rec.Code)
	}
	tab.add("/v1/tab-info-service/racing/dates", "jurisdiction=NSW", []byte(`{"dates":[{"_links":{"meetings":"https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/2026-10-07/meetings?jurisdiction=NSW"},"dateName":"today","meetingDate":"2026-10-07"},{"meetingDate":"2026-10-08"}]}`))
	if got := do(h, "GET", "/v1/tab-info-service/racing/dates?jurisdiction=NSW", "").Body.String(); !strings.Contains(got, `"meetingDate":"2026-10-24"`) || !strings.Contains(got, `"meetingDate":"2026-10-25"`) || !strings.Contains(got, "/dates/2026-10-24/meetings") {
		t.Errorf("the dates list: %s", got)
	}
	if d := tab.card().Date; d != "2026-10-24" {
		t.Errorf("the card's day: %s", d)
	}
}
