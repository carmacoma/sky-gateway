package main

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// bmAPI stands in for BetMakers' RaceOdds GraphQL API (the Deltafusor endpoint; the gateway's BETMAKERS upstream, gateway/betmakers.go; the notes, the
// schema and the real answers it follows are in carmacoma/apiCollection, apis/betmakers/). It is served at /betmakers/query, and the gateway's
// BETMAKERS_URL is http://<sim>/betmakers/query with any BETMAKERS_TOKEN.
//
// Like the DigiAPI and RAS fakes it is made from the TAB fake's day: the same meetings, races, runners, scratchings and result order, and the same clock,
// so a race that closes in TAB closes here, a runner scratched in TAB is SCRATCHED here, and a race that pays in TAB has its result sets and dividends
// here. It does not run GraphQL: the gateway asks seven fixed documents by operationName (BmSources, BmMeetings, BmMeeting, BmRaces, BmRace, BmTriggers,
// BmMeetingTriggers), and each is answered in the shape its document selects. Any other operation is a 422. A request with no bearer token is a 401.
//
// What is copied from the real API (apis/betmakers/samples and NOTES.md, production's behaviour where integration's differs): the shapes, the opaque IDs
// (race:<n>, meeting:<n>, track:<n>, base64 with padding), the status words, the pre-jump steps with the order and spacing the production survey showed,
// the result sets (an INTERIM and a FINAL once the race has paid, a dead heat's runners at each place they share), the dividend lines, `margin` 0 and
// `lateScratchingTime` null (what the account can read), and `date` as midnight UTC. Unlike integration's DEMO-ALL token, which is not licensed for pre-jump
// steps, it serves them, as production does: that is what the trigger controller needs.
//
// Guessed, because the notes and samples do not show it: the time of each pre-jump step before the jump (PARADING, GOING_DOWN and AT_THE_POST for
// thoroughbreds and harness; the real ones are not recorded), the jump a little after the start, when the interim and final results are created (170
// seconds after the start, just before TAB pays), each source's prices and pool sizes (made from TAB's fixed prices), the exotic dividends, the
// track states of an overseas meeting (there are none: only Australian meetings are in it), and the 401 for no token. Prices are served for the sources
// listed in bmSources only.
type bmAPI struct{ d *digiAPI }

func newBmAPI(d *digiAPI) *bmAPI { return &bmAPI{d: d} }

func (a *bmAPI) Name() string          { return "betmakers" }
func (a *bmAPI) Match(p string) bool   { return strings.HasPrefix(p, "/betmakers/") }
func (a *bmAPI) Handler() http.Handler { return http.HandlerFunc(a.serve) }
func (a *bmAPI) Empty() string         { return `{"data":{"meetingsDated":[]}}` }
func (a *bmAPI) Reset()                {}
func (a *bmAPI) Apply(e Event) error   { return &unsupported{api: "betmakers", kind: e.Kind} }
func (a *bmAPI) Info() map[string]any {
	d, ms := a.day()
	return map[string]any{"built": true, "day": d, "meetings": len(ms)}
}

// bmSources are the price providers the fake knows, as /sources lists them. A source asked for that is not here has no prices and no results, as for a
// source the account may not read. The demo account reads only V; this one reads these, as the production account does.
var bmSources = []struct{ Code, Name string }{
	{"V", "TAB VIC"}, {"N", "TAB NSW"}, {"Q", "UBET"}, {"OP", "Official Price"}, {"TNT", "TAB National Tote"},
}

func bmKnown(code string) bool {
	for _, s := range bmSources {
		if s.Code == code {
			return true
		}
	}
	return false
}

// bmID is an opaque ID the way BetMakers writes it: kind:number in padded base64.
func bmID(kind, n string) string { return base64.StdEncoding.EncodeToString([]byte(kind + ":" + n)) }

func bmStamp(t time.Time) any { return rasStamp(t) }

func bmTitle(s string) string {
	words := strings.Fields(strings.ToLower(s))
	for i, w := range words {
		words[i] = strings.ToUpper(w[:1]) + w[1:]
	}
	return strings.Join(words, " ")
}

func bmType(m digiMeeting) string { return rasCode(m) }

// day is the TAB day's Australian meetings, as for RAS.
func (a *bmAPI) day() (string, []digiMeeting) { return (&rasAPI{d: a.d}).day() }

func (a *bmAPI) meetingID(m digiMeeting) string {
	return bmID("meeting", "6"+stableID(m.Date, m.Venue, m.Type, "bm")+"0914")
}
func (a *bmAPI) raceID(m digiMeeting, n int) string {
	return bmID("race", "16"+stableID(m.Date, m.Venue, m.Type, strconv.Itoa(n)))
}
func (a *bmAPI) trackID(m digiMeeting) string {
	return bmID("track", "45"+stableID("bmtrack", m.Venue, m.Type))
}

// bmRace is one race with what the clock makes of it.
type bmRace struct {
	m      digiMeeting
	race   tabRace
	start  time.Time
	jump   time.Time // when the race jumps, a little after the start (20 to 64 seconds)
	now    time.Time
	status string
}

// The jump is a little after the start, the same for the same race.
func (r bmRace) jumped() bool { return !r.now.Before(r.jump.Add(3 * time.Second)) }

// bmStatus is BetMakers' race status. It lags the pre-jump history (NOTES.md): OPEN to the start, CLOSED until the jump is seen, IN_PROGRESS and then
// PAST_POST while the race is run, then TAB's own word for a result (INTERIM, FINAL) or an abandonment.
func bmStatus(tab string, start, jump, now time.Time) string {
	switch tab {
	case "Interim":
		return "INTERIM"
	case "Paying":
		return "FINAL"
	case "Abandoned", "Cancelled":
		return "ABANDONED"
	}
	switch {
	case now.Before(start):
		return "OPEN"
	case now.Before(jump.Add(3 * time.Second)):
		return "CLOSED"
	case now.Before(jump.Add(45 * time.Second)):
		return "IN_PROGRESS"
	}
	return "PAST_POST"
}

func (a *bmAPI) races(m digiMeeting, now time.Time) []bmRace {
	var out []bmRace
	for _, r := range m.Races {
		st, _ := rasTime(r.Start)
		jump := st.Add(time.Duration(20+hash(m.Date, m.Venue, strconv.Itoa(r.Number), "jump")%45) * time.Second)
		out = append(out, bmRace{m: m, race: r, start: st, jump: jump, now: now, status: bmStatus(r.Status, st, jump, now)})
	}
	return out
}

type preStep struct {
	status string
	at     time.Time
}

// steps are the pre-jump steps so far, in order. A thoroughbred or harness race is paraded and goes down before the barrier; every race then has the
// gate steps and the jump (the order and spacing are the production survey's, NOTES.md; the earlier steps are guessed).
func (r bmRace) steps() []preStep {
	var all []preStep
	if r.m.Type != "G" {
		all = append(all, preStep{"PARADING", r.start.Add(-8 * time.Minute)}, preStep{"GOING_DOWN", r.start.Add(-4 * time.Minute)}, preStep{"AT_THE_POST", r.start.Add(-90 * time.Second)})
	}
	all = append(all,
		preStep{"BEHIND_THE_GATE", r.jump.Add(-26 * time.Second)}, preStep{"FIRST_HORSE_IN", r.jump.Add(-25 * time.Second)},
		preStep{"THREE_TO_GO", r.jump.Add(-10 * time.Second)}, preStep{"LAST_HORSE_IN", r.jump.Add(-8 * time.Second)},
		preStep{"RACE_JUMPED", r.jump.Add(3 * time.Second)}, preStep{"RACE_FINISH", r.jump.Add(55 * time.Second)})
	var seen []preStep
	for _, s := range all {
		if !s.at.After(r.now) {
			seen = append(seen, s)
		}
	}
	return seen
}

func (r bmRace) updated() any {
	if r.now.Before(r.start) {
		return bmStamp(r.now.Truncate(time.Minute))
	}
	return bmStamp(r.start.Add(time.Duration(hash(r.m.Date, r.m.Venue, strconv.Itoa(r.race.Number), "upd")%120) * time.Second))
}

func (a *bmAPI) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/betmakers/query" {
		http.NotFound(w, r)
		return
	}
	if len(r.Header.Get("Authorization")) < len("Bearer x") || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		rasErrors(w, http.StatusUnauthorized, "missing or malformed bearer token")
		return
	}
	req, ok := (&rasAPI{}).readRequest(r)
	if !ok {
		rasErrors(w, http.StatusUnprocessableEntity, "the request is not valid JSON")
		return
	}
	str := func(k string) string { s, _ := req.Variables[k].(string); return s }
	srcs := func() []string {
		var out []string
		if l, ok := req.Variables["sources"].([]any); ok {
			for _, s := range l {
				if c := fmt.Sprint(s); bmKnown(c) {
					out = append(out, c)
				}
			}
		}
		return out
	}
	now := a.d.tab.now()
	var data map[string]any
	switch req.Operation {
	case "BmSources":
		var l []any
		for _, s := range bmSources {
			l = append(l, map[string]any{"code": s.Code, "name": s.Name, "isPriceSource": true, "platformType": "PLATFORM_TYPE_UNKNOWN"})
		}
		data = map[string]any{"sources": l}
	case "BmMeetings":
		data = map[string]any{"meetingsDated": a.meetings(str("date"), now)}
	case "BmMeeting":
		data = map[string]any{"meeting": a.meeting(str("id"), now)}
	case "BmRaces":
		data = map[string]any{"races": a.nextToGo(req.Variables, now)}
	case "BmRace":
		data = map[string]any{"race": a.race(str("id"), srcs(), now)}
	case "BmTriggers":
		data = map[string]any{"race": a.triggers(str("id"), srcs(), now)}
	case "BmMeetingTriggers":
		data = map[string]any{"meeting": a.meetingTriggers(str("id"), srcs(), now)}
	default:
		rasErrors(w, http.StatusUnprocessableEntity, fmt.Sprintf("operation %q is not one the sim answers", req.Operation))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data})
}

// track is the track in the fields a question selects: just the name, state and country; with the ID as well (races); or with the abbreviation too (meetings).
func (a *bmAPI) track(m digiMeeting, kind string) map[string]any {
	t := map[string]any{"name": bmTitle(m.Name), "state": m.Location, "country": "AUS"}
	if kind == "id" || kind == "full" {
		t["id"] = a.trackID(m)
	}
	if kind == "full" {
		t["abbreviation"] = ""
	}
	return t
}

func (a *bmAPI) raceHead(r bmRace) map[string]any {
	return map[string]any{"id": a.raceID(r.m, r.race.Number), "number": r.race.Number, "name": bmTitle(r.race.Name), "status": r.status, "startTime": bmStamp(r.start)}
}

func bmMidnightOf(date string) any { return date + "T00:00:00Z" }

func (a *bmAPI) meetingNode(m digiMeeting, now time.Time) map[string]any {
	var races []any
	var first time.Time
	for i, r := range a.races(m, now) {
		if i == 0 || r.start.Before(first) {
			first = r.start
		}
		races = append(races, a.raceHead(r))
	}
	if races == nil {
		races = []any{}
	}
	return map[string]any{
		"id": a.meetingID(m), "type": bmType(m), "date": bmMidnightOf(m.Date), "firstRaceTime": bmStamp(first), "railPosition": "",
		"track": a.track(m, "full"), "races": races,
	}
}

func (a *bmAPI) meetings(date string, now time.Time) []any {
	d, ms := a.day()
	out := []any{}
	if strings.TrimSuffix(date, "T00:00:00Z") != d {
		return out
	}
	for _, m := range ms {
		out = append(out, a.meetingNode(m, now))
	}
	return out
}

func (a *bmAPI) findMeeting(id string) (digiMeeting, bool) {
	_, ms := a.day()
	for _, m := range ms {
		if a.meetingID(m) == id {
			return m, true
		}
	}
	return digiMeeting{}, false
}

func (a *bmAPI) findRace(id string, now time.Time) (bmRace, bool) {
	_, ms := a.day()
	for _, m := range ms {
		for _, r := range a.races(m, now) {
			if a.raceID(m, r.race.Number) == id {
				return r, true
			}
		}
	}
	return bmRace{}, false
}

func (a *bmAPI) meeting(id string, now time.Time) any {
	m, ok := a.findMeeting(id)
	if !ok {
		return nil
	}
	return a.meetingNode(m, now)
}

func (a *bmAPI) meetingBrief(m digiMeeting, kind string) map[string]any {
	return map[string]any{"id": a.meetingID(m), "type": bmType(m), "date": bmMidnightOf(m.Date), "track": a.track(m, kind)}
}

// nextToGo is the races that start between from and to, soonest first, limited (10 if none is asked, 100 at most), by the include and exclude filters.
func (a *bmAPI) nextToGo(vars map[string]any, now time.Time) []any {
	from, _ := rasTime(fmt.Sprint(vars["from"]))
	to, hasTo := rasTime(fmt.Sprint(vars["to"]))
	limit := 10
	if l, ok := vars["limit"].(float64); ok && l >= 1 && l <= 100 {
		limit = int(l)
	}
	filters := func(k string) map[string]map[string]bool { // key -> set of values
		out := map[string]map[string]bool{}
		if l, ok := vars[k].([]any); ok {
			for _, f := range l {
				if m, ok := f.(map[string]any); ok {
					key, val := fmt.Sprint(m["key"]), fmt.Sprint(m["value"])
					if out[key] == nil {
						out[key] = map[string]bool{}
					}
					out[key][val] = true
				}
			}
		}
		return out
	}
	// the same key twice means either one; different keys must all match
	matches := func(f map[string]map[string]bool, m digiMeeting) bool {
		if len(f) == 0 {
			return false
		}
		for key, vals := range f {
			have := map[string]string{"MeetingType": bmType(m), "Country": "AUS"}[key]
			if !vals[have] {
				return false
			}
		}
		return true
	}
	inc, exc := filters("include"), filters("exclude")
	_, ms := a.day()
	var all []bmRace
	for _, m := range ms {
		if len(inc) > 0 && !matches(inc, m) || len(exc) > 0 && matches(exc, m) {
			continue
		}
		for _, r := range a.races(m, now) {
			if r.start.Before(from) || !hasTo || r.start.After(to) {
				continue
			}
			all = append(all, r)
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].start.Before(all[j].start) })
	out := []any{}
	for _, r := range all {
		if len(out) == limit {
			break
		}
		n := a.raceHead(r)
		n["meeting"] = a.meetingBrief(r.m, "id")
		out = append(out, n)
	}
	return out
}

// A source's price for a runner: TAB's fixed price, a little different for each source (made up, the same whenever asked).
func bmPrice(base float64, source string, m digiMeeting, race, runner int) float64 {
	if base <= 0 {
		return 0
	}
	f := 1 + float64(int(hash(source, m.Venue, strconv.Itoa(race), strconv.Itoa(runner))%9)-4)/100
	p := base * f
	return float64(int(p*10+0.5)) / 10
}

func bmScratching(ru tabRunner) string {
	switch ru.Fixed.Status {
	case "Scratched":
		return "SCRATCHED"
	case "LateScratched":
		return "LATESCRATCHING"
	}
	return "STARTER"
}

// bmTrackCondition is TAB's track condition word as BetMakers writes it (GOOD4 is GOOD; none is UNKNOWN_CONDITION).
func bmTrackCondition(s string) string {
	s = strings.ToUpper(strings.TrimRight(s, "0123456789"))
	if s == "" {
		return "UNKNOWN_CONDITION"
	}
	return s
}

func (a *bmAPI) detail(r bmRace) tabDetail {
	det, _ := a.d.detail(r.m, r.race.Number)
	return det
}

func (a *bmAPI) race(id string, sources []string, now time.Time) any {
	r, ok := a.findRace(id, now)
	if !ok {
		return nil
	}
	det := a.detail(r)
	var runners []any
	starters := 0
	for _, ru := range det.Runners {
		sc := bmScratching(ru)
		if sc == "STARTER" {
			starters++
		}
		prices := []any{}
		if sc == "STARTER" {
			for _, s := range sources {
				for _, t := range []struct {
					typ  string
					base float64
				}{{"WIN", ru.Fixed.Win}, {"PLACE", ru.Fixed.Place}} {
					if p := bmPrice(t.base, s, r.m, r.race.Number, ru.Number); p > 0 {
						prices = append(prices, map[string]any{"source": s, "type": t.typ, "price": p, "displayPrice": strconv.FormatFloat(p, 'f', 2, 64), "updated": nil})
					}
				}
			}
		}
		runners = append(runners, map[string]any{
			"tabNo": ru.Number, "name": bmTitle(ru.Name), "barrier": ru.Barrier, "jockey": ru.Rider, "trainer": ru.Trainer, "scratchingType": sc,
			"emergencyIndicator": false, "lateScratchingTime": nil, "prices": prices,
		})
	}
	class := r.race.Class
	if class == "" {
		class = "OPEN"
	}
	return map[string]any{
		"id": a.raceID(r.m, r.race.Number), "number": r.race.Number, "name": bmTitle(r.race.Name), "status": r.status, "startTime": bmStamp(r.start),
		"jumpTime": a.jumpTime(r), "updated": r.updated(), "class": class, "starters": starters,
		"trackCondition": bmTrackCondition(r.m.Track), "weather": strings.ToUpper(r.m.Weather),
		"race_distance": map[string]any{"value": r.race.Distance, "unit": "METERS"},
		"meeting":       a.meetingBrief(r.m, "name"),
		"competitors":   runners,
		"results":       a.results(r, det, sources, false),
	}
}

func (a *bmAPI) jumpTime(r bmRace) any {
	if !r.jumped() {
		return nil
	}
	return bmStamp(r.jump)
}

// resultCreated is when a source's interim result is created: a little before TAB pays (the sim pays 3 minutes after the start).
func (r bmRace) resultCreated() time.Time { return r.start.Add(170 * time.Second) }

// results are the result sets of the sources asked for. With includeInterim, a paid race has its FINAL and its INTERIM (as the real API lists them, the
// final first); without, only the latest.
func (a *bmAPI) results(r bmRace, det tabDetail, sources []string, includeInterim bool) []any {
	out := []any{}
	if r.status != "INTERIM" && r.status != "FINAL" {
		return out
	}
	at := rasStamp(r.resultCreated())
	for _, s := range sources {
		if r.status == "FINAL" {
			out = append(out, a.resultSet(r, det, s, "FINAL", at, includeInterim))
		}
		if r.status == "INTERIM" || includeInterim {
			out = append(out, a.resultSet(r, det, s, "INTERIM", at, includeInterim))
		}
	}
	return out
}

func (a *bmAPI) resultSet(r bmRace, det tabDetail, source, status string, at any, brief bool) map[string]any {
	if brief { // the triggers question: no placings or dividends
		return map[string]any{"source": source, "status": status, "created": at, "updated": at}
	}
	var positions []any
	place := 1
	for _, grp := range det.Results {
		// In a dead heat each runner's number appears at every place the group shares.
		for p := place; p < place+len(grp); p++ {
			for _, n := range grp {
				positions = append(positions, map[string]any{"position": p, "tabNo": n, "margin": 0})
			}
		}
		place += len(grp)
	}
	return map[string]any{"source": source, "status": status, "updated": at, "positions": positions, "dividends": a.dividends(r, det, source, status)}
}

func (a *bmAPI) runner(det tabDetail, n int) (tabRunner, bool) {
	for _, ru := range det.Runners {
		if ru.Number == n {
			return ru, true
		}
	}
	return tabRunner{}, false
}

// dividends are made from TAB's fixed prices, as the DigiAPI fake's are: win and place for the placed runners, and the quinella, exacta and trifecta.
func (a *bmAPI) dividends(r bmRace, det tabDetail, source, status string) []any {
	var first [][]int
	for _, g := range det.Results {
		first = append(first, g)
	}
	if len(first) == 0 || len(first[0]) == 0 {
		return []any{}
	}
	pool := func(kind string) int {
		return 200 + int(hash(source, r.m.Venue, strconv.Itoa(r.race.Number), kind)%2000)
	}
	line := func(typ string, d float64, nums []int, kind string) map[string]any {
		var parts []string
		for _, n := range nums {
			parts = append(parts, strconv.Itoa(n))
		}
		return map[string]any{"type": typ, "dividend": d, "dividendNumbers": nums, "dividendCombinations": strings.Join(parts, ","), "poolSize": pool(kind), "status": status}
	}
	var out []any
	win := first[0][0]
	if ru, ok := a.runner(det, win); ok {
		out = append(out, line("WIN", max(bmPrice(ru.Fixed.Win, source, r.m, r.race.Number, win), 1.01), []int{win}, "win"))
	}
	var placed []int
	for _, g := range first {
		placed = append(placed, g...)
	}
	for i, n := range placed {
		if i == 3 {
			break
		}
		if ru, ok := a.runner(det, n); ok {
			out = append(out, line("PLACE", max(bmPrice(ru.Fixed.Place, source, r.m, r.race.Number, n), 1.01), []int{n}, "place"))
		}
	}
	if len(placed) >= 2 {
		w, p := a.runner(det, placed[0])
		s, q := a.runner(det, placed[1])
		if p && q {
			d := max(float64(int(w.Fixed.Win*s.Fixed.Win*0.7*10+0.5))/10, 1.01)
			out = append(out, line("QUINELLA", d, []int{placed[0], placed[1]}, "quinella"), line("EXACTA", d+float64(hash(source, "exacta")%30)/10, []int{placed[0], placed[1]}, "exacta"))
		}
	}
	if len(placed) >= 3 {
		out = append(out, line("TRIFECTA", 20+float64(hash(source, r.m.Venue, strconv.Itoa(r.race.Number), "tri")%900)/10, []int{placed[0], placed[1], placed[2]}, "trifecta"))
	}
	return out
}

func (a *bmAPI) priceSets(r bmRace, sources []string, withPool bool) []any {
	out := []any{}
	// the market moves until about 3 minutes after the close
	last := r.now
	if r.now.After(r.start.Add(3 * time.Minute)) {
		last = r.start.Add(3 * time.Minute)
	}
	for _, s := range sources {
		for _, typ := range []string{"WIN", "PLACE"} {
			size := 300 + int(hash(s, r.m.Venue, strconv.Itoa(r.race.Number), typ)%700)
			if mins := int(r.start.Sub(r.now) / time.Minute); mins < 60 {
				size += (60 - max(mins, 0)) * 25
			}
			ps := map[string]any{"source": s, "type": typ, "updated": bmStamp(last.Truncate(time.Second)), "suspendedPrice": false} // false everywhere in production (NOTES.md)
			if withPool {
				ps["poolSize"] = size
			}
			out = append(out, ps)
		}
	}
	return out
}

func (a *bmAPI) triggerFields(r bmRace, det tabDetail, sources []string, single bool) map[string]any {
	steps := r.steps()
	hist := []any{}
	status := "UNKNOWN"
	for _, s := range steps {
		hist = append(hist, map[string]any{"status": s.status, "timestamp": bmStamp(s.at)})
		status = s.status
	}
	var comps []any
	for _, ru := range det.Runners {
		c := map[string]any{"tabNo": ru.Number, "scratchingType": bmScratching(ru)}
		if single { // the one race's question also selects each runner's name and emergency flag, and the pools
			c["name"] = bmTitle(ru.Name)
			c["emergencyIndicator"] = false
		}
		comps = append(comps, c)
	}
	n := map[string]any{
		"id": a.raceID(r.m, r.race.Number), "number": r.race.Number, "name": bmTitle(r.race.Name), "status": r.status, "startTime": bmStamp(r.start),
		"jumpTime": a.jumpTime(r), "preJumpStatus": status, "preJumpStatusHistory": hist, "predictJumpTime": "",
		"competitors": comps, "results": a.results(r, det, sources, true), "priceSets": a.priceSets(r, sources, single),
	}
	return n
}

func (a *bmAPI) triggers(id string, sources []string, now time.Time) any {
	r, ok := a.findRace(id, now)
	if !ok {
		return nil
	}
	det := a.detail(r)
	n := a.triggerFields(r, det, sources, true)
	n["updated"] = r.updated()
	n["meeting"] = a.meetingBrief(r.m, "name")
	return n
}

func (a *bmAPI) meetingTriggers(id string, sources []string, now time.Time) any {
	m, ok := a.findMeeting(id)
	if !ok {
		return nil
	}
	var races []any
	for _, r := range a.races(m, now) {
		n := a.triggerFields(r, a.detail(r), sources, false)
		delete(n, "updated")
		races = append(races, n)
	}
	return map[string]any{"id": a.meetingID(m), "type": bmType(m), "date": bmMidnightOf(m.Date), "track": a.track(m, "name"), "races": races}
}
