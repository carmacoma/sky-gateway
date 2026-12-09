package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDigiUpstreamResolvesOnlyWhatItAllows(t *testing.T) {
	d := newDigiUpstream("https://digi.example/ignored?x=1", 30*time.Second, 5*time.Second)
	if d == nil || d.Name() != "digiapi" || d.Interval() != 5*time.Second {
		t.Fatalf("upstream %+v", d)
	}
	u, cacheOnly, ok := d.Resolve("/racerunners", "server=a&raceNumber=3&evil=1&tabState=NSW&date=2026-10-26&locationCode=KEG&racingType=R&trackState=NSW", ScopeFull, time.Now())
	if !ok || cacheOnly || u != "https://digi.example/racerunners?date=2026-10-26&locationCode=KEG&raceNumber=3&racingType=R&server=a&tabState=NSW&trackState=NSW" {
		t.Errorf("full: %q %v %v (other parameters are dropped, the rest in a fixed order)", u, cacheOnly, ok)
	}
	u, _, ok = d.Resolve("/getliverundown", "jupiterId=63&date=2026-10-26&channelName1=sky&includeBothChannels=false&server=a", ScopeFull, time.Now())
	if !ok || u != "https://digi.example/getliverundown?channelName1=sky&date=2026-10-26&includeBothChannels=false&jupiterId=63&server=a" {
		t.Errorf("live rundown: %q %v", u, ok)
	}
	// The live rundown's parameters since the spec of 2026-12-09.
	u, _, ok = d.Resolve("/getliverundown", "from=2026-12-09&to=2026-12-11&dayType=calendarDay&channelNames=sky,sr2&tabState=VIC&server=a", ScopeFull, time.Now())
	if !ok || u != "https://digi.example/getliverundown?channelNames=sky%2Csr2&dayType=calendarDay&from=2026-12-09&server=a&tabState=VIC&to=2026-12-11" {
		t.Errorf("live rundown, new parameters: %q %v", u, ok)
	}
	for _, q := range []string{"from=20261209", "to=tomorrow", "dayType=localDay", "channelNames=sky,", "channelNames=,sky", "channelNames=sky;sr2", "channelNames=sky%20sr2"} {
		if _, _, ok := d.Resolve("/getliverundown", q, ScopeFull, time.Now()); ok {
			t.Errorf("live rundown query %q should be refused", q)
		}
	}
	u, _, ok = d.Resolve("/rundown", "before=20&after=20&date=2026-10-26&tabState=NSW&server=a", ScopeFull, time.Now())
	if !ok || u != "https://digi.example/rundown?after=20&before=20&date=2026-10-26&server=a&tabState=NSW" {
		t.Errorf("rundown: %q %v", u, ok)
	}
	if _, _, ok := d.Resolve("/meetings", "date=2026-10-26", ScopeRead, time.Now()); ok {
		t.Error("a reader should not be served")
	}
	// A reader (the Tips Portal) may ask /racetips and nothing else: it carries the tipsters' ids.
	u, _, ok = d.Resolve("/racetips", "server=a&raceNumber=3&evil=1&tabState=NSW&date=2026-10-26&locationCode=KEG", ScopeRead, time.Now())
	if !ok || u != "https://digi.example/racetips?date=2026-10-26&locationCode=KEG&raceNumber=3&server=a&tabState=NSW" {
		t.Errorf("a reader's racetips: %q %v", u, ok)
	}
	for _, p := range []string{"/racerunners", "/races", "/raceresults", "/rundown", "/getliverundown"} {
		if _, _, ok := d.Resolve(p, "date=2026-10-26", ScopeRead, time.Now()); ok {
			t.Errorf("a reader should not be served %s", p)
		}
	}
	for _, p := range []string{"/", "/other", "/meetings/extra", "/../meetings", "/ott-tips"} {
		if _, _, ok := d.Resolve(p, "date=2026-10-26", ScopeFull, time.Now()); ok {
			t.Errorf("%q should not be served", p)
		}
	}
	for _, q := range []string{"date=tomorrow", "date=2026-10-26&locationCode=a/b", "raceNumber=100", "locationCode=%00", "server=ab", "server=1", "before=abc", "jupiterId=63;x", "channelName=a/b", "includeBothChannels=yes", "raceType=Greyhound", "racingType=r", "tabState=N", "trackState=NSW1"} {
		if _, _, ok := d.Resolve("/races", q, ScopeFull, time.Now()); ok {
			t.Errorf("query %q should be refused", q)
		}
	}
	for _, bad := range []string{"", "ftp://x", "not a url", "/x"} {
		if newDigiUpstream(bad, time.Second, time.Second) != nil {
			t.Errorf("%q should be refused", bad)
		}
	}
}

// Through the hub: a full key is served and the calls to the API are spaced by the interval; a read key gets a 404 and the API is not called.
func TestDigiIsSpacedAndFullOnly(t *testing.T) {
	var hits atomic.Int64
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write([]byte(`{"Meetings":[]}`))
	}))
	defer api.Close()
	up := newDigiUpstream(api.URL, time.Minute, 120*time.Millisecond)
	eng := NewEngine(up, &memStore{})
	h := NewHub([]Client{{Name: "crawl", Key: "crawl-key-0123456789ab", Scope: ScopeFull}, {Name: "portal", Key: "portal-key-0123456789", Scope: ScopeRead}}, "", false)
	h.Add(up, eng)
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()

	if r := request(t, srv, "/digiapi/meetings?date=2026-10-26", "portal-key-0123456789", nil); r.StatusCode != 404 || hits.Load() != 0 {
		t.Fatalf("a reader: %d, %d calls", r.StatusCode, hits.Load())
	}
	start := time.Now()
	for i := 0; i < 3; i++ {
		r := request(t, srv, "/digiapi/meetings?date=2026-10-2"+string(rune('6'+i)), "crawl-key-0123456789ab", nil)
		if r.StatusCode != 200 || !strings.Contains(r.body, "Meetings") {
			t.Fatalf("ask %d: %d %s", i, r.StatusCode, r.body)
		}
	}
	if took := time.Since(start); took < 230*time.Millisecond || hits.Load() != 3 {
		t.Errorf("three different questions took %s with %d calls: want them spaced by the interval", took, hits.Load())
	}
	request(t, srv, "/digiapi/meetings?date=2026-10-26", "crawl-key-0123456789ab", nil)
	if hits.Load() != 3 {
		t.Errorf("a repeated question made %d calls: want one copy shared", hits.Load())
	}
}

// An answer is worth what its race's start and status make it: far away long, near the base, closed short, finished and final long. The start and status
// are learned from the races list as it is cached.
func TestDigiTTLFollowsTheRace(t *testing.T) {
	d := newDigiUpstream("https://digi.example", 30*time.Second, 5*time.Second)
	now := time.Date(2026, 10, 26, 6, 0, 0, 0, time.UTC)
	races := func(rows ...string) []byte { return []byte(`{"Races":[` + strings.Join(rows, ",") + `]}`) }
	row := func(n int, start time.Time, status, typ string) string {
		return `{"Date":"2026-10-26T00:00:00.000Z","LocationCode":"NEW","RaceNumber":` + string(rune('0'+n)) + `,"RacingType":"` + typ + `","Start":"` + start.Format(time.RFC3339) + `","RaceStatus":"` + status + `"}`
	}
	list := "https://digi.example/races?date=2026-10-26&locationCode=NEW&server=a&tabState=NSW"
	// 1 far, 2 mid, 3 near, 4 open and past its start (late), 5 closed, 6 finished; 7 is a harness race with the same code
	body := races(row(1, now.Add(3*time.Hour), "NotRun", "R"), row(2, now.Add(30*time.Minute), "NotRun", "R"), row(3, now.Add(5*time.Minute), "NotRun", "R"),
		row(4, now.Add(-time.Minute), "NotRun", "R"), row(5, now.Add(-3*time.Minute), "Running", "R"), row(6, now.Add(-30*time.Minute), "Finished", "R"))
	race := func(path string, n int) string {
		return "https://digi.example" + path + "?date=2026-10-26&locationCode=NEW&raceNumber=" + string(rune('0'+n)) + "&racingType=R&server=a&tabState=NSW"
	}
	if got := d.TTL(race("/raceresults", 1), nil, now); got != 30*time.Second {
		t.Errorf("a race nothing is known of is worth the base: %v", got)
	}
	d.TTL(list, body, now) // learns
	for _, c := range []struct {
		n    int
		want time.Duration
	}{{1, digiFarTTL}, {2, digiMidTTL}, {3, 30 * time.Second}, {4, 30 * time.Second}, {5, digiClosedTTL}, {6, digiMidTTL}} {
		if got := d.TTL(race("/racerunners", c.n), nil, now); got != c.want {
			t.Errorf("race %d: %v, want %v", c.n, got, c.want)
		}
	}
	// the day-wide questions stay at the base
	for _, p := range []string{"/meetings", "/races", "/rundown", "/races-schedule-by-channel", "/getliverundown"} {
		if got := d.TTL("https://digi.example"+p+"?date=2026-10-26&server=a&tabState=NSW", nil, now); got != 30*time.Second {
			t.Errorf("%s: %v, want the base", p, got)
		}
	}
	// a finished race's dividends: the base while interim, long once final; its tips are done
	if got := d.TTL(race("/exoticresults", 6), []byte(`{"Exoticdivs":[{"DividendStatus":"Interim"}]}`), now); got != 30*time.Second {
		t.Errorf("interim dividends: %v", got)
	}
	if got := d.TTL(race("/exoticresults", 6), []byte(`{"Exoticdivs":[{"DividendStatus":"Final"}]}`), now); got != digiDoneTTL {
		t.Errorf("final dividends: %v", got)
	}
	if got := d.TTL(race("/racetips", 6), nil, now); got != digiDoneTTL {
		t.Errorf("tips of a finished race: %v", got)
	}
	// time passes: the far race becomes mid, the mid one near
	if got := d.TTL(race("/racedetails", 2), nil, now.Add(20*time.Minute)); got != 30*time.Second {
		t.Errorf("race 2 twenty minutes on is ten minutes off: %v", got)
	}
	// the same code in a second racing type (Dubbo's greyhounds and harness): without a type in the question, the soonest is taken
	d.TTL(list+"&x=1", races(row(1, now.Add(10*time.Minute), "NotRun", "T")), now)
	if got := d.TTL("https://digi.example/raceresults?date=2026-10-26&locationCode=NEW&raceNumber=1&server=a&tabState=NSW", nil, now); got != 30*time.Second {
		t.Errorf("a type-less question takes the soonest: %v", got)
	}
	if got := d.TTL(race("/raceresults", 1), nil, now); got != digiFarTTL {
		t.Errorf("a question with the type takes that race: %v", got)
	}
	// a base longer than the shorter lifetimes is never undercut by a longer one being shorter
	long := newDigiUpstream("https://digi.example", time.Hour, 5*time.Second)
	long.TTL(list, body, now)
	if got := long.TTL(race("/racerunners", 3), nil, now); got != time.Hour {
		t.Errorf("near with a one hour base: %v", got)
	}
	if got := long.TTL(race("/racerunners", 5), nil, now); got != digiClosedTTL {
		t.Errorf("closed with a one hour base: %v", got)
	}
}

// With DIGIAPI_RESULT_MS set, /raceresults of a race that is closed and has no result is kept that briefly; once a runner is in a position it is done.
func TestDigiResultTTLWhileAwaitingTheResult(t *testing.T) {
	now := time.Now() // Pace reads the clock itself
	races := []byte(`{"Races":[{"Date":"2026-10-26T00:00:00.000Z","LocationCode":"NEW","RaceNumber":1,"RacingType":"R","Start":"` + now.Add(-2*time.Minute).Format(time.RFC3339) + `","RaceStatus":"Running"},` +
		`{"Date":"2026-10-26T00:00:00.000Z","LocationCode":"NEW","RaceNumber":2,"RacingType":"R","Start":"` + now.Add(10*time.Minute).Format(time.RFC3339) + `","RaceStatus":"NotRun"}]}`)
	results := func(n string) string {
		return "https://digi.example/raceresults?date=2026-10-26&locationCode=NEW&raceNumber=" + n + "&racingType=R&server=a&tabState=NSW"
	}
	list := "https://digi.example/races?date=2026-10-26&locationCode=NEW&server=a&tabState=NSW"
	for _, on := range []bool{false, true} {
		d := newDigiUpstream("https://digi.example", 30*time.Second, 5*time.Second)
		if on {
			d.resultGap = 500 * time.Millisecond
		}
		d.TTL(list, races, now)
		want, class := digiClosedTTL, ""
		if on {
			want, class = 250*time.Millisecond, "result" // half the gap
		}
		if got := d.TTL(results("1"), []byte(`{"Resultdivs":[{"pos":1,"Runner":null}]}`), now); got != want {
			t.Errorf("on=%v awaiting the result: %v, want %v", on, got, want)
		}
		if c, _ := d.Pace(results("1")); c != class {
			t.Errorf("on=%v pace class %q, want %q", on, c, class)
		}
		if on {
			if got := d.TTL(results("1"), []byte(`{"Resultdivs":[{"pos":1,"Runner":8,"Win":3.5}]}`), now); got != digiMidTTL {
				t.Errorf("resulted: %v", got)
			}
			if got := d.TTL(results("2"), nil, now); got != 30*time.Second {
				t.Errorf("a race ten minutes away is not awaiting a result: %v", got)
			}
			if c, _ := d.Pace(results("2")); c != "" {
				t.Errorf("a race not yet started is paced as the rest: %q", c)
			}
		}
	}
}

// The calls for a result go out at their own gap, and neither wait behind the other calls nor hold them up.
func TestDigiResultCallsHaveTheirOwnLimiter(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"Resultdivs":[]}`)) }))
	defer api.Close()
	up := newDigiUpstream(api.URL, time.Minute, 600*time.Millisecond)
	up.resultGap = 40 * time.Millisecond
	now := time.Now()
	up.TTL(api.URL+"/races?date=2026-10-26&locationCode=NEW&server=a&tabState=NSW", []byte(`{"Races":[{"Date":"2026-10-26T00:00:00.000Z","LocationCode":"NEW","RaceNumber":1,"RacingType":"R","Start":"`+now.Add(-time.Minute).Format(time.RFC3339)+`","RaceStatus":"Running"}]}`), now)
	eng := NewEngine(up, &memStore{})
	defer func(old time.Duration) { gwMinRefetch = old }(gwMinRefetch)
	gwMinRefetch = 10 * time.Millisecond // a forced refresh is not asked again sooner than this
	ctx := t.Context()
	get := func(path string) {
		if _, err := eng.Get(ctx, api.URL+path, 0, true); err != nil {
			t.Error(err)
		}
	}
	get("/meetings?date=2026-10-26&server=a&tabState=NSW") // takes the ordinary limiter's slot
	start := time.Now()
	for i := 0; i < 4; i++ {
		get("/raceresults?date=2026-10-26&locationCode=NEW&raceNumber=1&racingType=R&server=a&tabState=NSW")
		time.Sleep(15 * time.Millisecond)
	}
	if took := time.Since(start); took > 400*time.Millisecond {
		t.Errorf("four result calls took %v: they waited behind the ordinary limiter", took)
	}
}

// A reader (the Tips Portal) asking for /racetips does not queue behind the graphics system's own calls: with the DigiAPI's turns taken for a long time ahead it is told to ask
// again later, at once, and the upstream is not asked; the full key still queues as before.
func TestReaderDoesNotJoinALongDigiQueue(t *testing.T) {
	var hits atomic.Int64
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"Tips":[{"Tipster":"Ann","TipsterID":"5"}]}`))
	}))
	defer api.Close()
	up := newDigiUpstream(api.URL, time.Minute, time.Minute) // one call a minute: the second waits a minute
	eng := NewEngine(up, &memStore{})
	h := NewHub([]Client{{Name: "server", Key: "server-key-0123456789", Scope: ScopeFull}, {Name: "portal", Key: "portal-key-0123456789", Scope: ScopeRead}}, "", false)
	h.Add(up, eng)
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()
	q := "/digiapi/racetips?date=2026-10-26&locationCode=NEW&raceNumber=1&server=a&tabState=NSW"
	if r := request(t, srv, q, "portal-key-0123456789", nil); r.StatusCode != 200 || hits.Load() != 1 {
		t.Fatalf("an idle queue: a reader is served: %d, %d calls", r.StatusCode, hits.Load())
	}
	// The queue is now a minute long (the next turn is a minute away).
	r := request(t, srv, strings.Replace(q, "raceNumber=1", "raceNumber=2", 1), "portal-key-0123456789", nil)
	if r.StatusCode != 503 || r.Header.Get("Retry-After") == "" || hits.Load() != 1 {
		t.Fatalf("a long queue: the reader is sent away: %d, %d calls", r.StatusCode, hits.Load())
	}
	if eng.Backlog("", PriorityBackground) > time.Minute+time.Second {
		t.Errorf("the reader took a turn: backlog %v", eng.Backlog("", PriorityBackground))
	}
}

// The three paths added for the crawl of the whole API are served to a full key with their spec's own parameter names, and only with the parameters
// that keep them narrow: /view-divs-tab without a day and a venue would be the whole dividend table.
func TestDigiUpstreamServesTheEndpointsAddedForTheCrawl(t *testing.T) {
	d := newDigiUpstream("https://digi.example/", 30*time.Second, 5*time.Second)
	for _, c := range []struct{ path, query, want string }{
		{"/races-vic-wings", "TabState=vic&date=20261026&LocationCode=gra&RacingType=r&server=a", "https://digi.example/races-vic-wings?LocationCode=gra&RacingType=r&TabState=vic&date=20261026&server=a"},
		{"/view-divs-tab", "Date=2026-10-26&LocationCode=KEG&RaceNumber=2&Server=a&evil=1", "https://digi.example/view-divs-tab?Date=2026-10-26&LocationCode=KEG&RaceNumber=2&Server=a"},
		{"/vizone/getarchivemetadata", "date=2026-10-26&trackcode=KEG&type=replay&number=3", "https://digi.example/vizone/getarchivemetadata?date=2026-10-26&number=3&trackcode=KEG&type=replay"},
		{"/getradioframestores", "server=a", "https://digi.example/getradioframestores?server=a"},
		{"/getradioframestores", "type=current&server=b&date=2026-12-09&dateMode=calendarDay&evil=1", "https://digi.example/getradioframestores?date=2026-12-09&dateMode=calendarDay&server=b&type=current"},
	} {
		if u, _, ok := d.Resolve(c.path, c.query, ScopeFull, time.Now()); !ok || u != c.want {
			t.Errorf("%s?%s: %q %v, want %q", c.path, c.query, u, ok, c.want)
		}
		if _, _, ok := d.Resolve(c.path, c.query, ScopeRead, time.Now()); ok {
			t.Errorf("%s should not be served to a reader", c.path)
		}
	}
	for _, c := range []struct{ path, query string }{
		{"/view-divs-tab", "Server=a"}, // "all records"
		{"/view-divs-tab", "Date=2026-10-26"},
		{"/view-divs-tab", "LocationCode=KEG"},
		{"/view-divs-tab", "Date=26/10/2026&LocationCode=KEG"},
		{"/races-vic-wings", "TabState=vic&date=20261026&LocationCode=gra&RacingType=r"}, // no server
		{"/races-vic-wings", "TabState=vic&date=2026102&LocationCode=gra&RacingType=r&server=a"},
		{"/vizone/getarchivemetadata", "date=2026-10-26&trackcode=KEG"}, // no type
		{"/vizone/getarchivemetadata", "date=2026-10-26&trackcode=KEG&type=a/b"},
		{"/vizone/updatereplay", "date=2026-10-26"}, // the write endpoints are never served
		{"/vizone/updatevod", "date=2026-10-26"},
		{"/getframestores", ""},
		{"/getradioframestores", ""}, // no server: the API's round-robin gave an empty list
		{"/getradioframestores", "type=full"},
		{"/getradioframestores", "server=a&dateMode=localDay"},
		{"/getradioframestores", "server=a&date=9/12/2026"},
		{"/getradioframestores", "server=ab"},
	} {
		if _, _, ok := d.Resolve(c.path, c.query, ScopeFull, time.Now()); ok {
			t.Errorf("%s?%s should be refused", c.path, c.query)
		}
	}
}
