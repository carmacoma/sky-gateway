package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// tabAPI stands in for the TAB racing API. It replays a recording of the real API's responses (the folder the graphics server writes in live
// mode) at the same paths, so the gateway and the server run their real code against it. It is the old server/fakeapi, now one fake among
// several, with the clock, the failure switches and the timeline coming from the world.
//
// Before serving a response it rewrites the links in it to point back at itself, shifts every timestamp so the earliest race still to run
// starts five minutes from the world's now (unless SIM_SHIFT=false), and applies the race status changes the timeline has made. A race with no
// recording gets a made-up field built from a real one (marked _fake) unless SIM_GENERATE=false. With no recording at all it serves the
// checked-in fixtures.
//
// Events: race-status (params meeting R/RKE, race 2, status Closed) and scratch (params meeting, race, runner, and status Scratched or
// LateScratched, the default, or auto): the runner appears in the meetings list's scratchings and is flagged in the race detail. With auto the
// status follows the cutoff rule below, from the world's clock and the meeting's state.

const (
	realHost = "https://api.beta.tab.com.au"
	apiPath  = "/v1/tab-info-service/racing/dates"
)

var (
	racePath = regexp.MustCompile(`/meetings/([A-Za-z])/([^/]+)/races/(\d+)$`)
	// anyRace also matches the odd race names the API uses for overseas fixed-odds races, such as ".../races/NAVAN%20R04%2007%2F10".
	anyRace     = regexp.MustCompile(`/meetings/([A-Za-z])/([^/]+)/races/([^/]+)$`)
	raceNumber  = regexp.MustCompile(`(?i)\bR(\d+)\b|(\d+)$`)
	timeString  = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d`)
	errNotFound = []byte(`{"error":"not in the recording"}`)
)

type tabAPI struct {
	now      func() time.Time
	base     string // what links in responses are rewritten to
	shift    time.Duration
	scale    float64   // SIM_WINDOW (window.go): the factor the day is squeezed by about pivot, after the shift (0 or 1: not squeezed)
	pivot    time.Time // where the squeezed day starts
	generate bool

	origins map[string]bool   // scheme://host of every recorded URL, all rewritten to base
	byKey   map[string][]byte // canonical path and query -> response
	byPath  map[string][]byte // path alone, when the query differs
	source  string
	count   int

	mu          sync.Mutex
	status      map[string]string              // "R/RKE/2" -> status
	scratch     map[string]map[int]string      // "R/RKE/2" -> runner number -> Scratched or LateScratched
	names       map[string]map[int]string      // "R/RKE/2" -> runner number -> name, for the scratchings the timeline makes
	template    []byte                         // a real race detail to build made-up ones from
	fromDate    string                         // the latest day in the recording, which the day shift presents as today
	replay      bool                           // play the recorded day out as if it were live: statuses follow the clock (see applyReplay)
	madeCache   map[string][]byte              // made-up races by path
	detailCache map[string]detailRunnersCache  // race detail path -> its runners
	tote        map[string]map[int]toteLine    // race detail path -> runner number -> tote win prices by time, from every crawl given (see tote.go)
	place       map[string]map[int][]placeSnap // race detail path -> runner number -> place prices as each crawl saw them (see place.go)
	approx      map[string][]approxSnap        // pool approximates path -> the pool as each crawl saw it (see place.go)
}

// presentDay is SIM_DAY: the date the simulator presents as today when it is set and the recording has that day (see latestMeetingsPath).
var presentDay string

func newTab(now func() time.Time, base, dataDir, fixturesDir string, generate, shift, replay bool) *tabAPI {
	s := &tabAPI{replay: replay, now: now, base: strings.TrimRight(base, "/"), generate: generate, origins: map[string]bool{realHost: true}, byKey: map[string][]byte{}, byPath: map[string][]byte{}, status: map[string]string{}, scratch: map[string]map[int]string{}, names: map[string]map[int]string{}}
	s.load(dataDir, fixturesDir)
	if shift {
		s.shift = s.computeShift()
	}
	if m := datesPath.FindStringSubmatch(latestPath(s)); m != nil {
		s.fromDate = m[1]
	}
	return s
}

func latestPath(s *tabAPI) string { p, _ := s.latestMeetingsPath(); return p }

var sydney = func() *time.Location {
	if l, err := time.LoadLocation("Australia/Sydney"); err == nil {
		return l
	}
	return time.FixedZone("AEST", 10*3600)
}()

// today is the world's date in Sydney. When the recording is older (it always is, apart from the day it was made), the day shift presents its
// latest day as today: the dates in paths and answers move to today, as the timestamps already do, so a caller that only asks for dates near
// today (the gateway's readers do) works the same as it would on a real race day.
func (s *tabAPI) today() string { return s.now().In(sydney).Format("2006-01-02") }

func (s *tabAPI) dayShifted() bool {
	return s.shift != 0 && s.fromDate != "" && s.today() != s.fromDate
}

// dayOffset is how many days the recorded day is moved to be today (0 when it is not).
func (s *tabAPI) dayOffset() int {
	if !s.dayShifted() {
		return 0
	}
	from, err1 := time.Parse("2006-01-02", s.fromDate)
	to, err2 := time.Parse("2006-01-02", s.today())
	if err1 != nil || err2 != nil {
		return 0
	}
	return int(to.Sub(from).Hours() / 24)
}

var (
	datesInPath = regexp.MustCompile(`/dates/\d{4}-\d\d-\d\d`)
	plainDate   = regexp.MustCompile(`^\d{4}-\d\d-\d\d$`)
)

func addDays(date string, days int) string {
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return date
	}
	return t.AddDate(0, 0, days).Format("2006-01-02")
}

// shiftDates moves every plain date ("2026-10-07") and every /dates/<date> in a link by days. Timestamps are not touched: shiftTimes moves those.
func shiftDates(v any, days int) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = shiftDates(e, days)
		}
	case []any:
		for i, e := range x {
			x[i] = shiftDates(e, days)
		}
	case string:
		if plainDate.MatchString(x) {
			return addDays(x, days)
		}
		if strings.Contains(x, "/dates/") {
			return datesInPath.ReplaceAllStringFunc(x, func(m string) string { return "/dates/" + addDays(m[len("/dates/"):], days) })
		}
	}
	return v
}

func key(path, rawQuery string) string { return canonicalParts(strings.TrimRight(path, "/"), rawQuery) }

func (s *tabAPI) Name() string          { return "tab" }
func (s *tabAPI) Match(p string) bool   { return strings.HasPrefix(p, "/v1/") }
func (s *tabAPI) Handler() http.Handler { return http.HandlerFunc(s.serve) }
func (s *tabAPI) Empty() string         { return `{"meetings":[]}` }

func (s *tabAPI) Info() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]any{"built": true, "source": s.source, "responses": s.count, "shift": s.shift.String(), "recordedDay": s.fromDate, "today": s.today(), "dayShifted": s.dayShifted(), "generate": s.generate, "statusChanges": s.status, "scratchings": s.scratch}
}

func (s *tabAPI) Reset() {
	s.mu.Lock()
	s.status = map[string]string{}
	s.scratch = map[string]map[int]string{}
	s.names = map[string]map[int]string{}
	s.mu.Unlock()
}

// Apply: race-status changes a race's raceStatus in the meetings list and the race detail.
func (s *tabAPI) Apply(e Event) error {
	switch e.Kind {
	case "race-status":
		meeting, race, status := e.Params["meeting"], e.Params["race"], e.Params["status"]
		if strings.Count(meeting, "/") != 1 || race == "" || status == "" {
			return fmt.Errorf("race-status needs params meeting (R/RKE), race and status")
		}
		s.mu.Lock()
		s.status[meeting+"/"+race] = status
		s.mu.Unlock()
		return nil
	case "scratch":
		meeting, race := e.Params["meeting"], e.Params["race"]
		runner, err := strconv.Atoi(e.Params["runner"])
		status := e.Params["status"]
		if status == "" {
			status = "LateScratched"
		}
		if strings.Count(meeting, "/") != 1 || race == "" || err != nil || (status != "Scratched" && status != "LateScratched" && status != "auto") {
			return fmt.Errorf("scratch needs params meeting (R/RKE), race, runner and optionally status (Scratched, LateScratched or auto, default LateScratched)")
		}
		if status == "auto" {
			status = s.scratchStatusNow(meeting)
		}
		k := meeting + "/" + race
		name := s.runnerName(meeting, race, runner)
		s.mu.Lock()
		if s.scratch[k] == nil {
			s.scratch[k], s.names[k] = map[int]string{}, map[int]string{}
		}
		s.scratch[k][runner], s.names[k][runner] = status, name
		s.mu.Unlock()
		return nil
	}
	return &unsupported{api: "tab", kind: e.Kind}
}

// lateCutoff is the time of day (Sydney clock) from which TAB calls a scratching late, for the thoroughbred meetings of a state. Brendan's rule:
// 08:00 AEDT in NSW, QLD and VIC (the 2026-10-25 crawls show scratchings still plain "Scratched" at 07:56 and first late ones after 12:00 in
// those states) and 08:00 AWST in WA, which is 11:00 AEDT (the crawls show WA scratchings plain at 10:47). The cutoffs of other states and of harness and greyhound meetings are not known yet, so those are never given one and auto
// treats them as late, like the default does.
var lateCutoff = map[string]time.Duration{"NSW": 8 * time.Hour, "QLD": 8 * time.Hour, "VIC": 8 * time.Hour, "WA": 11 * time.Hour}

// scratchStatusNow is the status a scratching made now gets for a meeting ("R/RKE"): Scratched before the state's cutoff, LateScratched from it.
func (s *tabAPI) scratchStatusNow(meeting string) string {
	kind, venue, _ := strings.Cut(meeting, "/")
	var list struct {
		Meetings []struct {
			Location string `json:"location"`
			Type     string `json:"raceType"`
			Venue    string `json:"venueMnemonic"`
		} `json:"meetings"`
	}
	if json.Unmarshal(s.latestMeetings(), &list) != nil {
		return "LateScratched"
	}
	for _, m := range list.Meetings {
		if m.Venue != venue || m.Type != kind {
			continue
		}
		cut, ok := lateCutoff[m.Location]
		if !ok || kind != "R" {
			return "LateScratched"
		}
		now := s.now().In(sydney)
		if now.Sub(time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, sydney)) < cut {
			return "Scratched"
		}
		return "LateScratched"
	}
	return "LateScratched"
}

// tabSilk is TAB's own silk picture for a runner, <root>/silk/<name>: a PNG, which the gateway's /silks/tab fetches for the runners Sky's host has none for.
var tabSilk = regexp.MustCompile(`^/v1/tab-info-service/racing/silk/([^/]+)$`)

func (s *tabAPI) serve(w http.ResponseWriter, r *http.Request) {
	if m := tabSilk.FindStringSubmatch(r.URL.EscapedPath()); m != nil {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(silkPNG(hash(m[1], "tabsilk")))
		return
	}
	out, code := s.respond(r.URL.EscapedPath(), r.URL.RawQuery)
	switch code {
	case http.StatusNotFound:
		slog.Info("not found", "status", http.StatusNotFound, "path", r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		w.Write(errNotFound)
	case http.StatusOK:
		w.Header().Set("Content-Type", "application/json")
		// The gateway tells the graphics server the data came from a stand-in by a host that is not tab.com.au; nothing more is needed here.
		w.Write(out)
	default:
		slog.Warn("error response", "status", code, "path", r.URL.RequestURI(), "body", string(out))
		http.Error(w, string(out), code)
	}
}

// respond is what the fake answers for a path and query: the recording's answer for it with the day, time, replay, event and link changes made.
// The Sky fakes use it too, so what they show agrees with TAB's.
func (s *tabAPI) respond(escapedPath, rawQuery string) ([]byte, int) {
	path := escapedPath
	if days := s.dayOffset(); days != 0 {
		path = datesInPath.ReplaceAllStringFunc(path, func(m string) string { return "/dates/" + addDays(m[len("/dates/"):], -days) }) // ask the recording for the day it has
	}
	body, ok := s.byKey[key(path, rawQuery)]
	if !ok {
		body, ok = s.byPath[strings.TrimRight(path, "/")]
	}
	if !ok && s.generate { // the futures markets, made up when the recording has none (futures.go): before made, whose pattern matches their paths too
		if out, ok := s.futures(path, s.now()); ok {
			return out, http.StatusOK
		}
	}
	if !ok && s.generate {
		body, ok = s.made(path)
	}
	if !ok {
		if out, ok := s.raceForm(path); ok { // not processed: it has no times, statuses or links
			return out, http.StatusOK
		}
		return nil, http.StatusNotFound
	}
	out, err := s.process(body, path)
	if err != nil {
		return []byte(err.Error()), http.StatusInternalServerError
	}
	return out, http.StatusOK
}

func (s *tabAPI) add(path, rawQuery string, body []byte) {
	s.byKey[key(path, rawQuery)] = body
	if _, ok := s.byPath[strings.TrimRight(path, "/")]; !ok {
		s.byPath[strings.TrimRight(path, "/")] = body
	}
}

// load reads the recording, then fills the gaps from the checked-in fixtures.
func (s *tabAPI) load(dataDir, fixturesDir string) {
	entries, err := readRecording(dataDir)
	if err != nil {
		slog.Warn("reading the recording", "err", err)
	}
	for _, e := range entries {
		path, query := splitURL(e.URL)
		path = strings.TrimPrefix(path, "/tab") // a crawl made through the gateway has /tab/v1/... paths
		if p := strings.TrimRight(path, "/"); p == apiPath && !todayIs(e.Body, presentDay) && s.byKey[key(path, query)] != nil {
			continue // the dates list of a later day's crawl would make that day today: keep the one from the presented day
		}
		s.add(path, query, e.Body)
		if racePath.MatchString(path) {
			s.addTote(path, e.Body, e.SavedAt)
			s.addPlace(path, e.Body, e.SavedAt)
		} else if strings.HasSuffix(path, "/approximates") {
			s.addApprox(path, e.Body, e.SavedAt)
		}
		if i := strings.Index(e.URL, "://"); i >= 0 {
			rest := e.URL[i+3:]
			tail := ""
			if j := strings.IndexByte(rest, '/'); j >= 0 {
				rest, tail = rest[:j], rest[j:]
			}
			origin := e.URL[:i+3] + rest
			if strings.HasPrefix(tail, "/tab/v1/") {
				origin += "/tab" // a crawl made through the gateway: its links read http://gateway/tab/v1/...
			}
			s.origins[origin] = true
		}
	}
	s.count = len(entries)
	s.source = "recording in " + dataDir
	if len(entries) == 0 {
		s.source = "checked-in fixtures only (no recording in " + dataDir + ")"
	}
	// Fixtures fill whatever the recording doesn't have.
	var dates struct {
		Dates []struct {
			MeetingDate string `json:"meetingDate"`
			DateName    string `json:"dateName"`
		} `json:"dates"`
	}
	datesBody, derr := os.ReadFile(filepath.Join(fixturesDir, "dates.json"))
	if derr == nil && json.Unmarshal(datesBody, &dates) == nil {
		for _, d := range dates.Dates {
			if d.DateName != "today" {
				continue
			}
			add := func(path string, body []byte) {
				if _, ok := s.byKey[key(path, "jurisdiction=NSW")]; !ok {
					s.add(path, "jurisdiction=NSW", body)
					s.count++
				}
			}
			add(apiPath, datesBody)
			if b, err := os.ReadFile(filepath.Join(fixturesDir, "today-meetings.json")); err == nil {
				add(apiPath+"/"+d.MeetingDate+"/meetings", b)
			}
			if b, err := os.ReadFile(filepath.Join(fixturesDir, "races", "R-RKE-1.json")); err == nil {
				add(apiPath+"/"+d.MeetingDate+"/meetings/R/RKE/races/1", b)
			}
		}
	}
	for path, b := range s.byPath {
		if racePath.MatchString(path) && bytes.Contains(b, []byte(`"runners"`)) {
			s.template = b
			break
		}
	}
}

func splitURL(raw string) (path, query string) {
	i := strings.IndexByte(raw, '?')
	rest := raw
	if i >= 0 {
		rest, query = raw[:i], raw[i+1:]
	}
	if j := strings.Index(rest, "://"); j >= 0 {
		rest = rest[j+3:]
		if k := strings.IndexByte(rest, '/'); k >= 0 {
			rest = rest[k:]
		} else {
			rest = "/"
		}
	}
	return rest, query
}

// latestMeetings is the meetings list for the latest date in the recording.
func (s *tabAPI) latestMeetings() []byte {
	_, b := s.latestMeetingsPath()
	return b
}

// latestMeetingsPath is the meetings list of the day the simulator presents: the day in the recording with the most race details under a venue
// code (ties: the later day). A crawl also holds the days to come, which have meetings lists (mostly fixed-odds only, with no venue codes) and
// few or no race details; the real race day in it is the one the simulator wants. With no day that has races, the latest day there is.
//
// presentDay (SIM_DAY, a date) names the day outright. It is for a recording of two days that both have races (crawls of one day and of the next): which
// one has more details is not a stable way to choose, and the day the replay plays out is the one with the most crawls.
func (s *tabAPI) latestMeetingsPath() (string, []byte) {
	if presentDay != "" {
		if p := apiPath + "/" + presentDay + "/meetings"; s.byPath[p] != nil {
			return p, s.byPath[p]
		}
	}
	races := map[string]int{}
	for path := range s.byPath {
		if i := strings.Index(path, "/meetings/"); i > 0 && racePath.MatchString(path) {
			races[path[:i]+"/meetings"]++
		}
	}
	best, bestAny := "", ""
	for path := range s.byPath {
		if !strings.HasSuffix(path, "/meetings") {
			continue
		}
		if path > bestAny {
			bestAny = path
		}
		if n := races[path]; n > 0 && (best == "" || n > races[best] || (n == races[best] && path > best)) {
			best = path
		}
	}
	if best == "" {
		best = bestAny
	}
	return best, s.byPath[best]
}

// computeShift is how far to move every timestamp so the earliest race still
// to run starts five minutes from now. A recording whose races are still ahead
// keeps its real times.
func (s *tabAPI) computeShift() time.Duration {
	var earliest time.Time
	for _, t := range s.startTimes() {
		if earliest.IsZero() || t.Before(earliest) {
			earliest = t
		}
	}
	if earliest.IsZero() || !earliest.Before(s.now()) {
		return 0
	}
	return s.now().Add(5 * time.Minute).Sub(earliest)
}

// startTimes are the recorded start times of the latest day's races that the day shift looks at: the ones still to run, or all of them when replaying
// (a finished day moves too).
func (s *tabAPI) startTimes() []time.Time {
	body := s.latestMeetings()
	if body == nil {
		return nil
	}
	var m struct {
		Meetings []struct {
			Races []struct {
				StartTime string `json:"raceStartTime"`
				Status    string `json:"raceStatus"`
			} `json:"races"`
		} `json:"meetings"`
	}
	if json.Unmarshal(body, &m) != nil {
		return nil
	}
	var out []time.Time
	for _, mt := range m.Meetings {
		for _, r := range mt.Races {
			t, err := time.Parse(time.RFC3339, r.StartTime)
			if err != nil || (r.Status != "Normal" && !s.replay) {
				continue
			}
			out = append(out, t)
		}
	}
	return out
}

// made builds a race detail for a race the recording lacks, from a real one.
func (s *tabAPI) made(path string) ([]byte, bool) {
	m := anyRace.FindStringSubmatch(path)
	if m == nil || s.template == nil {
		return nil, false
	}
	s.mu.Lock()
	cached, ok := s.madeCache[path]
	s.mu.Unlock()
	if ok {
		return cached, true
	}
	var d map[string]any
	if json.Unmarshal(s.template, &d) != nil {
		return nil, false
	}
	venue, err := url.PathUnescape(m[2])
	if err != nil {
		venue = m[2]
	}
	name, err := url.PathUnescape(m[3])
	if err != nil {
		name = m[3]
	}
	n := 1
	if nm := raceNumber.FindStringSubmatch(name); nm != nil {
		n, _ = strconv.Atoi(nm[1] + nm[2])
	}
	d["raceNumber"] = n
	d["raceName"] = fmt.Sprintf("Made-up race %d", n)
	d["results"] = []any{}
	d["_fake"] = true
	if runners, ok := d["runners"].([]any); ok {
		for _, x := range runners {
			if r, ok := x.(map[string]any); ok {
				r["runnerName"] = fmt.Sprintf("%s R%d #%v", strings.ToUpper(venue), n, r["runnerNumber"])
				// A made-up race has no scratchings of its own: the template's belong to the real race it was copied from.
				for _, field := range []string{"fixedOdds", "parimutuel"} {
					if o, _ := r[field].(map[string]any); o != nil {
						o["bettingStatus"] = "Open"
					}
				}
			}
		}
	}
	b, err := json.Marshal(d)
	if err == nil {
		s.mu.Lock()
		if s.madeCache == nil {
			s.madeCache = map[string][]byte{}
		}
		s.madeCache[path] = b // a made-up race is the same every time, and the day's card asks for hundreds
		s.mu.Unlock()
	}
	return b, err == nil
}

// process applies the time shift and any status changes, and points links at us.
func (s *tabAPI) process(body []byte, path string) ([]byte, error) {
	s.mu.Lock()
	overrides := make(map[string]string, len(s.status))
	for k, v := range s.status {
		overrides[k] = v
	}
	scratches := make(map[string]map[int]string, len(s.scratch))
	for k, v := range s.scratch {
		scratches[k] = v
	}
	names := s.names
	s.mu.Unlock()
	tm := s.timeMap()
	if tm.zero() && !s.replay && len(overrides) == 0 && len(scratches) == 0 {
		return s.rewriteLinks(body), nil
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber() // keep numbers exactly as the API wrote them
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if !tm.zero() {
		v = shiftTimes(v, tm)
	}
	if days := s.dayOffset(); days != 0 {
		v = shiftDates(v, days)
	}
	if s.replay {
		applyReplay(v, s.now())
		if top, _ := v.(map[string]any); top != nil && s.tote[path] != nil {
			replayTote(top, s.now(), s.tote[path], tm)
		}
		if top, _ := v.(map[string]any); top != nil {
			if p := s.place[path]; p != nil {
				replayPlace(top, s.now(), p, tm)
			}
			if a := s.approx[path]; a != nil {
				replayApprox(top, s.now(), a, tm)
			}
		}
	}
	if len(overrides) > 0 {
		applyStatus(v, path, overrides)
	}
	if len(scratches) > 0 {
		applyScratchings(v, path, scratches, names)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return s.rewriteLinks(buf.Bytes()), nil
}

// rewriteLinks points every link at the fake API instead of the host it was recorded from.
func (s *tabAPI) rewriteLinks(b []byte) []byte {
	for o := range s.origins {
		b = bytes.ReplaceAll(b, []byte(o), []byte(s.base))
	}
	return b
}

// applyStatus sets raceStatus on a meetings list, or on a race detail.
func applyStatus(v any, path string, overrides map[string]string) {
	top, _ := v.(map[string]any)
	if top == nil {
		return
	}
	if ms, ok := top["meetings"].([]any); ok {
		for _, x := range ms {
			mt, _ := x.(map[string]any)
			if mt == nil {
				continue
			}
			prefix := fmt.Sprintf("%v/%v/", mt["raceType"], mt["venueMnemonic"])
			races, _ := mt["races"].([]any)
			for _, y := range races {
				if r, _ := y.(map[string]any); r != nil {
					if st, ok := overrides[prefix+fmt.Sprint(r["raceNumber"])]; ok {
						r["raceStatus"] = st
					}
				}
			}
		}
		return
	}
	if m := racePath.FindStringSubmatch(path); m != nil {
		if st, ok := overrides[m[1]+"/"+m[2]+"/"+m[3]]; ok {
			top["raceStatus"] = st
		}
	}
}

// shiftTimes moves every timestamp string in the response by the time map.
func shiftTimes(v any, d timeMap) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = shiftTimes(e, d)
		}
	case []any:
		for i, e := range x {
			x[i] = shiftTimes(e, d)
		}
	case string:
		if timeString.MatchString(x) {
			if t, err := time.Parse(time.RFC3339Nano, x); err == nil {
				layout := time.RFC3339
				if strings.Contains(x, ".") {
					layout = "2006-01-02T15:04:05.000Z07:00"
				}
				return d.at(t).UTC().Format(layout)
			}
		}
	}
	return v
}

// applyScratchings adds the scratchings the timeline made to a meetings list (each race's scratchings) or to a race detail (the runner's
// bettingStatus), the two places the real API shows them.
func applyScratchings(v any, path string, scratches map[string]map[int]string, names map[string]map[int]string) {
	top, _ := v.(map[string]any)
	if top == nil {
		return
	}
	if ms, ok := top["meetings"].([]any); ok {
		for _, x := range ms {
			mt, _ := x.(map[string]any)
			if mt == nil {
				continue
			}
			prefix := fmt.Sprintf("%v/%v/", mt["raceType"], mt["venueMnemonic"])
			races, _ := mt["races"].([]any)
			for _, y := range races {
				r, _ := y.(map[string]any)
				if r == nil {
					continue
				}
				added, ok := scratches[prefix+fmt.Sprint(r["raceNumber"])]
				if !ok {
					continue
				}
				list, _ := r["scratchings"].([]any)
				have := map[string]bool{}
				for _, e := range list {
					if m, _ := e.(map[string]any); m != nil {
						have[fmt.Sprint(m["runnerNumber"])] = true
					}
				}
				for _, n := range sortedKeys(added) {
					if !have[strconv.Itoa(n)] {
						list = append(list, map[string]any{"runnerNumber": n, "runnerName": scratchName(names[prefix+fmt.Sprint(r["raceNumber"])], n), "bettingStatus": added[n]})
					}
				}
				r["scratchings"] = list
			}
		}
		return
	}
	m := racePath.FindStringSubmatch(path)
	if m == nil {
		return
	}
	added, ok := scratches[m[1]+"/"+m[2]+"/"+m[3]]
	if !ok {
		return
	}
	runners, _ := top["runners"].([]any)
	for _, x := range runners {
		r, _ := x.(map[string]any)
		if r == nil {
			continue
		}
		n, err := strconv.Atoi(fmt.Sprint(r["runnerNumber"]))
		if err != nil || added[n] == "" {
			continue
		}
		for _, field := range []string{"fixedOdds", "parimutuel"} {
			if o, _ := r[field].(map[string]any); o != nil {
				// In the real race detail a scratched runner's fixed-odds status is LateScratched whether or not the meeting list calls the scratching late: it is the
				// market's status (scratched after it opened), not the official classification, which only the meetings list carries (2026-10-25 crawl: 365 of 373 scratchings).
				o["bettingStatus"] = "LateScratched"
			}
		}
	}
}

func sortedKeys(m map[int]string) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

// card is the day's racing as the other fakes see it: the latest meetings list, each race's runners and who is scratched, with the
// scratchings the timeline has made. The tips feed is made from it, so a scratching in TAB shows in the tips.
type cardRace struct {
	Number    int
	Runners   []int
	Scratched map[int]bool
}
type cardMeeting struct {
	Type, Venue, Name, Location string
	Races                       []cardRace
}
type card struct {
	Date     string
	Meetings []cardMeeting
}

var datesPath = regexp.MustCompile(`/dates/(\d{4}-\d\d-\d\d)/meetings$`)

func (s *tabAPI) card() card {
	path, body := s.latestMeetingsPath()
	var out card
	if body == nil {
		return out
	}
	if m := datesPath.FindStringSubmatch(path); m != nil {
		out.Date = m[1]
		if s.dayShifted() {
			out.Date = s.today()
		}
	}
	var list struct {
		Meetings []struct {
			Name     string `json:"meetingName"`
			Location string `json:"location"`
			Type     string `json:"raceType"`
			Venue    string `json:"venueMnemonic"`
			Races    []struct {
				Number      int `json:"raceNumber"`
				Scratchings []struct {
					Runner int `json:"runnerNumber"`
				} `json:"scratchings"`
			} `json:"races"`
		} `json:"meetings"`
	}
	if json.Unmarshal(body, &list) != nil {
		return out
	}
	s.mu.Lock()
	scratches := make(map[string]map[int]string, len(s.scratch))
	for k, v := range s.scratch {
		scratches[k] = v
	}
	s.mu.Unlock()
	for _, m := range list.Meetings {
		if m.Venue == "" || m.Type == "" {
			continue // a meeting with no venue code (overseas fixed odds) has no tips
		}
		cm := cardMeeting{Type: m.Type, Venue: m.Venue, Name: m.Name, Location: m.Location}
		for _, r := range m.Races {
			cr := cardRace{Number: r.Number, Scratched: map[int]bool{}}
			for _, sc := range r.Scratchings {
				cr.Scratched[sc.Runner] = true
			}
			for n := range scratches[m.Type+"/"+m.Venue+"/"+strconv.Itoa(r.Number)] {
				cr.Scratched[n] = true
			}
			detailPath := strings.TrimSuffix(path, "/meetings") + "/meetings/" + m.Type + "/" + m.Venue + "/races/" + strconv.Itoa(r.Number)
			nums, flagged := s.detailRunners(detailPath)
			cr.Runners = nums
			for _, n := range flagged {
				cr.Scratched[n] = true
			}
			cm.Races = append(cm.Races, cr)
		}
		out.Meetings = append(out.Meetings, cm)
	}
	return out
}

func scratchName(names map[int]string, n int) string {
	if names[n] != "" {
		return names[n]
	}
	return fmt.Sprintf("SIM RUNNER %d", n)
}

// runnerName is the runner's name in the race's detail, when the recording (or a made-up race) has it.
func (s *tabAPI) runnerName(meeting, race string, runner int) string {
	path, _ := s.latestMeetingsPath()
	if path == "" {
		return ""
	}
	detailPath := strings.TrimSuffix(path, "/meetings") + "/meetings/" + meeting + "/races/" + race
	detail, ok := s.byPath[detailPath]
	if !ok && s.generate {
		detail, ok = s.made(detailPath)
	}
	if !ok {
		return ""
	}
	var d struct {
		Runners []struct {
			Number int    `json:"runnerNumber"`
			Name   string `json:"runnerName"`
		} `json:"runners"`
	}
	if json.Unmarshal(detail, &d) != nil {
		return ""
	}
	for _, r := range d.Runners {
		if r.Number == runner {
			return r.Name
		}
	}
	return ""
}

// detailRunners is a race detail's runner numbers and those it flags as scratched. The answer is kept: the recording does not change, and the
// day's card asks for hundreds of races.
func (s *tabAPI) detailRunners(detailPath string) (nums, flagged []int) {
	s.mu.Lock()
	c, ok := s.detailCache[detailPath]
	s.mu.Unlock()
	if ok {
		return c.nums, c.flagged
	}
	detail, ok := s.byPath[detailPath]
	if !ok && s.generate {
		detail, ok = s.made(detailPath)
	}
	if ok {
		var d struct {
			Runners []struct {
				Number int `json:"runnerNumber"`
				Fixed  struct {
					Status string `json:"bettingStatus"`
				} `json:"fixedOdds"`
			} `json:"runners"`
		}
		if json.Unmarshal(detail, &d) == nil {
			for _, ru := range d.Runners {
				nums = append(nums, ru.Number)
				if strings.Contains(ru.Fixed.Status, "Scratched") {
					flagged = append(flagged, ru.Number)
				}
			}
		}
	}
	s.mu.Lock()
	if s.detailCache == nil {
		s.detailCache = map[string]detailRunnersCache{}
	}
	s.detailCache[detailPath] = detailRunnersCache{nums, flagged}
	s.mu.Unlock()
	return nums, flagged
}

type detailRunnersCache struct{ nums, flagged []int }

// applyReplay plays a recorded day out as if it were live. A race before its start time is Normal, with no result; for the three minutes after
// it is Closed; after that it has its result and is Paying (an abandoned race stays so). The times are the shifted ones, so a finished day,
// moved to start five minutes from now, runs through the hours of racing it had. A race-status event still wins over this.
func applyReplay(v any, now time.Time) {
	top, _ := v.(map[string]any)
	if top == nil {
		return
	}
	if ms, ok := top["meetings"].([]any); ok {
		for _, x := range ms {
			if mt, _ := x.(map[string]any); mt != nil {
				races, _ := mt["races"].([]any)
				for _, y := range races {
					replayRace(y, now)
				}
			}
		}
		return
	}
	if _, ok := top["runners"]; ok {
		replayRace(top, now)
	}
}

func replayRace(v any, now time.Time) {
	r, _ := v.(map[string]any)
	if r == nil {
		return
	}
	start, err := time.Parse(time.RFC3339, fmt.Sprint(r["raceStartTime"]))
	if err != nil {
		return
	}
	orig := fmt.Sprint(r["raceStatus"])
	if orig == "Abandoned" || orig == "Cancelled" {
		return
	}
	switch {
	case now.Before(start):
		r["raceStatus"] = "Normal"
		r["results"] = []any{}
	case now.Before(start.Add(3 * time.Minute)):
		r["raceStatus"] = "Closed"
		r["results"] = []any{}
	default:
		r["raceStatus"] = "Paying"
	}
	replayPrices(r, now)
}

// replayPrices puts each runner's fixed win price back to what it was at now, from the runner's own price history (returnHistory, with the time
// of each price): the price is the latest one at or before now, and the history and the flucs lose what came after, so a recorded race opens at
// its early prices and drifts to the ones it jumped at. A runner with no history, or none yet by now, keeps the recorded price.
// (2026-10-25 crawls: 60% of runners in open races changed price in four hours, 66% in the last quarter hour before the jump.)
func replayPrices(race map[string]any, now time.Time) {
	runners, _ := race["runners"].([]any)
	for _, x := range runners {
		r, _ := x.(map[string]any)
		fo, _ := r["fixedOdds"].(map[string]any)
		if fo == nil {
			continue
		}
		hist, _ := fo["returnHistory"].([]any)
		var best map[string]any
		var bestAt time.Time
		kept := make([]any, 0, len(hist))
		for _, h := range hist {
			e, _ := h.(map[string]any)
			at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(e["returnWinTime"]))
			if e == nil || err != nil || at.After(now) {
				continue
			}
			kept = append(kept, h)
			if best == nil || at.After(bestAt) {
				best, bestAt = e, at
			}
		}
		if best == nil {
			continue
		}
		fo["returnWin"], fo["returnWinTime"] = best["returnWin"], best["returnWinTime"]
		fo["returnHistory"] = kept
		if flucs, ok := fo["flucs"].([]any); ok {
			f := []any{}
			for _, h := range flucs {
				if e, _ := h.(map[string]any); e != nil {
					if at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(e["returnWinTime"])); err == nil && !at.After(now) {
						f = append(f, h)
					}
				}
			}
			fo["flucs"] = f
		}
	}
}

// todayIs is whether a dates list names day as today. With no day asked for, every list is.
func todayIs(body []byte, day string) bool {
	if day == "" {
		return true
	}
	var d struct {
		Dates []struct {
			MeetingDate string `json:"meetingDate"`
			DateName    string `json:"dateName"`
		} `json:"dates"`
	}
	if json.Unmarshal(body, &d) != nil {
		return true
	}
	for _, x := range d.Dates {
		if x.DateName == "today" {
			return x.MeetingDate == day
		}
	}
	return true
}
