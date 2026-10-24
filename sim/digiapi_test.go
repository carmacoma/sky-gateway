package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

// A small day: Kembla Grange (TAB code KGR, Sky code KEG) with two races of eight runners, #6 scratched in race 1.
func digiSim(t *testing.T) (*World, *tabAPI, http.Handler) {
	t.Helper()
	w := NewWorld()
	tab := newTab(w.Now, "http://sim:8095", t.TempDir(), t.TempDir(), false, false, false)
	tab.add("/v1/tab-info-service/racing/dates/2026-10-24/meetings", "jurisdiction=NSW", []byte(`{"meetings":[
		{"meetingName":"KEMBLA GRANGE","location":"NSW","raceType":"R","venueMnemonic":"KGR","meetingDate":"2026-10-24","weatherCondition":"FINE","trackCondition":"GOOD4","races":[
			{"raceNumber":1,"raceName":"OPENING PLATE","raceStartTime":"2026-10-24T03:00:00.000Z","raceStatus":"Normal","raceDistance":1200,"raceClassConditions":"BM64","scratchings":[{"runnerNumber":6,"bettingStatus":"Scratched"}]},
			{"raceNumber":2,"raceName":"SECOND","raceStartTime":"2026-10-24T03:35:00.000Z","raceStatus":"Paying","raceDistance":1400,"results":[[2],[1],[3]]}]},
		{"meetingName":"NO CODE","location":"NSW","races":[{"raceNumber":1}]}]}`))
	for n := 1; n <= 2; n++ {
		var runners []string
		for i := 1; i <= 8; i++ {
			st := "Open"
			if n == 1 && i == 6 {
				st = "Scratched"
			}
			runners = append(runners, fmt.Sprintf(`{"runnerNumber":%d,"runnerName":"HORSE %d","barrierNumber":%d,"riderDriverName":"J Smith","trainerName":"T Jones","handicapWeight":57.5,"last5Starts":"1x2","earlySpeedRating":50,"fixedOdds":{"returnWin":%d.5,"returnPlace":%d.1,"bettingStatus":"%s"}}`, i, i, i, i+1, i, st))
		}
		results := `[]`
		status := "Normal"
		if n == 2 {
			results, status = `[[2],[1],[3]]`, "Paying"
		}
		tab.add(fmt.Sprintf("/v1/tab-info-service/racing/dates/2026-10-24/meetings/R/KGR/races/%d", n), "jurisdiction=NSW",
			[]byte(fmt.Sprintf(`{"raceNumber":%d,"raceStatus":"%s","results":%s,"runners":[%s]}`, n, status, results, strings.Join(runners, ","))))
	}
	return w, tab, newRouter(w, tab, newTipsFeed(tab, 0))
}

func digiGet(t *testing.T, h http.Handler, path string) (int, map[string][]map[string]any) {
	t.Helper()
	rec := do(h, "GET", path, "")
	var out map[string][]map[string]any
	if rec.Code == 200 && json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("%s: not JSON: %s", path, rec.Body)
	}
	return rec.Code, out
}

const digiQ = "?date=2026-10-24&tabState=NSW&server=c"

func TestDigiMeetingsAndRacesUseSkysCodes(t *testing.T) {
	_, _, h := digiSim(t)
	code, got := digiGet(t, h, "/meetings"+digiQ)
	m := got["Meetings"]
	if code != 200 || len(m) != 1 { // the meeting with no venue code is not listed
		t.Fatalf("%d %+v", code, got)
	}
	// Sky's code (what the API takes as locationCode) is KEG, TAB's is KGR, as in the tips feed
	if m[0]["LocationCode"] != "KEG" || m[0]["BravoCode"] != "KGR" || m[0]["VenueMnemonic"] != "KGR" || m[0]["SkyTrackCode"] != "KEG" || m[0]["RacingType"] != "R" || m[0]["TrackState"] != "NSW" {
		t.Errorf("codes: %+v", m[0])
	}
	_, races := digiGet(t, h, "/races"+digiQ+"&locationCode=KEG")
	r := races["Races"]
	if len(r) != 2 || r[0]["RaceNumber"] != float64(1) || r[0]["RaceStatus"] != "Open" || r[1]["RaceStatus"] != "Finished" || r[0]["Start"] != "2026-10-24T03:00:00Z" || r[0]["Distance"] != float64(1200) {
		t.Fatalf("races: %+v", r)
	}
	if r[0]["resultedTime"] != nil || r[1]["resultedTime"] != "2026-10-24T03:39:00Z" {
		t.Errorf("resulted times: %v %v", r[0]["resultedTime"], r[1]["resultedTime"])
	}
	// the TAB code works as the location code too? no: only Sky's, as in the real API, and the lookup is not case sensitive
	if _, none := digiGet(t, h, "/races"+digiQ+"&locationCode=KGR"); len(none["Races"]) != 0 {
		t.Errorf("TAB's code should not find the meeting: %+v", none)
	}
	if _, lower := digiGet(t, h, "/races"+digiQ+"&locationCode=keg"); len(lower["Races"]) != 2 {
		t.Errorf("lower case: %+v", lower)
	}
}

func TestDigiRunnersTipsAndResultsFollowTab(t *testing.T) {
	_, _, h := digiSim(t)
	q := digiQ + "&locationCode=KEG"
	_, runners := digiGet(t, h, "/racerunners"+q+"&raceNumber=1&racingType=R")
	ru := runners["Runners"]
	if len(ru) != 8 || ru[0]["HorseNumber"] != float64(1) || ru[0]["TabName"] != "HORSE 1" || ru[0]["Rider"] != "J SMITH" || ru[0]["FOWin"] != 2.5 || ru[0]["Barrier"] != float64(1) {
		t.Fatalf("runners: %+v", ru[:1])
	}
	if ru[5]["SRCStatus"] != "S" || ru[0]["SRCStatus"] != "R" {
		t.Errorf("the scratched runner: %v, a running one: %v", ru[5]["SRCStatus"], ru[0]["SRCStatus"])
	}

	// the tips: the same picks as the tips feed, with names and prices, and nothing on the scratched runner
	_, tips := digiGet(t, h, "/racetips"+q+"&raceNumber=1")
	var fromDigi []string
	for _, row := range tips["Tips"] {
		if row["RunnerNumber"] == float64(6) {
			t.Fatalf("a scratched runner is tipped: %+v", row)
		}
		if row["TabName"] != fmt.Sprintf("HORSE %v", row["RunnerNumber"]) || row["BravoCode"] != "KGR" || row["LocationCode"] != "KEG" || row["FOWin"] == nil {
			t.Fatalf("a tip row: %+v", row)
		}
		fromDigi = append(fromDigi, fmt.Sprintf("%v|%v|%v", row["Tipster"], row["Place"], row["RunnerNumber"]))
	}
	var fromFeed []string
	for _, r := range feedRows(t, h) {
		if r.RaceNumber == 1 && r.Special == 0 {
			fromFeed = append(fromFeed, fmt.Sprintf("%v|%v|%v", r.Tipster, r.Place, r.RunnerNumber))
		}
	}
	sort.Strings(fromDigi)
	sort.Strings(fromFeed)
	if len(fromDigi) == 0 || strings.Join(fromDigi, ",") != strings.Join(fromFeed, ",") {
		t.Errorf("the two tips sources disagree:\n digiapi %v\n feed    %v", fromDigi, fromFeed)
	}

	// results only once the race is finished
	if _, res := digiGet(t, h, "/raceresults"+q+"&raceNumber=1"); len(res["Resultdivs"]) != 0 {
		t.Errorf("an open race has results: %+v", res)
	}
	_, res := digiGet(t, h, "/raceresults"+q+"&raceNumber=2")
	rd := res["Resultdivs"]
	if len(rd) != 3 || rd[0]["pos"] != float64(1) || rd[0]["Runner"] != float64(2) || rd[0]["Win"] != 3.5 || rd[1]["Runner"] != float64(1) {
		t.Errorf("results: %+v", rd)
	}
	_, ex := digiGet(t, h, "/exoticresults"+q+"&raceNumber=2")
	if len(ex["Exoticdivs"]) < 2 || ex["Exoticdivs"][0]["WageringProduct"] != "Win" || ex["Exoticdivs"][0]["SelectionsString"] != "2" || ex["Exoticdivs"][0]["Amount"] != 3.5 {
		t.Errorf("exotic: %+v", ex)
	}
	_, det := digiGet(t, h, "/racedetails"+q+"&raceNumber=2&racingType=R&trackState=NSW")
	if len(det["Racedetails"]) != 1 || det["Racedetails"][0]["EventStatus"] != "Finished" || det["Racedetails"][0]["IsDivsOfficial"] != float64(1) {
		t.Errorf("race details: %+v", det)
	}
	_, pools := digiGet(t, h, "/racepools"+q+"&raceNumber=1&racingType=R&trackState=NSW")
	if len(pools["Racepools"]) != 1 || pools["Racepools"][0]["WinPoolNsw"] == nil {
		t.Errorf("pools: %+v", pools)
	}
}

func TestDigiSeesWhatHappensInTab(t *testing.T) {
	w, _, h := digiSim(t)
	q := digiQ + "&locationCode=KEG&raceNumber=1"
	_, before := digiGet(t, h, "/racetips"+q)
	var victim float64
	for _, row := range before["Tips"] {
		if row["Place"] == float64(1) {
			victim = row["RunnerNumber"].(float64)
			break
		}
	}
	if victim == 0 {
		t.Fatal("no place-1 pick to scratch")
	}
	ev := fmt.Sprintf(`{"api":"tab","kind":"scratch","params":{"meeting":"R/KGR","race":"1","runner":"%d"}}`, int(victim))
	do(h, "POST", "/__sim/event", ev)
	_, after := digiGet(t, h, "/racetips"+q)
	for _, row := range after["Tips"] {
		if row["RunnerNumber"] == victim {
			t.Fatalf("still tipped after the scratching: %+v", row)
		}
	}
	if len(after["Tips"]) >= len(before["Tips"]) {
		t.Errorf("tips %d before, %d after", len(before["Tips"]), len(after["Tips"]))
	}
	_, ru := digiGet(t, h, "/racerunners"+q+"&racingType=R")
	for _, r := range ru["Runners"] {
		if r["HorseNumber"] == victim && r["SRCStatus"] != "S" {
			t.Errorf("the runner is not scratched in the DigiAPI: %+v", r)
		}
	}
	do(h, "POST", "/__sim/event", `{"api":"tab","kind":"race-status","params":{"meeting":"R/KGR","race":"1","status":"Closed"}}`)
	if _, rc := digiGet(t, h, "/races"+digiQ+"&locationCode=KEG"); rc["Races"][0]["RaceStatus"] != "Closed" {
		t.Errorf("a race closed in TAB: %v", rc["Races"][0]["RaceStatus"])
	}
	_ = w
}

func TestDigiEdges(t *testing.T) {
	w, _, h := digiSim(t)
	for _, p := range []string{"/races" + digiQ, "/racetips" + digiQ + "&locationCode=KEG", "/meetings?tabState=NSW", "/racerunners?date=2026-10-24&locationCode=KEG"} {
		if rec := do(h, "GET", p, ""); rec.Code != 400 {
			t.Errorf("%s without its parameters: %d", p, rec.Code)
		}
	}
	if _, other := digiGet(t, h, "/meetings?date=2026-10-20&tabState=NSW&server=c"); len(other["Meetings"]) != 0 {
		t.Errorf("another day: %+v", other)
	}
	if _, nope := digiGet(t, h, "/races"+digiQ+"&locationCode=ZZZ"); len(nope["Races"]) != 0 {
		t.Errorf("unknown meeting: %+v", nope)
	}
	if _, nope := digiGet(t, h, "/racetips"+digiQ+"&locationCode=KEG&raceNumber=9"); len(nope["Tips"]) != 0 {
		t.Errorf("unknown race: %+v", nope)
	}
	for p, key := range map[string]string{"/rundown": "Rundown", "/races-schedule-by-channel": "RaceSchedule", "/tab-odd-runners-market-order": "TABOddRunnersMarketOrder"} {
		code, got := digiGet(t, h, p+digiQ)
		if code != 200 || got[key] == nil || len(got[key]) != 0 {
			t.Errorf("%s should answer an empty list under %s: %d %+v", p, key, code, got)
		}
	}
	// a switch works on it like on the others
	do(h, "POST", "/__sim/fail?api=digiapi&mode=down&seconds=30", "")
	if rec := do(h, "GET", "/meetings"+digiQ, ""); rec.Code != 503 {
		t.Errorf("down: %d", rec.Code)
	}
	w.SetClock(time.Minute, time.Time{})
	if rec := do(h, "GET", "/meetings"+digiQ, ""); rec.Code != 200 {
		t.Errorf("after: %d", rec.Code)
	}
}

// testdata/digiapi-fields.json holds the wrapper key and the field names of one row of each endpoint, as the real Data-DigiAPI answered on
// 2026-10-24 (names only). The fake must give the same set, so a caller written against it works against the real thing.
func TestDigiFieldsAreTheRealAPIsFields(t *testing.T) {
	raw, err := os.ReadFile("testdata/digiapi-fields.json")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]struct {
		Wrapper string   `json:"wrapper"`
		Fields  []string `json:"fields"`
	}
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	_, _, h := digiSim(t)
	q := digiQ + "&locationCode=KEG&raceNumber=2&racingType=R&trackState=NSW" // race 2 is finished: it has results
	for path, w := range want {
		rec := do(h, "GET", path+q, "")
		var got map[string][]map[string]any
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
			continue
		}
		rows := got[w.Wrapper]
		if len(rows) == 0 {
			t.Errorf("%s: no rows under %s (%v)", path, w.Wrapper, rec.Body)
			continue
		}
		var have []string
		for k := range rows[0] {
			have = append(have, k)
		}
		sort.Strings(have)
		if strings.Join(have, ",") != strings.Join(w.Fields, ",") {
			t.Errorf("%s: fields differ from the real API's\n real only: %v\n fake only: %v", path, minus(w.Fields, have), minus(have, w.Fields))
		}
	}
}

func minus(a, b []string) []string {
	in := map[string]bool{}
	for _, x := range b {
		in[x] = true
	}
	var out []string
	for _, x := range a {
		if !in[x] {
			out = append(out, x)
		}
	}
	return out
}
