package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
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

const digiQ = "?date=2026-10-24&tabState=NSW&server=a"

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
	if len(r) != 2 || r[0]["RaceNumber"] != float64(1) || r[0]["RaceStatus"] != "NotRun" || r[1]["RaceStatus"] != "Finished" || r[0]["Start"] != "2026-10-24T03:00:00Z" || r[0]["Distance"] != float64(1200) {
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
		if r.RaceNumber == 1 && r.Special == 0 && r.TipsType == "Form Expert" { // /racetips holds the form experts only
			fromFeed = append(fromFeed, fmt.Sprintf("%v|%v|%v", r.Tipster, r.Place, r.RunnerNumber))
		}
	}
	sort.Strings(fromDigi)
	sort.Strings(fromFeed)
	if len(fromDigi) == 0 || strings.Join(fromDigi, ",") != strings.Join(fromFeed, ",") {
		t.Errorf("the two tips sources disagree:\n digiapi %v\n feed    %v", fromDigi, fromFeed)
	}

	// results only once the race is finished
	if _, res := digiGet(t, h, "/raceresults"+q+"&raceNumber=1"); len(res["Resultdivs"]) != 1 || res["Resultdivs"][0]["Runner"] != nil || res["Resultdivs"][0]["divline"] != nil {
		t.Errorf("a race not run answers one row of nulls: %+v", res)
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
		if r["HorseNumber"] == victim && r["SRCStatus"] != "L" { // a scratching that came after the recording is a late one
			t.Errorf("the runner is not scratched in the DigiAPI: %+v", r)
		}
	}
	do(h, "POST", "/__sim/event", `{"api":"tab","kind":"race-status","params":{"meeting":"R/KGR","race":"1","status":"Closed"}}`)
	if _, rc := digiGet(t, h, "/races"+digiQ+"&locationCode=KEG"); rc["Races"][0]["RaceStatus"] != "Running" {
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
	for p, key := range map[string]string{"/rundown" + digiQ + "&before=20&after=20": "Rundown", "/races-schedule-by-channel" + digiQ + "&channelName=sky&jupiterId=63": "RaceSchedule",
		"/tab-odd-runners-market-order?date=2026-10-24&tabState=NSW&locationCode=KEG&raceType=thoroughbred&raceNumber=1": "TABOddRunnersMarketOrder"} {
		code, got := digiGet(t, h, p)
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

// --- what the real Data-DigiAPI does (docs/DIGIAPI.md, from the crawls of 2026-10-26) ---

func TestDigiNeedsTheParametersTheRealOneNeeds(t *testing.T) {
	_, _, h := digiSim(t)
	q := digiQ + "&locationCode=KEG&raceNumber=1"
	for path, want := range map[string]string{
		"/racerunners" + q:                                                 "racingType", // the runners, details and pools also want the racing type
		"/racedetails" + q + "&racingType=R":                               "trackState", // and the details and pools the track's state
		"/racepools" + q + "&trackState=NSW":                               "racingType",
		"/racetips?date=2026-10-24&locationCode=KEG&raceNumber=1&server=a": "tabState",
		"/races?date=2026-10-24&tabState=NSW&locationCode=KEG":             "server",
	} {
		rec := do(h, "GET", path, "")
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), "Invalid "+want+".") {
			t.Errorf("%s: %d %s, want a 400 naming %s", path, rec.Code, rec.Body, want)
		}
	}
	if rec := do(h, "GET", "/meetings?date=2026-10-24&tabState=NSW&server=z", ""); rec.Code != 400 {
		t.Errorf("a server that does not exist: %d", rec.Code)
	}
	if rec := do(h, "GET", "/getliverundown?date=2026-10-24&jupiterId=63", ""); rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Errorf("the live rundown is a bare empty list: %d %s", rec.Code, rec.Body)
	}
}

// Server b: the same content as a, its own record numbers, tote id and pool DVT.
func TestDigiServerBMirrorsAWithItsOwnRecordNumbers(t *testing.T) {
	_, _, h := digiSim(t)
	q := "&locationCode=KEG&raceNumber=2&racingType=R&trackState=NSW"
	for _, ep := range []string{"/meetings", "/races", "/racerunners", "/racepools", "/racedetails", "/racetips", "/raceresults", "/exoticresults"} {
		path := ep + digiQ + q
		_, a := digiGet(t, h, path)
		_, b := digiGet(t, h, strings.Replace(path, "server=a", "server=b", 1))
		var key string
		for k := range a {
			key = k
		}
		if len(a[key]) == 0 || len(a[key]) != len(b[key]) {
			t.Fatalf("%s: %d rows on a, %d on b", ep, len(a[key]), len(b[key]))
		}
		for i := range a[key] {
			for k, va := range a[key][i] {
				vb := b[key][i][k]
				switch {
				case k == "MeetingID" || k == "RaceID" || k == "RaceTabID" || k == "Id" || k == "PoolId" || k == "divId":
					if va == vb {
						t.Errorf("%s %s is the same on both servers (%v): record numbers are each server's own", ep, k, va)
					}
				case strings.Contains(k, "ControllingToteId"):
					if va != "18" || vb != "16" {
						t.Errorf("%s %s: %v on a, %v on b", ep, k, va, vb)
					}
				case ep == "/racepools" && k == "DVT":
					if va != nil || vb != "1SR" {
						t.Errorf("pool DVT: %v on a, %v on b", va, vb)
					}
				case k == "updated":
				case fmt.Sprint(va) != fmt.Sprint(vb):
					t.Errorf("%s %s differs: %v against %v", ep, k, va, vb)
				}
			}
		}
	}
}

func TestDigiRunnersScratchingsFinishingAndTotePrices(t *testing.T) {
	_, _, h := digiSim(t)
	q := digiQ + "&locationCode=KEG&racingType=R"
	_, r1 := digiGet(t, h, "/racerunners"+q+"&raceNumber=1")
	for _, r := range r1["Runners"] {
		if r["FinishingPosition"] != nil {
			t.Errorf("a race not run has no finishing positions: %v", r["FinishingPosition"])
		}
		if r["HorseNumber"] == float64(6) {
			// scratched in the recording: S, a stale fixed price, no tote price
			if r["SRCStatus"] != "S" || r["FOWin"] == nil || r["FOWin"] == float64(0) || r["NSWWin"] != float64(0) || r["VICPlace"] != float64(0) {
				t.Errorf("a scratched runner: %+v", r)
			}
		} else if r["SRCStatus"] != "R" || r["NSWWin"] == float64(0) {
			t.Errorf("a running runner: %+v", r)
		}
	}
	_, r2 := digiGet(t, h, "/racerunners"+q+"&raceNumber=2")
	pos := map[float64]float64{}
	for _, r := range r2["Runners"] {
		pos[r["HorseNumber"].(float64)] = r["FinishingPosition"].(float64)
	}
	if pos[2] != 1 || pos[1] != 2 || pos[3] != 3 || pos[5] != 0 {
		t.Errorf("finishing positions after the race (0 for a runner that did not place): %v", pos)
	}
}

func TestDigiResultsAreDividendLinesAndExoticsAreInterimThenFinal(t *testing.T) {
	_, _, h := digiSim(t)
	q := digiQ + "&locationCode=KEG&raceNumber=2&racingType=R&trackState=NSW"
	_, res := digiGet(t, h, "/raceresults"+q)
	rd := res["Resultdivs"]
	if len(rd) != 3 || rd[0]["Win"] != 3.5 || rd[1]["Win"] != nil || rd[2]["Win"] != nil || rd[0]["Place"] == nil || rd[2]["divline"] != float64(3) {
		t.Errorf("place dividend lines, the win dividend on the first only: %+v", rd)
	}
	_, ex := digiGet(t, h, "/exoticresults"+q)
	var products []string
	for _, row := range ex["Exoticdivs"] {
		products = append(products, fmt.Sprint(row["WageringProduct"]))
		if row["DividendStatus"] != "Final" {
			t.Errorf("a paying race has final dividends: %v", row["DividendStatus"])
		}
	}
	if strings.Join(products, ",") != "Win,Place,Place,Place,Quinella,Exacta,Trifecta" {
		t.Errorf("exotic products %v (three finishers: no first four)", products)
	}
	if _, d := digiGet(t, h, "/racedetails"+q); d["Racedetails"][0]["IsDivsOfficial"] != float64(1) || d["Racedetails"][0]["PTP"] != float64(1) || d["Racedetails"][0]["MarkedOfficial"] == nil {
		t.Errorf("a paying race is official: %+v", d["Racedetails"][0])
	}
	// the race is only Interim: the dividends say so and are not official yet
	do(h, "POST", "/__sim/event", `{"api":"tab","kind":"race-status","params":{"meeting":"R/KGR","race":"2","status":"Interim"}}`)
	_, ex = digiGet(t, h, "/exoticresults"+q)
	if len(ex["Exoticdivs"]) == 0 || ex["Exoticdivs"][0]["DividendStatus"] != "Interim" {
		t.Errorf("interim dividends: %+v", ex["Exoticdivs"])
	}
	if _, d := digiGet(t, h, "/racedetails"+q); d["Racedetails"][0]["IsDivsOfficial"] != float64(0) || d["Racedetails"][0]["PTP"] != float64(1) {
		t.Errorf("interim dividends are not official: %+v", d["Racedetails"][0])
	}
	// a race not run: no exotic dividends at all
	if _, ex := digiGet(t, h, "/exoticresults"+strings.Replace(q, "raceNumber=2", "raceNumber=1", 1)); len(ex["Exoticdivs"]) != 0 {
		t.Errorf("a race not run has no exotic dividends: %+v", ex)
	}
}

func TestDigiSchedulePerTrackWithTheTimeTrap(t *testing.T) {
	_, _, h := digiSim(t)
	base := "/races-schedule-by-channel" + digiQ + "&channelName=sky&jupiterId=63"
	if _, none := digiGet(t, h, base); len(none["RaceSchedule"]) != 0 {
		t.Errorf("without a trackcode it answers nothing: %+v", none)
	}
	_, got := digiGet(t, h, base+"&trackcode=KEG")
	rows := got["RaceSchedule"]
	if len(rows) != 2 || rows[0]["ChannelName"] != "SKY" || rows[0]["TrackCode"] != "KEG" || rows[0]["BravoCode"] != "KGR" || rows[0]["JupiterID"] != float64(63) || rows[0]["NoChannel"] != float64(0) {
		t.Fatalf("schedule: %+v", rows)
	}
	// 03:00Z is 14:00 in Sydney in October: the schedule's own times are local time labelled Z, only TabRaceStartTime is UTC
	if rows[0]["TabRaceStartTime"] != "2026-10-24T03:00:00Z" || rows[0]["ScheduleRaceStart"] != "2026-10-24T14:00:00.000Z" || rows[0]["LocalRaceTabStart"] != "2026-10-24T14:00:00.000Z" {
		t.Errorf("times: %v %v %v", rows[0]["TabRaceStartTime"], rows[0]["ScheduleRaceStart"], rows[0]["LocalRaceTabStart"])
	}
	if rows[0]["RaceId"] != fmt.Sprintf("2026-10-24|NSW|KEG|R|1|%v|KGR", rows[0]["DeviceId"]) || rows[0]["HDDeviceId"].(float64) != rows[0]["DeviceId"].(float64)+100 {
		t.Errorf("ids: %v %v %v", rows[0]["RaceId"], rows[0]["DeviceId"], rows[0]["HDDeviceId"])
	}
}

// Both start formats occur in the real answers: UTC with a Z, and Sydney local time with its offset.
func TestDigiStartComesInBothFormats(t *testing.T) {
	r := tabRace{Start: "2026-10-24T03:00:00.000Z"}
	forms := map[string]bool{}
	for _, v := range []string{"KGR", "RAN", "NEW", "WAT", "QEN", "BAL", "HSV", "DUB", "GAW", "TOW"} {
		s := startOf(&digiMeeting{tabMeeting: tabMeeting{Venue: v}}, r)
		switch {
		case s == "2026-10-24T03:00:00Z":
			forms["Z"] = true
		case s == "2026-10-24T14:00:00+11:00":
			forms["local"] = true
		default:
			t.Errorf("start %q for %s", s, v)
		}
	}
	if !forms["Z"] || !forms["local"] {
		t.Errorf("formats seen: %v", forms)
	}
}

// The real API has race details and pools only for the races TAB carries; a race the simulator made up gets runners but neither.
func TestDigiDetailsAndPoolsOnlyForRacesTabCarries(t *testing.T) {
	w, tab, _ := digiSim(t)
	tab.generate = true
	tab.template = tab.byPath["/v1/tab-info-service/racing/dates/2026-10-24/meetings/R/KGR/races/1"]
	tab.add("/v1/tab-info-service/racing/dates/2026-10-24/meetings", "jurisdiction=NSW", []byte(`{"meetings":[{"meetingName":"KEMBLA GRANGE","location":"NSW","raceType":"R","venueMnemonic":"KGR","meetingDate":"2026-10-24","races":[
		{"raceNumber":1,"raceName":"ONE","raceStartTime":"2026-10-24T03:00:00.000Z","raceStatus":"Normal"},{"raceNumber":3,"raceName":"THIRD","raceStartTime":"2026-10-24T04:10:00.000Z","raceStatus":"Normal"}]}]}`))
	h := newRouter(w, tab, newTipsFeed(tab, 0))
	q := digiQ + "&locationCode=KEG&racingType=R&trackState=NSW"
	for _, c := range []struct {
		race    string
		details int
		runners bool
	}{{"1", 1, true}, {"3", 0, true}} {
		_, d := digiGet(t, h, "/racedetails"+q+"&raceNumber="+c.race)
		_, p := digiGet(t, h, "/racepools"+q+"&raceNumber="+c.race)
		_, r := digiGet(t, h, "/racerunners"+q+"&raceNumber="+c.race)
		if len(d["Racedetails"]) != c.details || len(p["Racepools"]) != c.details || (len(r["Runners"]) > 0) != c.runners {
			t.Errorf("race %s: %d details, %d pools, %d runners", c.race, len(d["Racedetails"]), len(p["Racepools"]), len(r["Runners"]))
		}
	}
}

// /racetips holds the form experts only (the race callers are in the feed alone), and nothing for harness or for a meeting outside Australia.
func TestDigiTipsAreFormExpertsOnly(t *testing.T) {
	_, _, h := digiSim(t)
	_, tips := digiGet(t, h, "/racetips"+digiQ+"&locationCode=KEG&raceNumber=1")
	if len(tips["Tips"]) == 0 {
		t.Fatal("no tips")
	}
	for _, row := range tips["Tips"] {
		if row["TipsterType"] != "Form Expert" {
			t.Errorf("a race caller in /racetips: %v", row["Tipster"])
		}
	}
	var callers int
	for _, r := range feedRows(t, h) {
		if r.TipsType != "Form Expert" {
			callers++
		}
	}
	if callers == 0 {
		t.Error("the feed has no race callers: it has them all, /racetips the form experts")
	}
}

// Servers c and d, the other site's pair: VenueName filled in and two-letter countries; c's channel schedule is a race out.
func TestDigiServersCAndDHaveTheOtherSitesSpellings(t *testing.T) {
	w, tab, _ := digiSim(t)
	tab.add("/v1/tab-info-service/racing/dates/2026-10-24/meetings", "jurisdiction=NSW", []byte(`{"meetings":[
		{"meetingName":"KEMBLA GRANGE","location":"NSW","raceType":"R","venueMnemonic":"KGR","meetingDate":"2026-10-24","races":[
			{"raceNumber":1,"raceName":"ONE","raceStartTime":"2026-10-24T03:00:00.000Z","raceStatus":"Normal"},{"raceNumber":2,"raceName":"TWO","raceStartTime":"2026-10-24T03:35:00.000Z","raceStatus":"Normal"},
			{"raceNumber":3,"raceName":"THREE","raceStartTime":"2026-10-24T04:10:00.000Z","raceStatus":"Normal"}]},
		{"meetingName":"ASCOT","location":"GBR","raceType":"R","venueMnemonic":"ASC","meetingDate":"2026-10-24","races":[{"raceNumber":1}]},
		{"meetingName":"SANTA ANITA PARK","location":"USA","raceType":"R","venueMnemonic":"SNA","meetingDate":"2026-10-24","races":[{"raceNumber":1}]}]}`))
	h := newRouter(w, tab, newTipsFeed(tab, 0))
	state := map[string]map[string]string{}
	venue := map[string]map[string]any{}
	for _, srv := range []string{"a", "b", "c", "d"} {
		_, got := digiGet(t, h, "/meetings?date=2026-10-24&tabState=NSW&server="+srv)
		state[srv], venue[srv] = map[string]string{}, map[string]any{}
		for _, m := range got["Meetings"] {
			state[srv][fmt.Sprint(m["VenueMnemonic"])] = fmt.Sprint(m["TrackState"])
			venue[srv][fmt.Sprint(m["VenueMnemonic"])] = m["VenueName"]
		}
	}
	for _, srv := range []string{"a", "b"} {
		if state[srv]["ASC"] != "GBR" || state[srv]["SNA"] != "USA" || state[srv]["KGR"] != "NSW" || venue[srv]["ASC"] != nil {
			t.Errorf("server %s: %v %v", srv, state[srv], venue[srv])
		}
	}
	for _, srv := range []string{"c", "d"} {
		if state[srv]["ASC"] != "UK" || state[srv]["SNA"] != "USA" || state[srv]["KGR"] != "NSW" || venue[srv]["ASC"] != "ASCOT" || venue[srv]["KGR"] != "KEMBLA GRANGE" {
			t.Errorf("server %s: %v %v", srv, state[srv], venue[srv])
		}
	}

	// the channel schedule: a, b and d agree; c has a neighbour's local time on every race (and one race missing or invented), the UTC time right
	sched := map[string][]map[string]any{}
	for _, srv := range []string{"a", "b", "c", "d"} {
		_, got := digiGet(t, h, "/races-schedule-by-channel?date=2026-10-24&tabState=NSW&channelName=sky&jupiterId=63&trackcode=KEG&server="+srv)
		sched[srv] = got["RaceSchedule"]
	}
	if len(sched["a"]) != 3 {
		t.Fatalf("schedule on a: %+v", sched["a"])
	}
	for _, srv := range []string{"b", "d"} {
		for i, row := range sched[srv] {
			if row["ScheduleRaceStart"] != sched["a"][i]["ScheduleRaceStart"] || row["TabRaceStartTime"] != sched["a"][i]["TabRaceStartTime"] {
				t.Errorf("server %s row %d differs from a: %v", srv, i, row)
			}
		}
	}
	c := sched["c"]
	if len(c) == 0 {
		t.Fatal("no schedule on c")
	}
	wrong := 0
	for _, row := range c {
		n := int(row["RaceNumber"].(float64))
		if row["TabRaceStartTime"] != sched["a"][n-1]["TabRaceStartTime"] {
			t.Errorf("the UTC time on c should be right: %v", row)
		}
		if row["ScheduleRaceStart"] != sched["a"][n-1]["ScheduleRaceStart"] {
			wrong++
		}
	}
	if wrong != len(c) || (len(c) != 2 && len(c) != 3) {
		t.Errorf("c: %d rows, %d with a wrong local time: %+v", len(c), wrong, c)
	}
	if len(c) == 3 { // the other way: the first race has an invented time 40 minutes before its own
		if c[1]["ScheduleRaceStart"] != sched["a"][0]["ScheduleRaceStart"] {
			t.Errorf("shifted earlier: %v", c)
		}
	} else if c[0]["ScheduleRaceStart"] != sched["a"][1]["ScheduleRaceStart"] { // shifted later: the last race is missing
		t.Errorf("shifted later: %v", c)
	}
}

func TestDigiScheduleShiftGoesBothWays(t *testing.T) {
	rows := func(code string) []map[string]any {
		var out []map[string]any
		for i, hhmm := range []string{"13:00", "13:30", "14:00"} {
			out = append(out, map[string]any{"TrackCode": code, "RaceNumber": i + 1, "ScheduleRaceStart": "2026-10-26T" + hhmm + ":00.000Z", "LocalRaceTabStart": "2026-10-26T" + hhmm + ":00.000Z"})
		}
		return out
	}
	var later, earlier bool
	for _, code := range []string{"NEW", "WAT", "QEN", "BAL", "HSV", "DUB", "GAW", "TOW", "SHE", "HAM"} {
		r := rows(code)
		shiftSchedule(r)
		if r[2] == nil { // later: each takes the next race's time, the last race is missing
			later = true
			if r[0]["ScheduleRaceStart"] != "2026-10-26T13:30:00.000Z" || r[1]["LocalRaceTabStart"] != "2026-10-26T14:00:00.000Z" {
				t.Errorf("%s shifted later: %v %v", code, r[0], r[1])
			}
		} else { // earlier: each takes the previous race's time, the first an invented time 40 minutes before its own
			earlier = true
			if r[0]["ScheduleRaceStart"] != "2026-10-26T12:20:00.000Z" || r[1]["ScheduleRaceStart"] != "2026-10-26T13:00:00.000Z" || r[2]["LocalRaceTabStart"] != "2026-10-26T13:30:00.000Z" {
				t.Errorf("%s shifted earlier: %v %v %v", code, r[0], r[1], r[2])
			}
		}
	}
	if !later || !earlier {
		t.Errorf("both directions should occur across meetings: later %v, earlier %v", later, earlier)
	}
}

// Server c's channel schedule is empty for an overseas meeting; the others list its races.
func TestDigiServerCOverseasScheduleEmpty(t *testing.T) {
	w, tab, _ := digiSim(t)
	tab.add("/v1/tab-info-service/racing/dates/2026-10-24/meetings", "jurisdiction=NSW", []byte(`{"meetings":[
		{"meetingName":"ASCOT","location":"GBR","raceType":"R","venueMnemonic":"ASC","meetingDate":"2026-10-24","races":[
			{"raceNumber":1,"raceName":"ONE","raceStartTime":"2026-10-24T03:00:00.000Z","raceStatus":"Normal"},{"raceNumber":2,"raceName":"TWO","raceStartTime":"2026-10-24T03:35:00.000Z","raceStatus":"Normal"}]}]}`))
	h := newRouter(w, tab, newTipsFeed(tab, 0))
	for srv, want := range map[string]int{"a": 2, "b": 2, "c": 0, "d": 2} {
		_, got := digiGet(t, h, "/races-schedule-by-channel?date=2026-10-24&tabState=NSW&channelName=sky&jupiterId=63&trackcode=ASC&server="+srv)
		if n := len(got["RaceSchedule"]); n > want || (want > 0 && n == 0) {
			t.Errorf("server %s: %d schedule rows, want %d", srv, n, want)
		}
	}
}

// Codes as the real API writes them (2026-10-26): SportCodeId 10, 21, 20; DVT is "1" and the betting code, the same all down a meeting; null for an overseas
// greyhound meeting, which also has no MeetingStatus.
func TestDigiMeetingCodes(t *testing.T) {
	w, tab, _ := digiSim(t)
	tab.add("/v1/tab-info-service/racing/dates/2026-10-24/meetings", "jurisdiction=NSW", []byte(`{"meetings":[
		{"meetingName":"KEMBLA GRANGE","location":"NSW","raceType":"R","venueMnemonic":"KGR","meetingDate":"2026-10-24","races":[{"raceNumber":1,"raceStartTime":"2026-10-24T03:00:00.000Z","raceStatus":"Normal"}]},
		{"meetingName":"HARLOW","location":"GBR","raceType":"G","venueMnemonic":"HLW","meetingDate":"2026-10-24","races":[{"raceNumber":1,"raceStartTime":"2026-10-24T03:00:00.000Z","raceStatus":"Normal"}]}]}`))
	h := newRouter(w, tab, newTipsFeed(tab, 0))
	_, got := digiGet(t, h, "/meetings?date=2026-10-24&tabState=NSW&server=a")
	for _, m := range got["Meetings"] {
		switch m["VenueMnemonic"] {
		case "KGR":
			if m["SportCodeId"] != "10" || fmt.Sprint(m["DVT"]) != "1"+fmt.Sprint(m["DisplayBettingCode"]) || !strings.HasSuffix(fmt.Sprint(m["DVT"]), "R") || m["MeetingStatus"] != "Open" {
				t.Errorf("thoroughbred meeting: %v", m)
			}
		case "HLW":
			if m["SportCodeId"] != "21" || m["DVT"] != nil || m["MeetingStatus"] != nil || !strings.HasSuffix(fmt.Sprint(m["DisplayBettingCode"]), "G") {
				t.Errorf("overseas greyhound meeting: %v", m)
			}
		}
	}
}

// The rundown lists the races within the window around now, on any card, with the real answer's clock quirks (2026-10-26).
func TestDigiRundownWindow(t *testing.T) {
	_, tab, h := digiSim(t)
	// the rundown: the races within the window around now, any card, with the real answer's clock quirks (2026-10-26)
	tab.now = func() time.Time { return time.Date(2026, 10, 24, 3, 10, 0, 0, time.UTC) }
	_, rd := digiGet(t, h, "/rundown?date=2026-10-24&tabState=VIC&server=a&before=20&after=20")
	if len(rd["Rundown"]) != 1 || rd["Rundown"][0]["RaceNumber"] != float64(1) || rd["Rundown"][0]["TabState"] != "VIC" || rd["Rundown"][0]["RaceTabStart"] != "2026-10-24T14:00:00.000Z" ||
		rd["Rundown"][0]["ReceivedStartTime"] != "2026-10-24T03:00:00Z" || rd["Rundown"][0]["updated"] != "2026-10-24T14:10:00.000Z" {
		t.Errorf("rundown: %+v", rd)
	}
	for _, state := range []string{"NSW", "QLD", "SA", "WA", "TAS"} {
		if _, none := digiGet(t, h, "/rundown?date=2026-10-24&tabState="+state+"&server=a&before=60&after=60"); len(none["Rundown"]) != 0 {
			t.Errorf("asked for %s the real rundown was empty: %+v", state, none)
		}
	}
	if _, wide := digiGet(t, h, "/rundown?date=2026-10-24&tabState=VIC&server=a&before=60&after=60"); len(wide["Rundown"]) != 2 {
		t.Errorf("a wider window has both races: %+v", wide)
	}
}

// Sky's silks host: a runner's SilkColor is 8 digits for a thoroughbred, the same every time, and /silks/JC<SilkColor>.png is a 77 x 50 PNG that is the same for the
// same number.
func TestSilksHost(t *testing.T) {
	_, _, h := digiSim(t)
	_, runners := digiGet(t, h, "/racerunners"+digiQ+"&locationCode=KEG&raceNumber=1&racingType=R")
	code, _ := runners["Runners"][0]["SilkColor"].(string)
	if len(code) != 8 {
		t.Fatalf("SilkColor %q", code)
	}
	_, again := digiGet(t, h, "/racerunners"+digiQ+"&locationCode=KEG&raceNumber=1&racingType=R")
	if again["Runners"][0]["SilkColor"] != code || runners["Runners"][1]["SilkColor"] == code {
		t.Errorf("the code should be the runner's own and steady: %v %v", again["Runners"][0]["SilkColor"], runners["Runners"][1]["SilkColor"])
	}
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		return rec
	}
	a, b := get("/silks/JC"+code+".png"), get("/silks/JC"+code+".png")
	img, err := png.Decode(bytes.NewReader(a.Body.Bytes()))
	if a.Code != 200 || a.Header().Get("Content-Type") != "image/png" || err != nil || img.Bounds().Dx() != 77 || img.Bounds().Dy() != 50 || !bytes.Equal(a.Body.Bytes(), b.Body.Bytes()) {
		t.Errorf("the picture: %d %q %v %v", a.Code, a.Header().Get("Content-Type"), err, img.Bounds())
	}
	if get("/silks/JC0.png").Code != 404 || get("/silks/JCabc.png").Code == 200 {
		t.Error("only a number is a picture")
	}
}
