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

// rasAsk asks the fake the way the gateway does: a GET to /ras/query with the operation's name and its variables, and a bearer token.
func rasAsk(t *testing.T, h http.Handler, op string, vars map[string]any) map[string]any {
	t.Helper()
	vj, _ := json.Marshal(vars)
	req := httptest.NewRequest("GET", "/ras/query?"+url.Values{"operationName": {op}, "variables": {string(vj)}}.Encode(), nil)
	req.Header.Set("Authorization", "Bearer DEMO")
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

func obj(t *testing.T, v any, path ...string) map[string]any {
	t.Helper()
	for _, p := range path {
		m, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("no object at %v", path)
		}
		v = m[p]
	}
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("no object at %v: %v", path, v)
	}
	return m
}

func nodes(t *testing.T, v any, path ...string) []any {
	t.Helper()
	return obj(t, v, path[:len(path)-1]...)[path[len(path)-1]].(map[string]any)["nodes"].([]any)
}

func keys(m map[string]any) map[string]bool {
	out := map[string]bool{}
	for k := range m {
		out[k] = true
	}
	return out
}

func wantKeys(t *testing.T, what string, m map[string]any, want ...string) {
	t.Helper()
	got := keys(m)
	for _, k := range want {
		if !got[k] {
			t.Errorf("%s has no %q (has %v)", what, k, m)
		}
		delete(got, k)
	}
	if len(got) > 0 {
		t.Errorf("%s has fields its document does not select: %v", what, got)
	}
}

func TestRasNeedsABearerToken(t *testing.T) {
	_, _, h := digiSim(t)
	for name, auth := range map[string]string{"none": "", "not bearer": "Basic abc", "empty": "Bearer "} {
		req := httptest.NewRequest("GET", "/ras/query?operationName=RasMeetings", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 401 || !strings.Contains(rec.Body.String(), "GraphQL authentication required") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	req := httptest.NewRequest("GET", "/ras/query?operationName=RasSomethingElse", nil)
	req.Header.Set("Authorization", "Bearer DEMO")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 422 {
		t.Errorf("an operation the sim does not answer: %d, want 422", rec.Code)
	}
}

func TestRasMeetingsAreTheTabDay(t *testing.T) {
	_, _, h := digiSim(t)
	d := rasAsk(t, h, "RasMeetings", map[string]any{"date": "2026-10-24"})
	ms := nodes(t, d, "meetings")
	if len(ms) != 1 { // the meeting with no venue code is not in it
		t.Fatalf("meetings: %d, want 1: %v", len(ms), ms)
	}
	m := ms[0].(map[string]any)
	wantKeys(t, "meeting", m, "id", "date", "racingCode", "firstRaceAt", "track", "externalIds", "races")
	wantKeys(t, "track", obj(t, m, "track"), "id", "name", "abbreviation", "country", "region", "timeZone", "externalIds")
	if tr := obj(t, m, "track"); tr["name"] != "KEMBLA GRANGE" || tr["region"] != "NSW" || tr["country"] != "AUS" || tr["timeZone"] != "Australia/Sydney" {
		t.Errorf("track: %v", tr)
	}
	if m["racingCode"] != "THOROUGHBRED" || m["firstRaceAt"] != "2026-10-24T03:00:00Z" {
		t.Errorf("meeting: %v", m)
	}
	id, _ := base64.RawStdEncoding.DecodeString(m["id"].(string))
	if !strings.HasPrefix(string(id), "ras:1:Meeting:") {
		t.Errorf("id %q is not a RAS graph ID", id)
	}
	ex := nodes(t, m, "externalIds")
	if len(ex) != 2 || obj(t, ex[0], "source")["code"] != "RAS" || obj(t, ex[1], "source")["code"] != "RBHQ" {
		t.Errorf("external IDs: %v", ex)
	}
	races := nodes(t, m, "races")
	if len(races) != 2 {
		t.Fatalf("races: %v", races)
	}
	wantKeys(t, "race", races[0].(map[string]any), "id", "number", "name", "status", "scheduledStartAt")
	if races[1].(map[string]any)["status"] != "FINAL" || races[1].(map[string]any)["name"] != "SECOND" {
		t.Errorf("race 2 is paying in TAB, so FINAL here: %v", races[1])
	}
	if pi := obj(t, d, "meetings", "pageInfo"); pi["hasNextPage"] != false || pi["endCursor"] != nil {
		t.Errorf("pageInfo: %v", pi)
	}
	if len(nodes(t, rasAsk(t, h, "RasMeetings", map[string]any{"date": "2026-10-25"}), "meetings")) != 0 {
		t.Error("another day should have no meetings")
	}
}

func TestRasRaceIsTheTabRace(t *testing.T) {
	_, _, h := digiSim(t)
	ms := nodes(t, rasAsk(t, h, "RasMeetings", map[string]any{"date": "2026-10-24"}), "meetings")
	races := nodes(t, ms[0], "races")
	r1 := obj(t, rasAsk(t, h, "RasRace", map[string]any{"id": races[0].(map[string]any)["id"]}), "race")
	wantKeys(t, "race", r1, "id", "number", "name", "status", "statusCode", "scheduledStartAt", "actualStartAt", "updatedAt", "meeting", "comments", "speedMaps", "runs")
	runs := nodes(t, r1, "runs")
	if len(runs) != 8 {
		t.Fatalf("runs: %d", len(runs))
	}
	wantKeys(t, "run", runs[0].(map[string]any), "runnerNumber", "publishedName", "entryStatus", "silks", "gearChanges", "comments", "ratings")
	if got := runs[5].(map[string]any)["entryStatus"]; got != "SCRATCHED" {
		t.Errorf("runner 6 is scratched in TAB: %v", got)
	}
	if got := runs[0].(map[string]any)["entryStatus"]; got != "DECLARED" && got != "STARTER" {
		t.Errorf("runner 1: %v", got)
	}
	if u := obj(t, runs[0], "silks", "image")["url"].(string); !strings.HasPrefix(u, "http://sim:8095/silks/JC") || !strings.HasSuffix(u, ".png") {
		t.Errorf("silk url %q should be the sim's own silks host", u)
	}
	sm := nodes(t, r1, "speedMaps")[0].(map[string]any)
	wantKeys(t, "speed map", sm, "phase", "source", "entries")
	ents := nodes(t, sm, "entries")
	wantKeys(t, "entry", ents[0].(map[string]any), "availability", "description", "expectedPosition", "score", "scoreScale", "run")
	wantKeys(t, "entry run", obj(t, ents[0], "run"), "runnerNumber")
	if len(ents) != 8 {
		t.Errorf("entries: %d", len(ents))
	}
	r2 := obj(t, rasAsk(t, h, "RasRace", map[string]any{"id": races[1].(map[string]any)["id"]}), "race")
	if r2["status"] != "FINAL" || r2["actualStartAt"] != "2026-10-24T03:35:00Z" {
		t.Errorf("race 2: %v %v", r2["status"], r2["actualStartAt"])
	}
	if got := rasAsk(t, h, "RasRace", map[string]any{"id": "bm90IGFuIGlk"})["race"]; got != nil {
		t.Errorf("an unknown ID answers null, as the real API does: %v", got)
	}
}

func TestRasSpeedMaps(t *testing.T) {
	_, _, h := digiSim(t)
	d := rasAsk(t, h, "RasSpeedMaps", map[string]any{"date": "2026-10-24", "codes": []string{"THOROUGHBRED"}, "places": []map[string]string{{"countryCode": "AUS", "region": "NSW"}}})
	rs := nodes(t, d, "races")
	if len(rs) != 2 {
		t.Fatalf("races: %d", len(rs))
	}
	r := rs[0].(map[string]any)
	wantKeys(t, "race", r, "id", "number", "name", "scheduledStartAt", "meeting", "speedMaps")
	wantKeys(t, "meeting", obj(t, r, "meeting"), "id", "date", "racingCode", "track")
	wantKeys(t, "track", obj(t, r, "meeting", "track"), "name", "country", "region")
	sm := r["speedMaps"].(map[string]any)["nodes"].([]any)[0].(map[string]any)
	wantKeys(t, "run in a day's speed map has no name", obj(t, nodes(t, sm, "entries")[0], "run"), "runnerNumber", "entryStatus")
	if sm["entries"].(map[string]any)["totalCount"].(float64) != 8 {
		t.Errorf("totalCount: %v", sm["entries"])
	}
	for _, other := range []map[string]any{
		{"date": "2026-10-24", "codes": []string{"HARNESS"}},
		{"date": "2026-10-24", "places": []map[string]string{{"countryCode": "AUS", "region": "Vic"}}},
		{"date": "2026-10-25"},
	} {
		if n := len(nodes(t, rasAsk(t, h, "RasSpeedMaps", other), "races")); n != 0 {
			t.Errorf("%v: %d races, want none", other, n)
		}
	}
	// a meeting's own question carries each runner's name
	ms := nodes(t, rasAsk(t, h, "RasMeetings", map[string]any{"date": "2026-10-24"}), "meetings")
	mm := obj(t, rasAsk(t, h, "RasMeetingSpeedMaps", map[string]any{"id": ms[0].(map[string]any)["id"]}), "meeting")
	wantKeys(t, "meeting", mm, "id", "date", "racingCode", "track", "races")
	run := obj(t, nodes(t, nodes(t, mm, "races")[0], "speedMaps")[0].(map[string]any), "entries")["nodes"].([]any)[0]
	wantKeys(t, "run", obj(t, run, "run"), "runnerNumber", "entryStatus", "publishedName")
}

func TestRasRunningHasSectionalsOnlyOnceTheRaceIsRun(t *testing.T) {
	_, _, h := digiSim(t)
	ms := nodes(t, rasAsk(t, h, "RasMeetings", map[string]any{"date": "2026-10-24"}), "meetings")
	races := nodes(t, ms[0], "races")
	run := func(i int) map[string]any {
		return obj(t, rasAsk(t, h, "RasRunning", map[string]any{"id": races[i].(map[string]any)["id"]}), "race")
	}
	before := run(0)
	wantKeys(t, "race", before, "id", "number", "status", "sectionals", "runs")
	if n := len(nodes(t, before, "sectionals")); n != 0 {
		t.Errorf("a race that has not run has %d sectionals", n)
	}
	after := run(1)
	if after["status"] != "FINAL" || len(nodes(t, after, "sectionals")) != 4 {
		t.Fatalf("race 2: %v", after)
	}
	wantKeys(t, "sectional", nodes(t, after, "sectionals")[0].(map[string]any), "order", "label", "fromMetres", "toMetres", "distanceMetres", "seconds", "basis", "isEstimated", "source")
	byRunner := map[float64]map[string]any{}
	for _, r := range nodes(t, after, "runs") {
		byRunner[r.(map[string]any)["runnerNumber"].(float64)] = r.(map[string]any)
	}
	winner, third, last := byRunner[2], byRunner[3], byRunner[8]
	if len(nodes(t, winner, "sectionals")) != 4 || len(nodes(t, winner, "inRunning")) != 3 {
		t.Errorf("the winner (runner 2 in TAB's result): %v", winner)
	}
	wantKeys(t, "in running", nodes(t, winner, "inRunning")[0].(map[string]any), "order", "label", "distanceFromStartMetres", "position")
	if len(nodes(t, last, "sectionals")) != 0 || len(nodes(t, last, "inRunning")) != 0 {
		t.Errorf("a runner TAB has no place for has none: %v", last)
	}
	ws := nodes(t, winner, "sectionals")[0].(map[string]any)["seconds"].(float64)
	ts := nodes(t, third, "sectionals")[0].(map[string]any)["seconds"].(float64)
	if ts <= ws {
		t.Errorf("the third runner's section %.2f should be slower than the winner's %.2f", ts, ws)
	}
}

func TestRasStatusThroughTheHour(t *testing.T) {
	start := time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		tab  string
		in   time.Duration // time to the start
		want string
	}{
		{"Normal", 2 * time.Hour, "SCHEDULED"}, {"Normal", 20 * time.Minute, "OPEN"}, {"Normal", 6 * time.Minute, "PARADING"},
		{"Normal", 3 * time.Minute, "GOING_DOWN"}, {"Normal", time.Minute, "AT_THE_POST"}, {"Closed", -time.Minute, "RUNNING"},
		{"Interim", -5 * time.Minute, "INTERIM"}, {"Paying", -9 * time.Minute, "FINAL"}, {"Abandoned", time.Hour, "ABANDONED"},
	} {
		if got := rasStatus(c.tab, start, start.Add(-c.in)); got != c.want {
			t.Errorf("%s with %v to go: %s, want %s", c.tab, c.in, got, c.want)
		}
	}
}

func TestRasPagesFollowTheirCursors(t *testing.T) {
	var all []any
	for i := 0; i < 95; i++ {
		all = append(all, i)
	}
	after, seen := "", 0
	for pages := 0; ; pages++ {
		page, has, end := rasPage(all, after, 40)
		seen += len(page)
		if !has {
			break
		}
		if end == "" || pages > 5 {
			t.Fatalf("page %d: has more but cursor %q", pages, end)
		}
		after = end
	}
	if seen != 95 {
		t.Errorf("pages held %d of 95", seen)
	}
	if page, has, _ := rasPage(all, rasCursor(500), 40); len(page) != 0 || has {
		t.Errorf("a cursor past the end: %v %v", page, has)
	}
	if rasFrom("not a cursor") != 0 {
		t.Error("a bad cursor starts at the beginning")
	}
}
