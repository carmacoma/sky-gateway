package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// bmAsk asks the fake the way the gateway does, with the world's clock set to at.
func bmAsk(t *testing.T, w *World, h http.Handler, at string, op string, vars map[string]any) map[string]any {
	t.Helper()
	if at != "" {
		ts, err := time.Parse(time.RFC3339, at)
		if err != nil {
			t.Fatal(err)
		}
		w.SetClock(0, ts)
	}
	vj, _ := json.Marshal(vars)
	req := httptest.NewRequest("GET", "/betmakers/query?"+url.Values{"operationName": {op}, "variables": {string(vj)}}.Encode(), nil)
	req.Header.Set("Authorization", "Bearer DEMO-ALL")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("%s: %d %s", op, rec.Code, rec.Body)
	}
	var out struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s: not JSON: %s", op, rec.Body)
	}
	return out.Data
}

func list(t *testing.T, v any) []any {
	t.Helper()
	l, ok := v.([]any)
	if !ok {
		t.Fatalf("not a list: %v", v)
	}
	return l
}

func mp(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("not an object: %v", v)
	}
	return m
}

const (
	bmBefore = "2026-10-24T02:55:00Z" // race 1 starts at 03:00
	bmAfter  = "2026-10-24T03:30:00Z"
)

func bmDay(t *testing.T) (*World, http.Handler, string, []any) {
	t.Helper()
	w, _, h := digiSim(t)
	ms := list(t, bmAsk(t, w, h, bmBefore, "BmMeetings", map[string]any{"date": "2026-10-24T00:00:00Z"})["meetingsDated"])
	if len(ms) != 1 {
		t.Fatalf("meetings: %d, want 1 (the meeting with no venue code is not in it)", len(ms))
	}
	m := mp(t, ms[0])
	return w, h, m["id"].(string), list(t, m["races"])
}

func TestBmNeedsABearerTokenAndKnowsItsOperations(t *testing.T) {
	_, _, h := digiSim(t)
	rec := do(h, "GET", "/betmakers/query?operationName=BmSources", "")
	if rec.Code != 401 {
		t.Errorf("no token: %d, want 401", rec.Code)
	}
	req := httptest.NewRequest("GET", "/betmakers/query?operationName=BmSomethingElse", nil)
	req.Header.Set("Authorization", "Bearer x1")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != 422 {
		t.Errorf("an operation the sim does not answer: %d, want 422", rr.Code)
	}
}

func TestBmSourcesAndMeetings(t *testing.T) {
	w, h, id, races := bmDay(t)
	src := list(t, bmAsk(t, w, h, "", "BmSources", nil)["sources"])
	if len(src) != len(bmSources) {
		t.Errorf("sources: %v", src)
	}
	wantKeys(t, "source", mp(t, src[0]), "code", "name", "isPriceSource", "platformType")

	ms := list(t, bmAsk(t, w, h, "", "BmMeetings", map[string]any{"date": "2026-10-24T00:00:00Z"})["meetingsDated"])
	m := mp(t, ms[0])
	wantKeys(t, "meeting", m, "id", "type", "date", "firstRaceTime", "railPosition", "track", "races")
	wantKeys(t, "track", mp(t, m["track"]), "id", "name", "abbreviation", "country", "state")
	if tr := mp(t, m["track"]); tr["name"] != "Kembla Grange" || tr["state"] != "NSW" || tr["country"] != "AUS" {
		t.Errorf("track: %v", tr)
	}
	if m["type"] != "THOROUGHBRED" || m["date"] != "2026-10-24T00:00:00Z" || m["firstRaceTime"] != "2026-10-24T03:00:00Z" {
		t.Errorf("meeting: %v", m)
	}
	if b, err := base64.StdEncoding.DecodeString(id); err != nil || !strings.HasPrefix(string(b), "meeting:") {
		t.Errorf("meeting id %q is not BetMakers' kind of ID (%v)", id, err)
	}
	wantKeys(t, "race", mp(t, races[0]), "id", "number", "name", "status", "startTime")
	if r := mp(t, races[0]); r["name"] != "Opening Plate" || r["status"] != "OPEN" {
		t.Errorf("race 1 five minutes before the start: %v", r)
	}
	if r := mp(t, races[1]); r["status"] != "FINAL" {
		t.Errorf("race 2 is paying in TAB: %v", r)
	}
	if n := len(list(t, bmAsk(t, w, h, "", "BmMeetings", map[string]any{"date": "2026-10-25T00:00:00Z"})["meetingsDated"])); n != 0 {
		t.Errorf("another day: %d meetings", n)
	}
	one := mp(t, bmAsk(t, w, h, "", "BmMeeting", map[string]any{"id": id})["meeting"])
	wantKeys(t, "meeting", one, "id", "type", "date", "firstRaceTime", "railPosition", "track", "races")
	if got := bmAsk(t, w, h, "", "BmMeeting", map[string]any{"id": "bm90IGFuIGlk"})["meeting"]; got != nil {
		t.Errorf("an unknown meeting is null: %v", got)
	}
}

func TestBmNextToGo(t *testing.T) {
	w, h, _, _ := bmDay(t)
	ask := func(vars map[string]any) []any {
		return list(t, bmAsk(t, w, h, bmBefore, "BmRaces", vars)["races"])
	}
	win := map[string]any{"from": "2026-10-24T02:55:00Z", "to": "2026-10-24T04:00:00Z"}
	got := ask(win)
	if len(got) != 2 {
		t.Fatalf("races in the window: %d", len(got))
	}
	first := mp(t, got[0])
	wantKeys(t, "race", first, "id", "number", "name", "status", "startTime", "meeting")
	wantKeys(t, "meeting", mp(t, first["meeting"]), "id", "type", "date", "track")
	wantKeys(t, "track", mp(t, mp(t, first["meeting"])["track"]), "id", "name", "country", "state")
	if first["number"].(float64) != 1 {
		t.Errorf("soonest first: %v", first)
	}
	if n := len(ask(map[string]any{"from": "2026-10-24T02:55:00Z", "to": "2026-10-24T04:00:00Z", "limit": 1})); n != 1 {
		t.Errorf("limit 1: %d", n)
	}
	if n := len(ask(map[string]any{"from": "2026-10-24T03:10:00Z", "to": "2026-10-24T04:00:00Z"})); n != 1 {
		t.Errorf("a window from after the first start: %d, want 1", n)
	}
	if n := len(ask(map[string]any{"from": "2026-10-24T02:55:00Z"})); n != 0 {
		t.Errorf("no end gives nothing, as the real API does: %d", n)
	}
	harness := []map[string]string{{"key": "MeetingType", "value": "HARNESS"}}
	if n := len(ask(map[string]any{"from": win["from"], "to": win["to"], "include": harness})); n != 0 {
		t.Errorf("include harness: %d", n)
	}
	if n := len(ask(map[string]any{"from": win["from"], "to": win["to"], "exclude": harness})); n != 2 {
		t.Errorf("exclude harness: %d", n)
	}
	two := []map[string]string{{"key": "MeetingType", "value": "HARNESS"}, {"key": "MeetingType", "value": "THOROUGHBRED"}}
	if n := len(ask(map[string]any{"from": win["from"], "to": win["to"], "include": two})); n != 2 {
		t.Errorf("the same key twice means either: %d", n)
	}
}

func TestBmRaceHasTheTabRunnersAndPrices(t *testing.T) {
	w, h, _, races := bmDay(t)
	race := func(i int, at string, sources ...string) map[string]any {
		return mp(t, bmAsk(t, w, h, at, "BmRace", map[string]any{"id": mp(t, races[i])["id"], "sources": sources})["race"])
	}
	r1 := race(0, bmBefore, "V", "N", "NOSUCH")
	wantKeys(t, "race", r1, "id", "number", "name", "status", "startTime", "jumpTime", "updated", "class", "starters", "trackCondition", "weather", "race_distance", "meeting", "competitors", "results")
	wantKeys(t, "meeting", mp(t, r1["meeting"]), "id", "type", "date", "track")
	wantKeys(t, "track", mp(t, mp(t, r1["meeting"])["track"]), "name", "state", "country")
	if r1["status"] != "OPEN" || r1["jumpTime"] != nil || r1["starters"].(float64) != 7 || r1["trackCondition"] != "GOOD" || r1["weather"] != "FINE" {
		t.Errorf("race 1: %v", r1)
	}
	if d := mp(t, r1["race_distance"]); d["value"].(float64) != 1200 || d["unit"] != "METERS" {
		t.Errorf("distance: %v", d)
	}
	cs := list(t, r1["competitors"])
	if len(cs) != 8 {
		t.Fatalf("competitors: %d", len(cs))
	}
	c1 := mp(t, cs[0])
	wantKeys(t, "competitor", c1, "tabNo", "name", "barrier", "jockey", "trainer", "scratchingType", "emergencyIndicator", "lateScratchingTime", "prices")
	if c1["scratchingType"] != "STARTER" || c1["name"] != "Horse 1" {
		t.Errorf("runner 1: %v", c1)
	}
	prices := list(t, c1["prices"])
	if len(prices) != 4 { // WIN and PLACE for each of V and N; the unknown source has none
		t.Fatalf("runner 1's prices: %v", prices)
	}
	wantKeys(t, "price", mp(t, prices[0]), "source", "type", "price", "displayPrice", "updated")
	if sc := mp(t, cs[5]); sc["scratchingType"] != "SCRATCHED" || len(list(t, sc["prices"])) != 0 {
		t.Errorf("runner 6 is scratched in TAB: %v", sc)
	}
	if n := len(list(t, r1["results"])); n != 0 {
		t.Errorf("a race that has not run has %d result sets", n)
	}

	r2 := race(1, bmAfter, "V", "N")
	res := list(t, r2["results"])
	if r2["status"] != "FINAL" || len(res) != 2 { // one latest set for each source
		t.Fatalf("race 2: %v", r2)
	}
	rs := mp(t, res[0])
	wantKeys(t, "result set", rs, "source", "status", "updated", "positions", "dividends")
	var order []float64
	for _, p := range list(t, rs["positions"]) {
		wantKeys(t, "position", mp(t, p), "position", "tabNo", "margin")
		order = append(order, mp(t, p)["tabNo"].(float64))
	}
	if len(order) != 3 || order[0] != 2 || order[1] != 1 || order[2] != 3 {
		t.Errorf("positions follow TAB's result [[2],[1],[3]]: %v", order)
	}
	var types []string
	for _, d := range list(t, rs["dividends"]) {
		wantKeys(t, "dividend", mp(t, d), "type", "dividend", "dividendNumbers", "dividendCombinations", "poolSize", "status")
		types = append(types, mp(t, d)["type"].(string))
	}
	if strings.Join(types, " ") != "WIN PLACE PLACE PLACE QUINELLA EXACTA TRIFECTA" {
		t.Errorf("dividend lines: %v", types)
	}
	if d := mp(t, list(t, rs["dividends"])[0]); d["dividendCombinations"] != "2" || d["status"] != "FINAL" {
		t.Errorf("the win dividend is the winner's: %v", d)
	}
}

func TestBmDeadHeatRunnersShareEachPlace(t *testing.T) {
	a := newBmAPI(newDigiAPI(newTab(NewWorld().Now, "http://sim", t.TempDir(), t.TempDir(), false, false, false)))
	rs := a.resultSet(bmRace{m: digiMeeting{}}, tabDetail{tabRace: tabRace{Results: [][]int{{4}, {2, 7}}}}, "V", "FINAL", "t", false)
	var got []string
	for _, p := range list(t, rs["positions"]) {
		m := mp(t, p)
		got = append(got, strings.Join([]string{jsonNum(m["position"]), jsonNum(m["tabNo"])}, ":"))
	}
	if strings.Join(got, " ") != "1:4 2:2 2:7 3:2 3:7" {
		t.Errorf("a dead heat for second puts both runners at places 2 and 3 (the API's FAQ): %v", got)
	}
}

func jsonNum(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestBmTriggersFollowTheClock(t *testing.T) {
	w, h, id, races := bmDay(t)
	trig := func(i int, at string) map[string]any {
		return mp(t, bmAsk(t, w, h, at, "BmTriggers", map[string]any{"id": mp(t, races[i])["id"], "sources": []string{"V"}})["race"])
	}
	// Five minutes to the start: only PARADING (8 minutes out) has happened; GOING_DOWN is at 4 minutes.
	r := trig(0, bmBefore)
	wantKeys(t, "race", r, "id", "number", "name", "status", "startTime", "jumpTime", "updated", "preJumpStatus", "preJumpStatusHistory", "predictJumpTime", "meeting", "competitors", "results", "priceSets")
	if r["preJumpStatus"] != "PARADING" || len(list(t, r["preJumpStatusHistory"])) != 1 || r["jumpTime"] != nil || r["status"] != "OPEN" {
		t.Errorf("five minutes out: %v", r)
	}
	wantKeys(t, "history", mp(t, list(t, r["preJumpStatusHistory"])[0]), "status", "timestamp")
	wantKeys(t, "competitor", mp(t, list(t, r["competitors"])[0]), "tabNo", "name", "scratchingType", "emergencyIndicator")
	wantKeys(t, "price set", mp(t, list(t, r["priceSets"])[0]), "source", "type", "updated", "suspendedPrice", "poolSize")

	// Ten minutes after the start every step has happened, in order, and the race has a jump time.
	r = trig(0, "2026-10-24T03:10:00Z")
	var steps []string
	var last string
	for _, s := range list(t, r["preJumpStatusHistory"]) {
		m := mp(t, s)
		steps = append(steps, m["status"].(string))
		if ts := m["timestamp"].(string); ts < last {
			t.Errorf("history out of order at %s", ts)
		} else {
			last = ts
		}
	}
	want := "PARADING GOING_DOWN AT_THE_POST BEHIND_THE_GATE FIRST_HORSE_IN THREE_TO_GO LAST_HORSE_IN RACE_JUMPED RACE_FINISH"
	if strings.Join(steps, " ") != want || r["preJumpStatus"] != "RACE_FINISH" {
		t.Errorf("steps: %v, latest %v", steps, r["preJumpStatus"])
	}
	jt, _ := rasTime(r["jumpTime"].(string))
	if d := jt.Sub(time.Date(2026, 10, 24, 3, 0, 0, 0, time.UTC)); d < 20*time.Second || d > 64*time.Second {
		t.Errorf("the jump is %v after the start", d)
	}
	if r["status"] != "PAST_POST" {
		t.Errorf("TAB still has the race Normal here, ten minutes on: %v", r["status"])
	}

	// A race that has paid: the final result and the interim, created together, the final listed first.
	p := trig(1, bmAfter)
	res := list(t, p["results"])
	if p["status"] != "FINAL" || len(res) != 2 || mp(t, res[0])["status"] != "FINAL" || mp(t, res[1])["status"] != "INTERIM" {
		t.Fatalf("a paid race: %v", p)
	}
	wantKeys(t, "result set", mp(t, res[0]), "source", "status", "created", "updated")

	mt := mp(t, bmAsk(t, w, h, bmAfter, "BmMeetingTriggers", map[string]any{"id": id, "sources": []string{"V"}})["meeting"])
	wantKeys(t, "meeting", mt, "id", "type", "date", "track", "races")
	wantKeys(t, "track", mp(t, mt["track"]), "name", "state", "country")
	rr := mp(t, list(t, mt["races"])[0])
	wantKeys(t, "race", rr, "id", "number", "name", "status", "startTime", "jumpTime", "preJumpStatus", "preJumpStatusHistory", "predictJumpTime", "competitors", "results", "priceSets")
	wantKeys(t, "competitor", mp(t, list(t, rr["competitors"])[0]), "tabNo", "scratchingType")
	wantKeys(t, "price set", mp(t, list(t, rr["priceSets"])[0]), "source", "type", "updated", "suspendedPrice")
}

func TestBmStatusThroughTheRace(t *testing.T) {
	start := time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC)
	jump := start.Add(30 * time.Second)
	for _, c := range []struct {
		tab  string
		at   time.Duration // from the start
		want string
	}{
		{"Normal", -time.Hour, "OPEN"}, {"Normal", -time.Second, "OPEN"}, {"Normal", 10 * time.Second, "CLOSED"}, {"Closed", 34 * time.Second, "IN_PROGRESS"},
		{"Closed", 90 * time.Second, "PAST_POST"}, {"Interim", 4 * time.Minute, "INTERIM"}, {"Paying", 4 * time.Minute, "FINAL"}, {"Abandoned", -time.Hour, "ABANDONED"},
	} {
		if got := bmStatus(c.tab, start, jump, start.Add(c.at)); got != c.want {
			t.Errorf("%s at %v: %s, want %s", c.tab, c.at, got, c.want)
		}
	}
}
