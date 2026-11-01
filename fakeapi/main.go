// Command fakeapi stands in for the TAB racing API when there is no internet, or
// no Australian IP address. It replays a recording of the real API's responses
// (see ../recording, written by the server in live mode) over HTTP at the same
// paths, so the server can run its real live code against it: set
// TAB_API_ROOT=http://localhost:8090/v1/tab-info-service/racing/dates/.
//
// Before serving it:
//   - rewrites the links in each response to point back at itself;
//   - shifts every timestamp so the earliest race still to run starts five
//     minutes from now (like the server's fixture mode), unless FAKE_SHIFT=false;
//   - applies the race status changes made through the admin endpoints.
//
// A race with no recording gets a made-up field built from a real one, unless
// FAKE_GENERATE=false. With no recording at all it serves the checked-in
// fixtures (Randwick, plus made-up fields for the other races).
//
// Admin endpoints, for testing:
//
//	GET  /__fake/info                                          what it is serving
//	POST /__fake/race-status?meeting=R/RKE&race=2&status=Closed  change a race's status
//	POST /__fake/outage?seconds=30                             answer 503 for a while
//	POST /__fake/reset                                         undo all of the above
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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carmacoma/2026-graphics-system-poc/server/recording"
)

const (
	realHost = "https://api.beta.tab.com.au"
	apiPath  = "/v1/tab-info-service/racing/dates"
)

var (
	racePath = regexp.MustCompile(`/meetings/([A-Za-z])/([^/]+)/races/(\d+)$`)
	// anyRace also matches the odd race names the API uses for overseas fixed-odds
	// races, such as ".../races/NAVAN%20R04%2007%2F10".
	anyRace     = regexp.MustCompile(`/meetings/([A-Za-z])/([^/]+)/races/([^/]+)$`)
	raceNumber  = regexp.MustCompile(`(?i)\bR(\d+)\b|(\d+)$`)
	timeString  = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d`)
	errNotFound = []byte(`{"error":"not in the recording"}`)
)

type server struct {
	base     string // what links in responses are rewritten to
	shift    time.Duration
	generate bool

	origins map[string]bool   // scheme://host of every recorded URL, all rewritten to base
	byKey   map[string][]byte // canonical path and query -> response
	byPath  map[string][]byte // path alone, when the query differs
	source  string
	count   int

	mu          sync.Mutex
	status      map[string]string // "R/RKE/2" -> status
	outageUntil time.Time
	template    []byte // a real race detail to build made-up ones from
}

func key(path, rawQuery string) string {
	return recording.CanonicalParts(strings.TrimRight(path, "/"), rawQuery)
}

func main() {
	setupLogging()
	listen := env("LISTEN", ":8090")
	data := env("FAKE_DATA", "fixtures/live")
	fixtures := env("FAKE_FIXTURES", "fixtures")
	s := &server{
		base:     strings.TrimRight(env("FAKE_PUBLIC_BASE", "http://localhost:8090"), "/"),
		generate: env("FAKE_GENERATE", "true") != "false",
		origins:  map[string]bool{realHost: true},
		byKey:    map[string][]byte{},
		byPath:   map[string][]byte{},
		status:   map[string]string{},
	}
	s.load(data, fixtures)
	if env("FAKE_SHIFT", "true") != "false" {
		s.shift = s.computeShift()
	}
	slog.Info("fake TAB API", "listen", listen, "source", s.source, "responses", s.count, "shift", s.shift.Round(time.Second), "links", s.base)
	fatal("fake TAB API stopped", "err", http.ListenAndServe(listen, s))
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func (s *server) add(path, rawQuery string, body []byte) {
	s.byKey[key(path, rawQuery)] = body
	if _, ok := s.byPath[strings.TrimRight(path, "/")]; !ok {
		s.byPath[strings.TrimRight(path, "/")] = body
	}
}

// load reads the recording, then fills the gaps from the checked-in fixtures.
func (s *server) load(dataDir, fixturesDir string) {
	st := &recording.Store{Dir: dataDir}
	entries, err := st.All()
	if err != nil {
		slog.Warn("reading the recording", "err", err)
	}
	for _, e := range entries {
		path, query := splitURL(e.URL)
		s.add(path, query, e.Body)
		if i := strings.Index(e.URL, "://"); i >= 0 {
			rest := e.URL[i+3:]
			if j := strings.IndexByte(rest, '/'); j >= 0 {
				rest = rest[:j]
			}
			s.origins[e.URL[:i+3]+rest] = true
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
func (s *server) latestMeetings() []byte {
	var best []byte
	bestPath := ""
	for path, b := range s.byPath {
		// Paths hold the date as yyyy-mm-dd, so the greatest path is the latest day.
		if strings.HasSuffix(path, "/meetings") && path > bestPath {
			best, bestPath = b, path
		}
	}
	return best
}

// computeShift is how far to move every timestamp so the earliest race still
// to run starts five minutes from now. A recording whose races are still ahead
// keeps its real times.
func (s *server) computeShift() time.Duration {
	body := s.latestMeetings()
	if body == nil {
		return 0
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
		return 0
	}
	var earliest time.Time
	for _, mt := range m.Meetings {
		for _, r := range mt.Races {
			t, err := time.Parse(time.RFC3339, r.StartTime)
			if err != nil || r.Status != "Normal" {
				continue
			}
			if earliest.IsZero() || t.Before(earliest) {
				earliest = t
			}
		}
	}
	if earliest.IsZero() || !earliest.Before(time.Now()) {
		return 0
	}
	return time.Now().Add(5 * time.Minute).Sub(earliest)
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/__fake/") {
		s.admin(w, r)
		return
	}
	s.mu.Lock()
	down := time.Now().Before(s.outageUntil)
	s.mu.Unlock()
	if down {
		slog.Info("outage", "status", http.StatusServiceUnavailable, "path", r.URL.RequestURI())
		http.Error(w, `{"error":"fake outage"}`, http.StatusServiceUnavailable)
		return
	}
	body, ok := s.byKey[key(r.URL.EscapedPath(), r.URL.RawQuery)]
	if !ok {
		body, ok = s.byPath[strings.TrimRight(r.URL.EscapedPath(), "/")]
	}
	if !ok && s.generate {
		body, ok = s.made(r.URL.EscapedPath())
	}
	if !ok {
		slog.Info("not found", "status", http.StatusNotFound, "path", r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		w.Write(errNotFound)
		return
	}
	out, err := s.process(body, r.URL.Path)
	if err != nil {
		slog.Warn("processing failed", "status", http.StatusInternalServerError, "path", r.URL.RequestURI(), "err", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(out)
}

// made builds a race detail for a race the recording lacks, from a real one.
func (s *server) made(path string) ([]byte, bool) {
	m := anyRace.FindStringSubmatch(path)
	if m == nil || s.template == nil {
		return nil, false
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
			}
		}
	}
	b, err := json.Marshal(d)
	return b, err == nil
}

// process applies the time shift and any status changes, and points links at us.
func (s *server) process(body []byte, path string) ([]byte, error) {
	s.mu.Lock()
	overrides := make(map[string]string, len(s.status))
	for k, v := range s.status {
		overrides[k] = v
	}
	s.mu.Unlock()
	if s.shift == 0 && len(overrides) == 0 {
		return s.rewriteLinks(body), nil
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber() // keep numbers exactly as the API wrote them
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if len(overrides) > 0 {
		applyStatus(v, path, overrides)
	}
	if s.shift != 0 {
		v = shiftTimes(v, s.shift)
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
func (s *server) rewriteLinks(b []byte) []byte {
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

// shiftTimes moves every timestamp string in the response by d.
func shiftTimes(v any, d time.Duration) any {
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
				return t.Add(d).UTC().Format(layout)
			}
		}
	}
	return v
}

func (s *server) admin(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	switch r.URL.Path {
	case "/__fake/info":
		s.mu.Lock()
		defer s.mu.Unlock()
		reply(map[string]any{"source": s.source, "responses": s.count, "shift": s.shift.String(), "generate": s.generate, "statusChanges": s.status, "outageUntil": s.outageUntil})
	case "/__fake/race-status":
		meeting, race, status := q.Get("meeting"), q.Get("race"), q.Get("status")
		if r.Method != http.MethodPost || strings.Count(meeting, "/") != 1 || race == "" || status == "" {
			http.Error(w, "POST ?meeting=R/RKE&race=2&status=Closed", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.status[meeting+"/"+race] = status
		s.mu.Unlock()
		slog.Info("race status changed", "meeting", meeting, "race", race, "status", status)
		reply(map[string]any{"ok": true})
	case "/__fake/outage":
		secs, _ := strconv.Atoi(q.Get("seconds"))
		s.mu.Lock()
		s.outageUntil = time.Now().Add(time.Duration(secs) * time.Second)
		s.mu.Unlock()
		slog.Info("outage", "seconds", secs)
		reply(map[string]any{"ok": true})
	case "/__fake/reset":
		s.mu.Lock()
		s.status = map[string]string{}
		s.outageUntil = time.Time{}
		s.mu.Unlock()
		reply(map[string]any{"ok": true})
	default:
		http.NotFound(w, r)
	}
}
