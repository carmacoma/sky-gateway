package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func feedRows(t *testing.T, h http.Handler) []tipRow {
	t.Helper()
	rec := do(h, "GET", "/ott-tips?server=c&legacy=0&asjson=true&limit=5000", "")
	var msgs []tipMessage
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &msgs) != nil || len(msgs) != 1 || msgs[0].Action != "Insert" || msgs[0].Type != "Tips" {
		t.Fatalf("tips feed: %d %s", rec.Code, rec.Body)
	}
	return msgs[0].Body
}

func TestTipsFeedHasTheRealFeedsShape(t *testing.T) {
	_, _, h := testSim(t)
	rows := feedRows(t, h)
	if len(rows) == 0 {
		t.Fatal("no rows")
	}
	for _, r := range rows {
		if r.BravoCode != "RAN" || r.TrackName != "Royal Randwick" || r.RacingType != "R" || r.Date != "2026-10-24T00:00:00.000Z" || r.Late != 0 || r.Place < 1 || r.Place > 4 {
			t.Fatalf("a row is not like the real feed's: %+v", r)
		}
		if r.RaceNumber != 1 && r.RaceNumber != 2 {
			t.Fatalf("a race the card does not have: %+v", r)
		}
	}
	for _, r := range rows { // the overseas meeting has no tips
		if r.BravoCode == "AIN" {
			t.Fatal("tips for an overseas meeting")
		}
	}
	// the same answer every time
	again := feedRows(t, h)
	a, _ := json.Marshal(rows)
	b, _ := json.Marshal(again)
	if string(a) != string(b) {
		t.Error("the feed changed between two requests with nothing happening")
	}
}

func TestTipsFeedDropsAScratchedPickAndLeavesTheGap(t *testing.T) {
	_, _, h := testSim(t)
	byTip := func(rows []tipRow) map[string][]int { // tipster|race -> places
		m := map[string][]int{}
		for _, r := range rows {
			if r.Special == 0 {
				k := r.Tipster + "|" + string(rune('0'+r.RaceNumber))
				m[k] = append(m[k], r.Place)
			}
		}
		return m
	}
	before := feedRows(t, h)
	for _, r := range before { // the recording already had #6 scratched in race 1
		if r.RaceNumber == 1 && r.RunnerNumber == 6 {
			t.Fatalf("a pick that is scratched in race 1: %+v", r)
		}
	}
	// scratch the runner some tipster has at place 1 in race 2
	var victim tipRow
	for _, r := range before {
		if r.RaceNumber == 2 && r.Place == 1 {
			victim = r
			break
		}
	}
	ev := `{"api":"tab","kind":"scratch","params":{"meeting":"R/RAN","race":"2","runner":"` + string(rune('0'+victim.RunnerNumber)) + `"}}`
	if rec := do(h, "POST", "/__sim/event", ev); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	after := feedRows(t, h)
	for _, r := range after {
		if r.RaceNumber == 2 && r.RunnerNumber == victim.RunnerNumber {
			t.Fatalf("the scratched runner is still tipped: %+v", r)
		}
	}
	was, now := byTip(before)[victim.Tipster+"|2"], byTip(after)[victim.Tipster+"|2"]
	if len(now) != len(was)-1 {
		t.Fatalf("places before %v, after %v: one should have gone", was, now)
	}
	for _, p := range now {
		if p == 1 {
			t.Fatalf("place 1 is still there after its runner was scratched: %v", now)
		}
	}
	// TAB shows it too, in the meetings list and in the race detail
	if rec := do(h, "GET", meetingsURL, ""); !strings.Contains(rec.Body.String(), `"runnerName":"RUNNER `+string(rune('0'+victim.RunnerNumber))+`","runnerNumber"`) && !strings.Contains(rec.Body.String(), `"runnerName":"RUNNER `+string(rune('0'+victim.RunnerNumber))+`"`) {
		t.Errorf("the scratching should carry the runner's real name: %s", rec.Body)
	}
	if rec := do(h, "GET", meetingsURL, ""); !strings.Contains(rec.Body.String(), `"bettingStatus":"LateScratched"`) {
		t.Errorf("the meetings list does not show the scratching: %s", rec.Body)
	}
	detail := do(h, "GET", "/v1/tab-info-service/racing/dates/2026-10-24/meetings/R/RAN/races/2?jurisdiction=NSW", "").Body.String()
	if !strings.Contains(detail, `"bettingStatus":"LateScratched"`) {
		t.Errorf("the race detail does not show the scratching: %s", detail)
	}
	// reset undoes it
	do(h, "POST", "/__sim/reset", "")
	if len(feedRows(t, h)) != len(before) {
		t.Error("the feed did not go back after a reset")
	}
}

func TestSpecialPicksComeAsTwoRowsAndEmptyIsEmpty(t *testing.T) {
	_, _, h := testSim(t)
	rows := feedRows(t, h)
	seen := map[string][]int{}
	for _, r := range rows {
		k := r.Tipster + "|" + string(rune('0'+r.RaceNumber)) + "|" + string(rune('0'+r.Place))
		seen[k] = append(seen[k], r.Special)
	}
	specials := 0
	for k, v := range seen {
		if len(v) == 2 {
			specials++
			if !(v[0] == 0 && v[1] == 1) {
				t.Errorf("%s: a special pick should be Special 0 then Special 1, got %v", k, v)
			}
		} else if len(v) != 1 {
			t.Errorf("%s: %v", k, v)
		}
	}
	t.Logf("%d of %d tips places are specials", specials, len(seen))
	do(h, "POST", "/__sim/fail?api=tipsfeed&mode=empty", "")
	if rec := do(h, "GET", "/ott-tips", ""); !strings.Contains(rec.Body.String(), `"Body":[]`) {
		t.Errorf("empty: %s", rec.Body)
	}
}

func TestTipsFeedLimitsTheMeetings(t *testing.T) {
	_, tab, _ := testSim(t)
	f := newTipsFeed(tab, 1)
	if got := len(f.rows(tab.card())); got == 0 {
		t.Fatal("no tips with a limit of one meeting")
	}
	if f.Info()["day"] != "2026-10-24" {
		t.Errorf("info: %v", f.Info())
	}
}

func TestHarnessIsTInTheFeedAndMadeUpRacesHaveNoScratchings(t *testing.T) {
	w := NewWorld()
	tab := newTab(w.Now, "http://sim", t.TempDir(), t.TempDir(), true, false, false)
	tab.add("/v1/tab-info-service/racing/dates/2026-10-24/meetings", "jurisdiction=NSW",
		[]byte(`{"meetings":[{"meetingName":"MENANGLE","location":"NSW","raceType":"H","venueMnemonic":"MEN","races":[{"raceNumber":1}]}]}`))
	tab.add("/v1/tab-info-service/racing/dates/2026-10-24/meetings/R/RAN/races/1", "jurisdiction=NSW",
		[]byte(`{"raceNumber":1,"runners":[{"runnerNumber":1,"runnerName":"A","fixedOdds":{"bettingStatus":"LateScratched"}},{"runnerNumber":2,"runnerName":"B","fixedOdds":{"bettingStatus":"Open"}}]}`))
	tab.template = tab.byPath["/v1/tab-info-service/racing/dates/2026-10-24/meetings/R/RAN/races/1"]
	h := newRouter(w, tab, newTipsFeed(tab, 0))
	rows := feedRows(t, h)
	if len(rows) == 0 {
		t.Fatal("no rows for a made-up race")
	}
	for _, r := range rows {
		if r.RacingType != "T" || r.BravoCode != "MEN" {
			t.Fatalf("harness should be T: %+v", r)
		}
	}
	seen := map[int]bool{}
	for _, r := range rows {
		seen[r.RunnerNumber] = true
	}
	if !seen[1] { // the template had runner 1 scratched; a made-up race starts with nobody scratched
		t.Fatalf("the template's scratching leaked into a made-up race: runners tipped %v", seen)
	}
}

func TestTheRaceDetailFlagsAScratchingLateWhateverTheListSays(t *testing.T) {
	_, _, h := testSim(t)
	do(h, "POST", "/__sim/event", `{"api":"tab","kind":"scratch","params":{"meeting":"R/RAN","race":"2","runner":"3","status":"Scratched"}}`)
	list := do(h, "GET", meetingsURL, "").Body.String()
	if !strings.Contains(list, `"runnerNumber":3`) || !strings.Contains(list, `"bettingStatus":"Scratched"`) {
		t.Errorf("the meetings list should call it Scratched: %s", list)
	}
	detail := do(h, "GET", "/v1/tab-info-service/racing/dates/2026-10-24/meetings/R/RAN/races/2?jurisdiction=NSW", "").Body.String()
	if !strings.Contains(detail, `"bettingStatus":"LateScratched"`) {
		t.Errorf("the race detail's market status is LateScratched, as in the real API: %s", detail)
	}
}

// A scratching made with status auto follows the cutoff rule: Scratched before 08:00 Sydney time at a thoroughbred meeting in NSW, QLD or VIC and
// LateScratched from then on; where the cutoff is not known (another state, a greyhound meeting) it is LateScratched, as the default is.
func TestAutoScratchStatusFollowsTheCutoff(t *testing.T) {
	clock := time.Date(2026, 10, 25, 7, 59, 0, 0, sydney)
	tab := newTab(func() time.Time { return clock }, "http://sim:8095", t.TempDir(), t.TempDir(), false, false, false)
	tab.add("/v1/tab-info-service/racing/dates/2026-10-25/meetings", "jurisdiction=NSW",
		[]byte(`{"meetings":[{"meetingName":"A","location":"NSW","raceType":"R","venueMnemonic":"AAA","races":[]},{"meetingName":"B","location":"SA","raceType":"R","venueMnemonic":"BBB","races":[]},{"meetingName":"C","location":"QLD","raceType":"G","venueMnemonic":"CCC","races":[]},{"meetingName":"D","location":"VIC","raceType":"R","venueMnemonic":"DDD","races":[]},{"meetingName":"E","location":"WA","raceType":"R","venueMnemonic":"EEE","races":[]}]}`))
	for _, c := range []struct {
		at      time.Time
		meeting string
		want    string
	}{
		{clock, "R/AAA", "Scratched"},
		{clock, "R/DDD", "Scratched"},
		{clock.Add(time.Minute), "R/AAA", "LateScratched"},
		{clock.Add(time.Minute), "R/DDD", "LateScratched"},
		{clock.Add(time.Minute), "R/EEE", "Scratched"}, // WA: 08:00 AWST is 11:00 AEDT
		{time.Date(2026, 10, 25, 10, 59, 0, 0, sydney), "R/EEE", "Scratched"},
		{time.Date(2026, 10, 25, 11, 0, 0, 0, sydney), "R/EEE", "LateScratched"},
		{clock.Add(-time.Hour), "R/BBB", "LateScratched"},
		{clock.Add(-time.Hour), "G/CCC", "LateScratched"},
		{clock, "R/NOPE", "LateScratched"},
	} {
		clock = c.at
		if got := tab.scratchStatusNow(c.meeting); got != c.want {
			t.Errorf("%s at %s: %s, want %s", c.meeting, c.at.Format("15:04"), got, c.want)
		}
	}
}

// A race's whole-field form is built from its runners when the recording has none, and the graphics server's own reader (parseForm in
// server/form.go) takes this shape: every runner once, the same answer every time.
func TestTheRaceFormIsBuiltFromTheRunners(t *testing.T) {
	_, tab, h := testSim(t)
	path := "/v1/tab-info-service/racing/dates/2026-10-24/meetings/R/RAN/races/1/form?jurisdiction=NSW"
	if rec := do(h, "GET", path, ""); rec.Code != 404 {
		t.Fatalf("with SIM_GENERATE=false nothing is made up: %d", rec.Code)
	}
	tab.generate = true
	rec := do(h, "GET", path, "")
	var got struct {
		Form []struct {
			Number int     `json:"runnerNumber"`
			Weight float64 `json:"handicapWeight"`
			Last   string  `json:"last20Starts"`
			Starts struct {
				Summaries map[string]struct {
					Starts   int `json:"numberOfStarts"`
					Wins     int `json:"numberOfWins"`
					Placings int `json:"numberOfPlacings"`
				} `json:"startSummaries"`
			} `json:"runnerStarts"`
		} `json:"form"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Form) != 8 {
		t.Fatalf("form: %d %s", rec.Code, rec.Body)
	}
	for i, f := range got.Form {
		o := f.Starts.Summaries["overall"]
		if f.Number != i+1 || f.Weight < 50 || f.Weight >= 60 || o.Starts < 1 || o.Wins > o.Starts || o.Placings > o.Starts {
			t.Errorf("a runner's form is odd: %+v", f)
		}
	}
	if again := do(h, "GET", path, ""); again.Body.String() != rec.Body.String() {
		t.Error("the form changed between two asks")
	}
	if rec := do(h, "GET", "/v1/tab-info-service/racing/dates/2026-10-24/meetings/R/NOPE/races/1/form?jurisdiction=NSW", ""); rec.Code != 404 {
		t.Errorf("a race with no detail has no form: %d", rec.Code)
	}
}

// The real feed pages its answer (2026-10-26): with no limit it sends one row and says how many there are; limit=5000 sends them all.
func TestTipsFeedPagesLikeTheRealOne(t *testing.T) {
	_, _, h := testSim(t)
	type msg struct {
		TotalAvailable int
		Returned       int
		Body           []map[string]any
	}
	read := func(q string) msg {
		rec := do(h, "GET", "/ott-tips"+q, "")
		var list []msg
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 1 {
			t.Fatalf("%q: %v %s", q, err, rec.Body.String())
		}
		return list[0]
	}
	one, all := read("?server=a&legacy=0&asjson=true"), read("?server=a&legacy=0&asjson=true&limit=5000")
	if len(one.Body) != 1 || one.Returned != 1 || one.TotalAvailable != len(all.Body) || len(all.Body) < 10 {
		t.Errorf("no limit: %d rows, returned %d of %d; limit 5000: %d rows", len(one.Body), one.Returned, one.TotalAvailable, len(all.Body))
	}
	if all.Returned != all.TotalAvailable || len(read("?limit=3").Body) != 3 {
		t.Errorf("limit: returned %d of %d", all.Returned, all.TotalAvailable)
	}
}
