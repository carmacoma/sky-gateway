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
	tab := newTab(w.Now, "http://sim:8095", t.TempDir(), t.TempDir(), false, false, false)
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
	for _, p := range []string{"/ott-tips?server=c&legacy=0&asjson=true&limit=5000", "/meetings?date=2026-10-24&tabState=NSW&server=c"} {
		if rec := do(h, "GET", p, ""); rec.Code != 200 {
			t.Errorf("%s: %d", p, rec.Code)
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
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &info) != nil || info.APIs["tab"]["built"] != true || info.APIs["digiapi"]["built"] != true || info.APIs["tipsfeed"]["built"] != true {
		t.Errorf("info: %d %s", rec.Code, rec.Body)
	}
}

func TestTheRecordedDayIsPresentedAsToday(t *testing.T) {
	fixed := time.Date(2026, 10, 24, 11, 0, 0, 0, sydney) // a Saturday; the recording is from the 7th
	tab := newTab(func() time.Time { return fixed }, "http://sim:8095", t.TempDir(), t.TempDir(), false, false, false)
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

func TestReplayPlaysAFinishedDayOutByTheClock(t *testing.T) {
	now := time.Date(2026, 10, 24, 11, 0, 0, 0, time.UTC)
	clock := now
	tab := newTab(func() time.Time { return clock }, "http://sim", t.TempDir(), t.TempDir(), false, true, true)
	// a finished day: three races at 10:00, 11:30 and 12:00 UTC, all Paying with a result, one abandoned
	list := `{"meetings":[{"meetingName":"X","location":"NSW","raceType":"R","venueMnemonic":"XXX","races":[
		{"raceNumber":1,"raceStatus":"Paying","raceStartTime":"2026-10-24T10:00:00Z","results":[[1]]},
		{"raceNumber":2,"raceStatus":"Paying","raceStartTime":"2026-10-24T11:30:00Z","results":[[2]]},
		{"raceNumber":3,"raceStatus":"Abandoned","raceStartTime":"2026-10-24T12:00:00Z","results":[]}]}]}`
	tab.add("/v1/tab-info-service/racing/dates/2026-10-24/meetings", "jurisdiction=NSW", []byte(list))
	tab.add("/v1/tab-info-service/racing/dates/2026-10-24/meetings/R/XXX/races/2", "jurisdiction=NSW", []byte(`{"raceNumber":2,"raceStatus":"Paying","raceStartTime":"2026-10-24T11:30:00Z","results":[[2]],"runners":[]}`))
	tab.fromDate = "2026-10-24"
	tab.shift = tab.computeShift() // the first race, at 10:00, is past: the day moves to start five minutes from now
	if want := 65 * time.Minute; tab.shift != want {
		t.Fatalf("shift %s, want %s", tab.shift, want)
	}
	h := newRouter(NewWorld(), tab, newTipsFeed(tab, 0))
	status := func(race int) (string, string) {
		rec := do(h, "GET", meetingsURL, "")
		var v struct {
			Meetings []struct {
				Races []struct {
					N       int             `json:"raceNumber"`
					Status  string          `json:"raceStatus"`
					Results json.RawMessage `json:"results"`
				} `json:"races"`
			} `json:"meetings"`
		}
		if json.Unmarshal(rec.Body.Bytes(), &v) != nil || len(v.Meetings) == 0 {
			t.Fatalf("meetings: %d %s", rec.Code, rec.Body)
		}
		for _, r := range v.Meetings[0].Races {
			if r.N == race {
				return r.Status, string(r.Results)
			}
		}
		return "", ""
	}
	// now = 11:00. Race 1 starts at 11:05 (shifted), race 2 at 12:35, race 3 at 13:05
	if st, res := status(1); st != "Normal" || res != "[]" {
		t.Errorf("before the start: %s %s", st, res)
	}
	clock = now.Add(6 * time.Minute) // 11:06: race 1 started a minute ago
	if st, res := status(1); st != "Closed" || res != "[]" {
		t.Errorf("just started: %s %s", st, res)
	}
	clock = now.Add(10 * time.Minute)
	if st, res := status(1); st != "Paying" || res != "[[1]]" {
		t.Errorf("after: %s %s", st, res)
	}
	if st, _ := status(2); st != "Normal" {
		t.Errorf("race 2 is hours away: %s", st)
	}
	if st, _ := status(3); st != "Abandoned" {
		t.Errorf("an abandoned race stays so: %s", st)
	}
	// the race detail follows the same clock, and an event still wins
	detail := "/v1/tab-info-service/racing/dates/2026-10-24/meetings/R/XXX/races/2?jurisdiction=NSW"
	if got := do(h, "GET", detail, "").Body.String(); !strings.Contains(got, `"raceStatus":"Normal"`) || !strings.Contains(got, `"results":[]`) {
		t.Errorf("detail: %s", got)
	}
	do(h, "POST", "/__sim/event", `{"api":"tab","kind":"race-status","params":{"meeting":"R/XXX","race":"2","status":"Interim"}}`)
	if got := do(h, "GET", detail, "").Body.String(); !strings.Contains(got, `"raceStatus":"Interim"`) {
		t.Errorf("an event should win over the replay: %s", got)
	}
}

// A replayed race shows the price each runner had at the world's now, from its own history: early prices first, the jump price at the end, and a
// runner with no history keeps the recorded one.
func TestReplayPutsBackThePricesOfTheTime(t *testing.T) {
	start := "2026-10-25T05:00:00.000Z"
	race := func() map[string]any {
		var d map[string]any
		body := `{"raceStartTime":"` + start + `","raceStatus":"Paying","runners":[
			{"runnerNumber":1,"fixedOdds":{"returnWin":4,"returnWinTime":"2026-10-25T04:55:00.000Z","returnHistory":[
				{"returnWin":4,"returnWinTime":"2026-10-25T04:55:00.000Z"},{"returnWin":5,"returnWinTime":"2026-10-25T03:00:00.000Z"},{"returnWin":6,"returnWinTime":"2026-10-25T01:00:00.000Z"}],
				"flucs":[{"returnWin":5,"returnWinTime":"2026-10-25T03:00:00.000Z"},{"returnWin":6,"returnWinTime":"2026-10-25T01:00:00.000Z"}]}},
			{"runnerNumber":2,"fixedOdds":{"returnWin":9}}]}`
		if err := json.Unmarshal([]byte(body), &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	price := func(at string, runner int) (any, int, int) {
		d := race()
		now, _ := time.Parse(time.RFC3339, at)
		applyReplay(d, now)
		fo := d["runners"].([]any)[runner-1].(map[string]any)["fixedOdds"].(map[string]any)
		h, _ := fo["returnHistory"].([]any)
		f, _ := fo["flucs"].([]any)
		return fo["returnWin"], len(h), len(f)
	}
	for _, c := range []struct {
		at          string
		win         float64
		hist, flucs int
	}{{"2026-10-25T02:00:00Z", 6, 1, 1}, {"2026-10-25T03:30:00Z", 5, 2, 2}, {"2026-10-25T04:56:00Z", 4, 3, 2}} {
		win, hist, flucs := price(c.at, 1)
		if f, _ := win.(float64); f != c.win || hist != c.hist || flucs != c.flucs {
			t.Errorf("at %s: price %v, %d history, %d flucs; want %v, %d, %d", c.at, win, hist, flucs, c.win, c.hist, c.flucs)
		}
	}
	if win, _, _ := price("2026-10-25T02:00:00Z", 2); win != float64(9) {
		t.Errorf("a runner with no history keeps its price: %v", win)
	}
}

// Several crawls of a day give the tote a line of prices; replay puts back the latest one at or before now, with the latest four as marketMovers,
// and leaves a scratched runner and a runner with no price yet as they were.
func TestReplayPutsBackTheTotePrices(t *testing.T) {
	tab := newTab(NewWorld().Now, "http://sim", t.TempDir(), t.TempDir(), false, false, true)
	path := "/v1/tab-info-service/racing/dates/2026-10-25/meetings/R/AAA/races/1"
	detail := func(win string, movers string) []byte {
		return []byte(`{"runners":[{"runnerNumber":1,"parimutuel":{"returnWin":` + win + `,"bettingStatus":"Open","marketMovers":[` + movers + `]}},
			{"runnerNumber":2,"parimutuel":{"returnWin":0,"bettingStatus":"Scratched","marketMovers":[{"returnWin":7,"returnWinTime":"2026-10-25T01:00:00.000Z"}]}}]}`)
	}
	tab.addTote(path, detail("5", `{"returnWin":5,"returnWinTime":"2026-10-25T02:00:00.000Z"},{"returnWin":6,"returnWinTime":"2026-10-25T01:00:00.000Z"}`), time.Date(2026, 10, 25, 2, 30, 0, 0, time.UTC))
	tab.addTote(path, detail("3", `{"returnWin":4,"returnWinTime":"2026-10-25T03:00:00.000Z"},{"returnWin":5,"returnWinTime":"2026-10-25T02:00:00.000Z"}`), time.Date(2026, 10, 25, 4, 30, 0, 0, time.UTC))
	at := func(now string) map[string]any {
		var d map[string]any
		if err := json.Unmarshal(detail("9", `{"returnWin":9,"returnWinTime":"2026-10-25T09:00:00.000Z"}`), &d); err != nil {
			t.Fatal(err)
		}
		n, _ := time.Parse(time.RFC3339, now)
		replayTote(d, n, tab.tote[path], timeMap{})
		return d["runners"].([]any)[0].(map[string]any)["parimutuel"].(map[string]any)
	}
	for _, c := range []struct {
		now    string
		win    float64
		movers int
	}{{"2026-10-25T01:30:00Z", 6, 1}, {"2026-10-25T02:10:00Z", 5, 2}, {"2026-10-25T02:40:00Z", 5, 3}, {"2026-10-25T03:30:00Z", 4, 4}, {"2026-10-25T05:00:00Z", 3, 4}} {
		p := at(c.now)
		if p["returnWin"] != c.win || len(p["marketMovers"].([]any)) != c.movers {
			t.Errorf("at %s: %v with %d movers; want %v with %d", c.now, p["returnWin"], len(p["marketMovers"].([]any)), c.win, c.movers)
		}
	}
	if p := at("2026-10-25T00:30:00Z"); p["returnWin"] != float64(6) || len(p["marketMovers"].([]any)) != 1 {
		t.Errorf("before the first price the first one stands: %v", p["returnWin"])
	}
	var d map[string]any
	if err := json.Unmarshal(detail("9", ""), &d); err != nil {
		t.Fatal(err)
	}
	replayTote(d, time.Date(2026, 10, 25, 5, 0, 0, 0, time.UTC), tab.tote[path], timeMap{})
	if sc := d["runners"].([]any)[1].(map[string]any)["parimutuel"].(map[string]any); sc["returnWin"] != float64(0) {
		t.Errorf("a scratched runner keeps its price: %v", sc["returnWin"])
	}
}

// Place and exotic prices have one value per crawl; replay works out the price in a straight line between the two crawls the clock is between.
func TestReplayDriftsPlaceAndExoticPricesBetweenCrawls(t *testing.T) {
	tab := newTab(NewWorld().Now, "http://sim", t.TempDir(), t.TempDir(), false, false, true)
	path := "/v1/tab-info-service/racing/dates/2026-10-25/meetings/R/AAA/races/1"
	t0 := time.Date(2026, 10, 25, 2, 0, 0, 0, time.UTC)
	detail := func(place, exact, fixed string) []byte {
		return []byte(`{"runners":[{"runnerNumber":1,"parimutuel":{"returnPlace":` + place + `,"returnExact2":` + exact + `,"bettingStatus":"Open"},"fixedOdds":{"returnPlace":` + fixed + `,"bettingStatus":"Open"}},
			{"runnerNumber":2,"parimutuel":{"returnPlace":0,"returnExact2":0,"bettingStatus":"Open"},"fixedOdds":{"returnPlace":0,"bettingStatus":"Open"}}]}`)
	}
	tab.addPlace(path, detail("2", "10", "3"), t0)
	tab.addPlace(path, detail("4", "20", "5"), t0.Add(2*time.Hour))
	price := func(now time.Time, field string) any {
		var d map[string]any
		if err := json.Unmarshal(detail("9", "9", "9"), &d); err != nil {
			t.Fatal(err)
		}
		replayPlace(d, now, tab.place[path], timeMap{})
		r := d["runners"].([]any)[0].(map[string]any)
		if field == "fixed" {
			return r["fixedOdds"].(map[string]any)["returnPlace"]
		}
		return r["parimutuel"].(map[string]any)[field]
	}
	for _, c := range []struct {
		at                  time.Time
		place, exact, fixed float64
	}{
		{t0.Add(-time.Hour), 2, 10, 3}, {t0.Add(time.Hour), 3, 15, 4}, {t0.Add(30 * time.Minute), 2.5, 12.5, 3.5}, {t0.Add(3 * time.Hour), 4, 20, 5},
	} {
		if p, e, f := price(c.at, "returnPlace"), price(c.at, "returnExact2"), price(c.at, "fixed"); p != c.place || e != c.exact || f != c.fixed {
			t.Errorf("at +%s: place %v exacta %v fixed %v; want %v %v %v", c.at.Sub(t0), p, e, f, c.place, c.exact, c.fixed)
		}
	}
	// runner 2 has no price in either crawl: it stays at 0

	pool := "/v1/tab-info-service/racing/dates/2026-10-25/meetings/R/AAA/races/1/pools/Quinella/approximates"
	tab.addApprox(pool, []byte(`{"approximates":[{"selections":[1,2],"return":10},{"selections":[1,3],"return":0},{"selections":[2,3],"return":8}]}`), t0)
	tab.addApprox(pool, []byte(`{"approximates":[{"selections":[1,2],"return":20},{"selections":[1,3],"return":6},{"selections":[2,3],"return":4}]}`), t0.Add(2*time.Hour))
	var d map[string]any
	if err := json.Unmarshal([]byte(`{"approximates":[{"selections":[1,2],"return":99},{"selections":[1,3],"return":99},{"selections":[2,3],"return":99},{"selections":[3,4],"return":99}]}`), &d); err != nil {
		t.Fatal(err)
	}
	replayApprox(d, t0.Add(time.Hour), tab.approx[pool], timeMap{})
	got := []any{}
	for _, e := range d["approximates"].([]any) {
		got = append(got, e.(map[string]any)["return"])
	}
	// 1-2 drifts 10 to 20, 1-3 had no pool at first so stays 0, 2-3 drifts 8 to 4, 3-4 is in neither crawl and keeps what it had
	if fmt.Sprint(got) != "[15 0 6 99]" {
		t.Errorf("exotic prices: %v", got)
	}
}

// SIM_DATA may be several crawl files; with SIM_DATA_ROOT the names in it are relative to that folder (docker compose gives names only).
func TestResolveDataPutsTheRootInFrontOfRelativeNames(t *testing.T) {
	for _, c := range []struct{ spec, root, want string }{
		{"live", "", "live"},
		{"live", "/fixtures", "/fixtures/live"},
		{"a.jsonl.gz,b.jsonl.gz", "/fixtures", "/fixtures/a.jsonl.gz,/fixtures/b.jsonl.gz"},
		{"a.jsonl.gz, /elsewhere/b.jsonl.gz", "/fixtures", "/fixtures/a.jsonl.gz,/elsewhere/b.jsonl.gz"},
		{"../fixtures/live", "", "../fixtures/live"},
	} {
		if got := resolveData(c.spec, c.root); got != c.want {
			t.Errorf("resolveData(%q, %q) = %q, want %q", c.spec, c.root, got, c.want)
		}
	}
}

// Crawls of two days (SIM_DAY names the first): a later crawl's dates list says its own day is today, and must not replace the presented day's.
func TestTodayIsPicksTheDatesListOfThePresentedDay(t *testing.T) {
	list := func(today string) []byte {
		return []byte(`{"dates":[{"meetingDate":"` + today + `","dateName":"today"},{"meetingDate":"2099-01-01","dateName":"tomorrow"}]}`)
	}
	if !todayIs(list("2026-10-25"), "2026-10-25") || todayIs(list("2026-10-26"), "2026-10-25") || !todayIs(list("2026-10-26"), "") {
		t.Error("todayIs does not follow the day asked for")
	}
}
