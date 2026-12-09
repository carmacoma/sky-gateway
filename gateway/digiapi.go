package main

import (
	"encoding/json"
	"hash/crc32"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// digiUpstream is Sky's Data-DigiAPI (meetings, races, race details, runners, tips, results, pools), the second API on the host the tips feed is
// on. It has no key: it answers by the caller's address (the NUC's VLAN), and it allows one call every five seconds, so the gateway is its only caller
// and spaces its requests out by Interval, not the whole-number RPS the other upstreams use.
//
// Only the full scope may ask (the Tips Portal has no use for it), only for the paths below, and only with the parameters the API takes (see digiParams;
// the portal's scripts/digiapi-crawl.mjs is where they were found out), so nothing can ask it anything else.
type digiUpstream struct {
	base     *url.URL
	ttl      time.Duration // the answer's lifetime when a race is near; the others are longer or shorter (see TTL)
	interval time.Duration
	// resultGap, when set, is how often /raceresults of a race that is closed and has no result yet may be asked (DIGIAPI_RESULT_MS): the time between a
	// race closing and its result showing is the one that matters, so those calls are paced apart from the others, and kept that briefly.
	resultGap time.Duration

	mu      sync.Mutex
	races   map[digiRaceKey]map[string]digiRaceInfo // what the answers seen so far say about each race, by racing type
	learned map[string]uint32                       // the checksum of the last answer learned from, by URL, so a cached answer is not read again
}

// newDigiUpstream returns nil for an address that is not an http(s) URL.
func newDigiUpstream(raw string, ttl, interval time.Duration) *digiUpstream {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil
	}
	u.Path, u.RawQuery = "", ""
	return &digiUpstream{base: u, ttl: ttl, interval: interval, races: map[digiRaceKey]map[string]digiRaceInfo{}, learned: map[string]uint32{}}
}

var (
	digiPath = regexp.MustCompile(`^/(meetings|races|racedetails|racerunners|racetips|raceresults|exoticresults|racepools|rundown|getliverundown|races-schedule-by-channel|tab-odd-runners-market-order|races-vic-wings|view-divs-tab|vizone/getarchivemetadata|getradioframestores)$`)
	// digiRequired are the parameters a path must have before it is passed on. For the three added for the crawl of the whole API (2026-11-10) it is what
	// the spec requires, and for /view-divs-tab, whose parameters are all optional and whose bare form is "all records", a day and a venue, so it can't be
	// used to sweep the dividend table.
	digiRequired = map[string][]string{
		"/races-vic-wings":           {"TabState", "date", "LocationCode", "RacingType", "server"},
		"/view-divs-tab":             {"Date", "LocationCode"},
		"/vizone/getarchivemetadata": {"date", "trackcode", "type"},
		// The radio framestores (which track is on which framestore through the day): its spec says POST, but a GET with the same names as query
		// parameters gives the same answer (apiCollection, apis/digiapi/NOTES.md, 2026-12-09). Without a server the API round-robins across its four
		// and gave an empty list that morning while each named server answered, so a server is required.
		"/getradioframestores": {"server"},
	}
	// digiParams are the query parameters it passes on, each checked: the day, the state (tabState: whose card; trackState: where the track is), which of
	// Sky's servers to ask (server: a, c...), the venue (Sky's code), the race, and the racing type (R, T, G) that the runner, detail and pool answers want.
	digiParams = []struct {
		name string
		re   *regexp.Regexp
	}{
		{"date", regexp.MustCompile(`^(\d{4}-\d\d-\d\d|\d{8})$`)}, // YYYYMMDD for /races-vic-wings, as its spec says
		{"locationCode", regexp.MustCompile(`^[A-Za-z0-9]{1,12}$`)},
		{"raceNumber", regexp.MustCompile(`^\d{1,2}$`)},
		{"racingType", regexp.MustCompile(`^[A-Z]$`)},
		{"server", regexp.MustCompile(`^[a-z]$`)},
		{"tabState", regexp.MustCompile(`^[A-Za-z]{2,3}$`)},
		{"trackState", regexp.MustCompile(`^[A-Za-z]{2,3}$`)},
		// The broadcast side: the rundown's window in minutes around now, the channel and its Jupiter id (the JupiterID the race details carry), and the
		// odds market's racing type as a word ("greyhound").
		{"before", regexp.MustCompile(`^\d{1,4}$`)},
		{"after", regexp.MustCompile(`^\d{1,4}$`)},
		{"jupiterId", regexp.MustCompile(`^\d{1,4}$`)},
		{"channelName", regexp.MustCompile(`^[A-Za-z0-9_-]{1,20}$`)},
		{"channelName1", regexp.MustCompile(`^[A-Za-z0-9_-]{1,20}$`)},
		{"channelName2", regexp.MustCompile(`^[A-Za-z0-9_-]{1,20}$`)},
		{"includeBothChannels", regexp.MustCompile(`^(true|false)$`)},
		{"trackcode", regexp.MustCompile(`^[A-Za-z0-9]{1,12}$`)},
		{"raceType", regexp.MustCompile(`^[a-z]{1,12}$`)},
		// /races-vic-wings and /view-divs-tab spell their parameters with capitals (TabState, LocationCode, RacingType as r, g or h; Date, RaceNumber,
		// Server), and the archive metadata takes a type and a race number.
		{"Date", regexp.MustCompile(`^\d{4}-\d\d-\d\d$`)},
		{"TabState", regexp.MustCompile(`^[A-Za-z]{2,3}$`)},
		{"LocationCode", regexp.MustCompile(`^[A-Za-z0-9]{1,12}$`)},
		{"RacingType", regexp.MustCompile(`^[A-Za-z]{1,12}$`)},
		{"RaceNumber", regexp.MustCompile(`^\d{1,2}$`)},
		{"Server", regexp.MustCompile(`^[a-z]$`)},
		{"type", regexp.MustCompile(`^[A-Za-z0-9_-]{1,20}$`)},
		{"number", regexp.MustCompile(`^\d{1,2}$`)},
		// /getradioframestores: dateMode dates a race after midnight by the broadcast card's day or the calendar's (its `type` is full or current, which
		// the archive's `type` rule above lets through).
		{"dateMode", regexp.MustCompile(`^(broadcastDay|calendarDay)$`)},
		// /getliverundown's parameters since the spec of 2026-12-09: the days from and to (to not included, the API allows at most 7 days), whether a day
		// starts at 7am (broadcastDay) or midnight (calendarDay), and a comma-separated list of channels (sky, sr2, stc; all three when left out). Its old
		// jupiterId, channelName1, channelName2 and includeBothChannels are ignored by the API now (apiCollection, apis/digiapi/NOTES.md).
		{"from", regexp.MustCompile(`^\d{4}-\d\d-\d\d$`)},
		{"to", regexp.MustCompile(`^\d{4}-\d\d-\d\d$`)},
		{"dayType", regexp.MustCompile(`^(broadcastDay|calendarDay)$`)},
		{"channelNames", regexp.MustCompile(`^[A-Za-z0-9]{1,10}(,[A-Za-z0-9]{1,10}){0,9}$`)},
	}
)

func (d *digiUpstream) Name() string                              { return "digiapi" }
func (d *digiUpstream) Label() string                             { return "Data-DigiAPI" }
func (d *digiUpstream) RPS() int                                  { return 1 }
func (d *digiUpstream) Interval() time.Duration                   { return d.interval }
func (d *digiUpstream) RewriteLinks(body []byte, _ string) []byte { return body }

// Resolve serves a listed path to a full caller, with only the parameters the API takes, each checked and in a fixed order (so one question is one
// cache entry however the caller wrote it). A read caller (the Tips Portal) may ask /racetips only: it carries each tipster's id (TipsterID), which the portal keeps
// on its profiles; nothing else of the DigiAPI is for it.
func (d *digiUpstream) Resolve(path, rawQuery string, scope Scope, _ time.Time) (string, bool, bool) {
	p := "/" + strings.Trim(path, "/")
	if !digiPath.MatchString(p) || (scope != ScopeFull && (scope != ScopeRead || p != "/racetips")) {
		return "", false, false
	}
	in, err := url.ParseQuery(rawQuery)
	if err != nil {
		return "", false, false
	}
	for _, k := range digiRequired[p] {
		if in.Get(k) == "" {
			return "", false, false
		}
	}
	var keep []string
	for _, k := range digiParams {
		if v := in.Get(k.name); v != "" {
			if !k.re.MatchString(v) {
				return "", false, false
			}
			keep = append(keep, k.name+"="+url.QueryEscape(v))
		}
	}
	sort.Strings(keep)
	u := *d.base
	u.Path = p
	u.RawQuery = strings.Join(keep, "&")
	return u.String(), false, true
}

// How long an answer is worth, by how near its race is. The one call in five seconds is spent where it matters: a race hours away barely changes, one
// about to start changes constantly, and a finished one is done. d.ttl (DIGIAPI_SECONDS, 30 s) is the lifetime for a race that is near; the others are
// variables so tests can shrink them.
var (
	digiFarTTL    = 10 * time.Minute // the race is more than an hour away
	digiMidTTL    = 2 * time.Minute  // 15 minutes to an hour away, or finished
	digiClosedTTL = 10 * time.Second // betting is closed or the start has passed: the result is the one thing that matters, and it is soon
	digiDoneTTL   = 30 * time.Minute // dividends final: nothing changes again
	digiFarAfter  = 60 * time.Minute
	digiMidAfter  = 15 * time.Minute
)

// The questions about one race: only these are worth more or less by the race's time.
var digiRacePath = regexp.MustCompile(`^/(racedetails|racerunners|racetips|raceresults|exoticresults|racepools)$`)

type digiRaceKey struct {
	date, loc string
	n         int
}

type digiRaceInfo struct {
	start  time.Time
	status string // NotRun, Running, Finished
}

// TTL says how long a copy of u is good for, given what it contains. The day-wide questions (the meetings, the races of a meeting, the schedule, the
// rundown) are worth d.ttl; a question about one race is worth what the race's start and status make it. The start and status are read from the
// answers that carry them (/races, /racedetails, /racepools), as they are cached, so a race nothing has been seen of yet is also worth d.ttl.
func (d *digiUpstream) TTL(u string, body []byte, now time.Time) time.Duration {
	p, err := url.Parse(u)
	if err != nil {
		return d.ttl
	}
	switch p.Path {
	case "/races", "/racedetails", "/racepools":
		if body != nil {
			d.learn(u, p, body)
		}
	}
	if !digiRacePath.MatchString(p.Path) {
		return d.ttl
	}
	q := p.Query()
	n, err := strconv.Atoi(q.Get("raceNumber"))
	if err != nil {
		return d.ttl
	}
	info, ok := d.info(digiRaceKey{q.Get("date"), q.Get("locationCode"), n}, q.Get("racingType"))
	if !ok {
		return d.ttl
	}
	if p.Path == "/raceresults" && d.resultGap > 0 {
		if digiResulted.Match(body) {
			return max(digiMidTTL, d.ttl) // the result is in: the positions and dividends do not change
		}
		if d.awaitingResult(info) {
			return d.resultGap / 2 // half the gap: a caller that asks once a gap finds the last answer stale, and the limiter (resultGap) sets the pace
		}
	}
	switch info.status {
	case "Running":
		return min(digiClosedTTL, d.ttl)
	case "Finished":
		if p.Path == "/exoticresults" && body != nil {
			// the dividends are interim until the label says Final; an empty answer is a race with none
			if strings.Contains(string(body), `"Interim"`) {
				return d.ttl
			}
			if strings.Contains(string(body), `"Final"`) {
				return max(digiDoneTTL, d.ttl)
			}
		}
		if p.Path == "/racetips" {
			return max(digiDoneTTL, d.ttl)
		}
		return max(digiMidTTL, d.ttl)
	}
	switch until := info.start.Sub(now); {
	case until <= 0:
		return d.ttl // open and past its start: a late race, not one awaiting a result
	case until > digiFarAfter:
		return max(digiFarTTL, d.ttl)
	case until > digiMidAfter:
		return max(digiMidTTL, d.ttl)
	}
	return d.ttl
}

// info is what is known of a race. Two meetings can share a location code (Dubbo's greyhounds and harness); without a racing type in the question the
// soonest of them is taken, which is the shortest lifetime.
func (d *digiUpstream) info(k digiRaceKey, racingType string) (digiRaceInfo, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	by := d.races[k]
	if racingType != "" {
		i, ok := by[racingType]
		return i, ok
	}
	var best digiRaceInfo
	found := false
	for _, i := range by {
		if !found || i.start.Before(best.start) {
			best, found = i, true
		}
	}
	return best, found
}

// learn reads the starts and statuses out of an answer that has them. Start is a true instant here (with Z or +11:00), unlike /rundown's ReceivedStartTime.
func (d *digiUpstream) learn(u string, p *url.URL, body []byte) {
	sum := crc32.ChecksumIEEE(body)
	d.mu.Lock()
	if d.learned[u] == sum {
		d.mu.Unlock()
		return
	}
	d.mu.Unlock()
	var w map[string][]struct {
		Date   string `json:"Date"`
		Loc    string `json:"LocationCode"`
		N      int    `json:"RaceNumber"`
		Typ    string `json:"RacingType"`
		Start  string `json:"Start"`
		Status string `json:"RaceStatus"`
		Event  string `json:"EventStatus"`
	}
	if json.Unmarshal(body, &w) != nil {
		return
	}
	day := p.Query().Get("date")
	d.mu.Lock()
	defer d.mu.Unlock()
	d.learned[u] = sum
	for _, rows := range w {
		for _, r := range rows {
			start, err := time.Parse(time.RFC3339, r.Start)
			if err != nil || r.Loc == "" || r.N == 0 {
				continue
			}
			date := day
			if len(r.Date) >= 10 {
				date = r.Date[:10]
			}
			status := r.Status
			if status == "" {
				status = r.Event
			}
			k := digiRaceKey{date, r.Loc, r.N}
			if d.races[k] == nil {
				d.races[k] = map[string]digiRaceInfo{}
			}
			d.races[k][r.Typ] = digiRaceInfo{start: start, status: status}
		}
	}
}

// digiResulted matches a /raceresults answer with a runner in a position (before the result it is one row of nulls).
var digiResulted = regexp.MustCompile(`"Runner":\s*\d`)

// awaitingResult says whether a race is between closing and its result: it is running. A race that is open but past its start is only late.
func (d *digiUpstream) awaitingResult(info digiRaceInfo) bool {
	return info.status == "Running"
}

// Pace gives /raceresults of a race that is awaiting its result its own limiter, at resultGap, so that those calls neither wait behind the others nor
// slow them. Everything else is paced as before.
func (d *digiUpstream) Pace(u string) (string, time.Duration) {
	if d.resultGap <= 0 {
		return "", 0
	}
	p, err := url.Parse(u)
	if err != nil || p.Path != "/raceresults" {
		return "", 0
	}
	q := p.Query()
	n, err := strconv.Atoi(q.Get("raceNumber"))
	if err != nil {
		return "", 0
	}
	info, ok := d.info(digiRaceKey{q.Get("date"), q.Get("locationCode"), n}, q.Get("racingType"))
	if !ok || !d.awaitingResult(info) {
		return "", 0
	}
	return "result", d.resultGap
}
