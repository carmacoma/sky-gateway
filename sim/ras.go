package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// rasAPI stands in for Racing and Sports' GraphQL API (the gateway's RAS upstream, gateway/ras.go; the notes and the real answers it follows are
// in carmacoma/apiCollection, apis/ras/). It is served at /ras/query, and the gateway's RAS_URL is http://<sim>/ras/query.
//
// Like the DigiAPI, it is made from the TAB fake's day: the same meetings, races, runners and scratchings, the same clock, so a race that is open,
// closed or paying in TAB has the status RAS gives it, and a runner scratched in TAB is scratched in RAS. It does not run GraphQL: the gateway asks
// five fixed documents by operationName (RasMeetings, RasSpeedMaps, RasMeetingSpeedMaps, RasRace, RasRunning), and each is answered in the shape its
// document selects. Any other operation is a 422, as a malformed query is on the real API. As on the real API, a request with no bearer token is a 401
// (any token will do).
//
// What is copied from the real API (apis/ras/samples, schema.md): the shapes, the opaque base64 IDs (ras:1:Race:<n>), upper case track names with
// the state in RAS's own case (Vic), cursors, the page sizes (40 meetings, 30 races), a race's comments, silks and entries, and no speed map for
// a greyhound race. What is guessed, because the demo account has shown nothing else: a race's status through the hour (SCHEDULED, OPEN, PARADING,
// GOING_DOWN, AT_THE_POST, then RUNNING, INTERIM, FINAL from TAB's status), the speed map's phase (UNKNOWN, as the demo has it), the pace word of
// each runner (made up from the runner), the comments' text, no gear changes and no ratings, and the sectionals and in-running positions of a
// finished race (made up from TAB's result order: the demo returned none).
type rasAPI struct {
	d    *digiAPI
	base string
}

func newRasAPI(d *digiAPI, base string) *rasAPI {
	return &rasAPI{d: d, base: strings.TrimRight(base, "/")}
}

func (a *rasAPI) Name() string          { return "ras" }
func (a *rasAPI) Match(p string) bool   { return strings.HasPrefix(p, "/ras/") }
func (a *rasAPI) Handler() http.Handler { return http.HandlerFunc(a.serve) }
func (a *rasAPI) Empty() string {
	return `{"data":{"meetings":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}`
}
func (a *rasAPI) Reset()              {}
func (a *rasAPI) Apply(e Event) error { return &unsupported{api: "ras", kind: e.Kind} }
func (a *rasAPI) Info() map[string]any {
	d, ms := a.day()
	return map[string]any{"built": true, "day": d, "meetings": len(ms)}
}

// A RAS ID is opaque base64 text: ras:1:<Type>:<number>, unpadded.
func rasID(kind string, n string) string {
	return base64.RawStdEncoding.EncodeToString([]byte("ras:1:" + kind + ":" + n))
}

func rasNum(parts ...string) string { return stableID(parts...) }

// States as RAS writes a track's region, and a track's time zone.
var rasRegion = map[string]string{"NSW": "NSW", "VIC": "Vic", "QLD": "Qld", "SA": "SA", "WA": "WA", "TAS": "Tas", "ACT": "ACT", "NT": "NT"}
var rasZone = map[string]string{
	"NSW": "Australia/Sydney", "ACT": "Australia/Sydney", "VIC": "Australia/Melbourne", "TAS": "Australia/Hobart", "QLD": "Australia/Brisbane",
	"SA": "Australia/Adelaide", "WA": "Australia/Perth", "NT": "Australia/Darwin",
}

func rasCode(m digiMeeting) string {
	switch m.Type {
	case "H":
		return "HARNESS"
	case "G":
		return "GREYHOUND"
	}
	return "THOROUGHBRED"
}

// day is the TAB day's Australian meetings (RAS's demo account shows only Australia, and the sim has no state for an overseas meeting).
func (a *rasAPI) day() (string, []digiMeeting) {
	date, all := a.d.meetings()
	var out []digiMeeting
	for _, m := range all {
		if domestic[m.Location] {
			out = append(out, m)
		}
	}
	return date, out
}

func (a *rasAPI) meetingID(m digiMeeting) string {
	return rasID("Meeting", rasNum(m.Date, m.Venue, m.Type, "meeting"))
}
func (a *rasAPI) raceID(m digiMeeting, n int) string {
	return rasID("Race", rasNum(m.Date, m.Venue, m.Type, strconv.Itoa(n)))
}

func rasTime(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, s)
	return t.UTC(), err == nil
}

func rasStamp(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format("2006-01-02T15:04:05Z")
}

// rasStatus is RAS's status for a race from TAB's status and the clock. TAB stays Normal until the start, so the run-up (OPEN, PARADING, GOING_DOWN,
// AT_THE_POST) is told from the time to the start; guessed, as the demo never had a status.
func rasStatus(tabStatus string, start, now time.Time) string {
	switch tabStatus {
	case "Closed":
		return "RUNNING"
	case "Interim":
		return "INTERIM"
	case "Paying":
		return "FINAL"
	case "Abandoned":
		return "ABANDONED"
	case "Cancelled":
		return "CANCELLED"
	}
	if start.IsZero() {
		return "SCHEDULED"
	}
	switch to := start.Sub(now); {
	case to > 30*time.Minute:
		return "SCHEDULED"
	case to > 10*time.Minute:
		return "OPEN"
	case to > 4*time.Minute:
		return "PARADING"
	case to > 2*time.Minute:
		return "GOING_DOWN"
	}
	return "AT_THE_POST"
}

// raceRow is what the day's races list gives about a race, before any detail is read.
type rasRace struct {
	m      digiMeeting
	race   tabRace
	start  time.Time
	status string
}

func (a *rasAPI) races(m digiMeeting, now time.Time) []rasRace {
	var out []rasRace
	for _, r := range m.Races {
		st, _ := rasTime(r.Start)
		out = append(out, rasRace{m: m, race: r, start: st, status: rasStatus(r.Status, st, now)})
	}
	return out
}

func rasPageInfo(has bool, end string) map[string]any {
	var e any
	if end != "" {
		e = end
	}
	return map[string]any{"hasNextPage": has, "endCursor": e}
}

func rasCursor(i int) string {
	return base64.RawStdEncoding.EncodeToString([]byte("c:" + strconv.Itoa(i)))
}

// rasFrom reads a cursor back: where the next page starts.
func rasFrom(after string) int {
	b, err := base64.RawStdEncoding.DecodeString(after)
	if err != nil || !strings.HasPrefix(string(b), "c:") {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimPrefix(string(b), "c:"))
	return n
}

type rasRequest struct {
	Operation string         `json:"operationName"`
	Variables map[string]any `json:"variables"`
}

func (a *rasAPI) readRequest(r *http.Request) (rasRequest, bool) {
	var req rasRequest
	if r.Method == http.MethodPost {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if json.Unmarshal(b, &req) != nil {
			return req, false
		}
		return req, true
	}
	q := r.URL.Query()
	req.Operation = q.Get("operationName")
	if v := q.Get("variables"); v != "" && json.Unmarshal([]byte(v), &req.Variables) != nil {
		return req, false
	}
	return req, true
}

func rasErrors(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"errors": []map[string]any{{"message": msg}}})
}

func (a *rasAPI) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/ras/query" {
		http.NotFound(w, r)
		return
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") || len(r.Header.Get("Authorization")) < len("Bearer x") {
		rasErrors(w, http.StatusUnauthorized, "GraphQL authentication required")
		return
	}
	req, ok := a.readRequest(r)
	if !ok {
		rasErrors(w, http.StatusUnprocessableEntity, "the request is not valid JSON")
		return
	}
	str := func(k string) string { s, _ := req.Variables[k].(string); return s }
	var data map[string]any
	switch req.Operation {
	case "RasMeetings":
		data = a.meetings(str("date"), str("after"))
	case "RasSpeedMaps":
		data = a.speedMaps(str("date"), str("after"), req.Variables)
	case "RasMeetingSpeedMaps":
		data = a.meetingSpeedMaps(str("id"))
	case "RasRace":
		data = a.race(str("id"))
	case "RasRunning":
		data = a.running(str("id"))
	default:
		rasErrors(w, http.StatusUnprocessableEntity, fmt.Sprintf("operation %q is not one the sim answers", req.Operation))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data})
}

func rasSource(code string) map[string]any { return map[string]any{"code": code} }

func (a *rasAPI) track(m digiMeeting) map[string]any {
	return map[string]any{
		"id": rasID("Track", rasNum("track", m.Venue, m.Type)), "name": strings.ToUpper(m.Name), "abbreviation": strings.ToUpper(m.Name), "country": "AUS",
		"region": rasRegion[m.Location], "timeZone": rasZone[m.Location],
		"externalIds": map[string]any{"nodes": []any{map[string]any{"value": rasNum("tracknumber", m.Venue, m.Type)[:3], "source": rasSource("RAS")}}},
	}
}

func (a *rasAPI) meetings(date, after string) map[string]any {
	d, ms := a.day()
	now := a.d.tab.now()
	var nodes []any
	if date == d {
		for _, m := range ms {
			rs := a.races(m, now)
			var races []any
			var first time.Time
			for i, r := range rs {
				if i == 0 || r.start.Before(first) {
					first = r.start
				}
				if len(races) < 20 {
					races = append(races, map[string]any{"id": a.raceID(m, r.race.Number), "number": r.race.Number, "name": strings.ToUpper(r.race.Name), "status": r.status, "scheduledStartAt": rasStamp(r.start)})
				}
			}
			nodes = append(nodes, map[string]any{
				"id": a.meetingID(m), "date": m.Date, "racingCode": rasCode(m), "firstRaceAt": rasStamp(first), "track": a.track(m),
				"externalIds": map[string]any{"nodes": []any{
					map[string]any{"value": rasNum(m.Date, m.Venue, m.Type, "meeting"), "source": rasSource("RAS")},
					map[string]any{"value": rasNum(m.Date, m.Venue, m.Type, "rbhq"), "source": rasSource("RBHQ")},
				}},
				"races": map[string]any{"nodes": races},
			})
		}
	}
	page, has, end := rasPage(nodes, after, 40)
	return map[string]any{"meetings": map[string]any{"nodes": page, "pageInfo": rasPageInfo(has, end)}}
}

// rasPage cuts one page out of a list, from the cursor, and says whether there is more and where the next page starts.
func rasPage(all []any, after string, size int) (page []any, has bool, end string) {
	from := rasFrom(after)
	if from > len(all) {
		from = len(all)
	}
	to := min(from+size, len(all))
	page = all[from:to]
	if page == nil {
		page = []any{}
	}
	if to < len(all) {
		return page, true, rasCursor(to)
	}
	return page, false, ""
}

// The pace words of a speed map. Made up from the runner (the demo's words are all that is real), the same whenever it is asked.
var rasPace = []string{"Leader", "Pace", "Off pace", "Midfield", "Off midfield", "Backmarker"}

func (a *rasAPI) entryStatus(ru tabRunner, race rasRace) string {
	switch ru.Fixed.Status {
	case "Scratched":
		return "SCRATCHED"
	case "LateScratched":
		return "LATE_SCRATCHED"
	}
	switch race.status {
	case "RUNNING", "INTERIM", "FINAL":
		return "STARTER"
	}
	return "DECLARED"
}

// speedMap is the race's one map, or none for a greyhound race (RAS has none). withName adds each runner's published name (meetingspeedmaps and race).
func (a *rasAPI) speedMap(race rasRace, det tabDetail, withName bool) []any {
	if race.m.Type == "G" {
		return []any{}
	}
	var entries []any
	for _, ru := range det.Runners {
		run := map[string]any{"runnerNumber": ru.Number, "entryStatus": a.entryStatus(ru, race)}
		if withName {
			run["publishedName"] = ru.Name
		}
		entries = append(entries, map[string]any{
			"availability": "AVAILABLE", "description": rasPace[hash(race.m.Date, race.m.Venue, strconv.Itoa(race.race.Number), strconv.Itoa(ru.Number), "pace")%uint32(len(rasPace))],
			"expectedPosition": nil, "score": nil, "scoreScale": nil, "run": run,
		})
	}
	return []any{map[string]any{
		"id": rasID("SpeedMap", rasNum(race.m.Date, race.m.Venue, race.m.Type, strconv.Itoa(race.race.Number), "map")), "phase": "UNKNOWN", "source": rasSource("RAS"),
		"entries": map[string]any{"totalCount": len(entries), "nodes": entries},
	}}
}

func (a *rasAPI) raceHead(race rasRace) map[string]any {
	return map[string]any{
		"id": a.raceID(race.m, race.race.Number), "number": race.race.Number, "name": strings.ToUpper(race.race.Name), "scheduledStartAt": rasStamp(race.start),
	}
}

func (a *rasAPI) speedMaps(date, after string, vars map[string]any) map[string]any {
	d, ms := a.day()
	now := a.d.tab.now()
	codes := map[string]bool{}
	if l, ok := vars["codes"].([]any); ok {
		for _, c := range l {
			codes[fmt.Sprint(c)] = true
		}
	}
	type place struct{ country, region string }
	var places []place
	if l, ok := vars["places"].([]any); ok {
		for _, p := range l {
			if m, ok := p.(map[string]any); ok {
				places = append(places, place{fmt.Sprint(m["countryCode"]), fmt.Sprint(m["region"])})
			}
		}
	}
	var all []rasRace
	if date == d {
		for _, m := range ms {
			if len(codes) > 0 && !codes[rasCode(m)] {
				continue
			}
			if len(places) > 0 {
				ok := false
				for _, p := range places {
					ok = ok || (p.country == "AUS" && strings.EqualFold(p.region, rasRegion[m.Location]))
				}
				if !ok {
					continue
				}
			}
			all = append(all, a.races(m, now)...)
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].start.Before(all[j].start) })
	var nodes []any
	for _, r := range all {
		nodes = append(nodes, r)
	}
	page, has, end := rasPage(nodes, after, 30)
	out := []any{}
	for _, p := range page {
		r := p.(rasRace)
		det, _ := a.d.detail(r.m, r.race.Number)
		n := a.raceHead(r)
		n["meeting"] = map[string]any{
			"id": a.meetingID(r.m), "date": r.m.Date, "racingCode": rasCode(r.m),
			"track": map[string]any{"name": strings.ToUpper(r.m.Name), "country": "AUS", "region": rasRegion[r.m.Location]},
		}
		n["speedMaps"] = map[string]any{"nodes": a.speedMap(r, det, false), "pageInfo": map[string]any{"hasNextPage": false}}
		out = append(out, n)
	}
	return map[string]any{"races": map[string]any{"nodes": out, "pageInfo": rasPageInfo(has, end)}}
}

func (a *rasAPI) findMeeting(id string) (digiMeeting, bool) {
	_, ms := a.day()
	for _, m := range ms {
		if a.meetingID(m) == id {
			return m, true
		}
	}
	return digiMeeting{}, false
}

func (a *rasAPI) findRace(id string) (rasRace, bool) {
	_, ms := a.day()
	now := a.d.tab.now()
	for _, m := range ms {
		for _, r := range a.races(m, now) {
			if a.raceID(m, r.race.Number) == id {
				return r, true
			}
		}
	}
	return rasRace{}, false
}

func (a *rasAPI) meetingSpeedMaps(id string) map[string]any {
	m, ok := a.findMeeting(id)
	if !ok {
		return map[string]any{"meeting": nil}
	}
	now := a.d.tab.now()
	var races []any
	for i, r := range a.races(m, now) {
		if i >= 20 {
			break
		}
		det, _ := a.d.detail(m, r.race.Number)
		n := a.raceHead(r)
		n["speedMaps"] = map[string]any{"nodes": a.speedMap(r, det, true), "pageInfo": map[string]any{"hasNextPage": false}}
		races = append(races, n)
	}
	return map[string]any{"meeting": map[string]any{
		"id": a.meetingID(m), "date": m.Date, "racingCode": rasCode(m),
		"track": map[string]any{"id": a.track(m)["id"], "name": strings.ToUpper(m.Name), "country": "AUS", "region": rasRegion[m.Location]},
		"races": map[string]any{"nodes": races, "pageInfo": map[string]any{"hasNextPage": false}},
	}}
}

func (a *rasAPI) race(id string) map[string]any {
	r, ok := a.findRace(id)
	if !ok {
		return map[string]any{"race": nil}
	}
	det, _ := a.d.detail(r.m, r.race.Number)
	var actual any
	switch r.status {
	case "RUNNING", "INTERIM", "FINAL":
		actual = rasStamp(r.start)
	}
	var runs []any
	for _, ru := range det.Runners {
		var silks any
		if c := silkColor(r.m, r.race, ru); c != nil {
			silks = map[string]any{"description": "Sim silks " + fmt.Sprint(c), "image": map[string]any{"url": a.base + "/silks/JC" + fmt.Sprint(c) + ".png"}}
		}
		runs = append(runs, map[string]any{
			"runnerNumber": ru.Number, "publishedName": ru.Name, "entryStatus": a.entryStatus(ru, r), "silks": silks,
			"gearChanges": map[string]any{"nodes": []any{}},
			"comments":    map[string]any{"nodes": []any{map[string]any{"text": "Sim comment: " + ru.Name + " is trained by " + ru.Trainer + ".", "source": rasSource("RAS"), "updatedAt": nil}}},
			"ratings":     map[string]any{"nodes": []any{}},
		})
	}
	var maps []any
	for _, sm := range a.speedMap(r, det, false) {
		m := sm.(map[string]any)
		// the race's own query selects the entries without the totalCount, with each entry's runner number only
		var ents []any
		for _, e := range m["entries"].(map[string]any)["nodes"].([]any) {
			en := e.(map[string]any)
			en["run"] = map[string]any{"runnerNumber": en["run"].(map[string]any)["runnerNumber"]}
			ents = append(ents, en)
		}
		maps = append(maps, map[string]any{"phase": m["phase"], "source": m["source"], "entries": map[string]any{"nodes": ents}})
	}
	return map[string]any{"race": map[string]any{
		"id": a.raceID(r.m, r.race.Number), "number": r.race.Number, "name": strings.ToUpper(r.race.Name), "status": r.status, "statusCode": nil,
		"scheduledStartAt": rasStamp(r.start), "actualStartAt": actual, "updatedAt": nil,
		"meeting":   map[string]any{"id": a.meetingID(r.m), "date": r.m.Date, "racingCode": rasCode(r.m), "track": map[string]any{"name": strings.ToUpper(r.m.Name)}},
		"comments":  map[string]any{"nodes": []any{map[string]any{"text": "Sim comment on " + r.race.Name + ".", "source": rasSource("RAS"), "updatedAt": nil}}},
		"speedMaps": map[string]any{"nodes": maps},
		"runs":      map[string]any{"nodes": runs},
	}}
}

// running is a finished race's sectionals and in-running positions, made up from TAB's result order (RAS's demo returned none): the winner's last
// four 200 metres, and each placed runner's own, a little slower the further back it finished, and where it was at the 800 and 400 metre marks.
func (a *rasAPI) running(id string) map[string]any {
	r, ok := a.findRace(id)
	if !ok {
		return map[string]any{"race": nil}
	}
	det, _ := a.d.detail(r.m, r.race.Number)
	finished := r.status == "INTERIM" || r.status == "FINAL"
	sect := func(basis string, extra float64) []any {
		out := []any{}
		for i := 0; i < 4; i++ {
			from := 800 - 200*i
			out = append(out, map[string]any{
				"order": i + 1, "label": fmt.Sprintf("%dm-%dm", from, from-200), "fromMetres": from, "toMetres": from - 200, "distanceMetres": 200,
				"seconds": 11.5 + 0.1*float64(i) + extra, "basis": basis, "isEstimated": true, "source": rasSource("RAS"),
			})
		}
		return out
	}
	place := map[int]int{}
	n := 0
	for _, grp := range det.Results {
		for _, ru := range grp {
			n++
			place[ru] = n
		}
	}
	var runs []any
	for _, ru := range det.Runners {
		s, in := []any{}, []any{}
		if p, ok := place[ru.Number]; ok && finished {
			s = sect("RUNNER", 0.15*float64(p-1))
			for i, mark := range []int{800, 400, 0} {
				pos := min(len(place), max(1, p+int(hash(r.m.Date, r.m.Venue, strconv.Itoa(r.race.Number), strconv.Itoa(ru.Number), strconv.Itoa(mark))%3)-1))
				in = append(in, map[string]any{"order": i + 1, "label": fmt.Sprintf("%dm", mark), "distanceFromStartMetres": max(r.race.Distance-mark, 0), "position": pos})
			}
		}
		runs = append(runs, map[string]any{"runnerNumber": ru.Number, "sectionals": map[string]any{"nodes": s}, "inRunning": map[string]any{"nodes": in}})
	}
	race := []any{}
	if finished {
		race = sect("RACE_WINNER", 0)
	}
	return map[string]any{"race": map[string]any{
		"id": a.raceID(r.m, r.race.Number), "number": r.race.Number, "status": r.status,
		"sectionals": map[string]any{"nodes": race}, "runs": map[string]any{"nodes": runs},
	}}
}
