package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type memStore struct {
	mu sync.Mutex
	m  map[string]memBlob
}
type memBlob struct {
	b  []byte
	at time.Time
}

func (s *memStore) Put(_ context.Context, u string, b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]memBlob{}
	}
	s.m[cacheKey(u)] = memBlob{b, time.Now()}
	return nil
}

func (s *memStore) Get(_ context.Context, u string) ([]byte, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[cacheKey(u)]
	if !ok {
		return nil, time.Time{}, fmt.Errorf("miss")
	}
	return e.b, e.at, nil
}

// fakeTAB counts requests and answers per path from a table.
type fakeTAB struct {
	hits    atomic.Int64
	mu      sync.Mutex
	status  int
	errBody string // what a non-200 answer carries
	times   []time.Time
	srv     *httptest.Server
}

func newFakeTAB(t *testing.T) *fakeTAB {
	f := &fakeTAB{status: 200}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		f.mu.Lock()
		f.times = append(f.times, time.Now())
		st, eb := f.status, f.errBody
		f.mu.Unlock()
		if st != 200 {
			w.WriteHeader(st)
			_, _ = w.Write([]byte(eb))
			return
		}
		start := time.Now().Add(5 * time.Hour).UTC().Format(time.RFC3339)
		fmt.Fprintf(w, `{"path":%q,"raceStatus":"Normal","raceStartTime":%q,"_links":{"self":%q}}`, r.URL.Path, start, f.srv.URL+"/v1/tab-info-service/racing/dates/x")
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeTAB) setStatus(s int) { f.mu.Lock(); f.status = s; f.mu.Unlock() }

func testGateway(t *testing.T, f *fakeTAB) *Engine {
	up := newTabUpstream(f.srv.URL+"/v1/tab-info-service/racing/dates/", "NSW", 1000, 0)
	g := NewEngine(up, &memStore{})
	g.retryWait = time.Millisecond
	return g
}

// tabOf is the engine's TAB upstream, for tests that change its settings.
func tabOf(g *Engine) *tabUpstream { return g.up.(*tabUpstream) }

// gwPrefix is where TAB's paths are served: /tab, then TAB's own path.
const gwPrefix = "/tab/v1/tab-info-service/racing"

// testHub serves g as the TAB upstream, to a reader whose key is "k" and a full caller whose key is "full".
func testHub(g *Engine) *Hub {
	h := NewHub([]Client{{Name: "reader", Key: "k", Scope: ScopeRead}, {Name: "graphics", Key: "full", Scope: ScopeFull}}, "", false)
	h.Add(g.up, g)
	return h
}

func today() string { return time.Now().UTC().Format("2006-01-02") }

func TestGatewayCachesWithinTTL(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	u := tabOf(g).root + today() + "/meetings"
	for i := 0; i < 50; i++ {
		if _, err := g.Get(context.Background(), u, 0, false); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.hits.Load(); n != 1 {
		t.Fatalf("50 reads made %d TAB requests, want 1", n)
	}
}

func TestGatewaySharesConcurrentRequests(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	u := tabOf(g).root + today() + "/meetings"
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := g.Get(context.Background(), u, 0, false); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := f.hits.Load(); n != 1 {
		t.Fatalf("20 concurrent reads made %d TAB requests, want 1", n)
	}
}

func TestGatewayRefetchesAfterTTLAndMaxAge(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	tabOf(g).listingTTL = 50 * time.Millisecond
	u := tabOf(g).root + today() + "/meetings"
	_, _ = g.Get(context.Background(), u, 0, false)
	time.Sleep(80 * time.Millisecond)
	_, _ = g.Get(context.Background(), u, 0, false)
	if n := f.hits.Load(); n != 2 {
		t.Fatalf("after the TTL: %d requests, want 2", n)
	}
	// A shorter maxAge asks for fresher data than the TTL.
	tabOf(g).listingTTL = time.Hour
	time.Sleep(30 * time.Millisecond)
	_, _ = g.Get(context.Background(), u, 10*time.Millisecond, false)
	if n := f.hits.Load(); n != 3 {
		t.Fatalf("with maxAge: %d requests, want 3", n)
	}
}

func TestGatewayLimiterSpacesRequests(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	tabOf(g).rps = 20 // 50 ms apart
	var wg sync.WaitGroup
	for i := 1; i <= 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = g.Get(context.Background(), fmt.Sprintf("%s%s/meetings/R/V%d/races/1?jurisdiction=NSW", tabOf(g).root, today(), i), 0, false)
		}()
	}
	wg.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.times) != 5 {
		t.Fatalf("%d requests", len(f.times))
	}
	if span := f.times[4].Sub(f.times[0]); span < 180*time.Millisecond {
		t.Fatalf("5 requests spanned only %s at 20/s, want at least 200ms", span)
	}
}

func TestGatewayBreakerOpensOn403AndServesStale(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	tabOf(g).listingTTL = 20 * time.Millisecond
	u := tabOf(g).root + today() + "/meetings"
	if _, err := g.Get(context.Background(), u, 0, false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	f.setStatus(403)
	res, err := g.Get(context.Background(), u, 0, false)
	if err != nil || !res.Stale {
		t.Fatalf("want stale copy after 403, got %+v %v", res, err)
	}
	hits := f.hits.Load()
	for i := 0; i < 10; i++ {
		res, err = g.Get(context.Background(), u, 0, false)
		if err != nil || !res.Stale {
			t.Fatalf("breaker open: want stale copy, got %+v %v", res, err)
		}
	}
	if f.hits.Load() != hits {
		t.Fatalf("TAB was called %d more times while the breaker was open", f.hits.Load()-hits)
	}
	if !g.Status().Paused {
		t.Fatal("status should say paused")
	}
}

func TestGatewayBreakerOpensAfterRepeated5xxAndRecovers(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	g.backoffBase = 60 * time.Millisecond
	f.setStatus(503)
	for i := 0; i < gwBreakAfter; i++ {
		if _, err := g.Get(context.Background(), fmt.Sprintf("%s%s/meetings/R/V%d/races/1", tabOf(g).root, today(), i), 0, false); err == nil {
			t.Fatal("want an error")
		}
	}
	if !g.Status().Paused {
		t.Fatal("breaker should be open after repeated failures")
	}
	time.Sleep(80 * time.Millisecond)
	f.setStatus(200)
	if _, err := g.Get(context.Background(), tabOf(g).root+today()+"/meetings", 0, false); err != nil {
		t.Fatalf("should recover after the backoff: %v", err)
	}
	if g.Status().Paused {
		t.Fatal("a success closes the breaker")
	}
}

func TestGatewayRemembersNotFound(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	f.setStatus(404)
	u := tabOf(g).root + today() + "/meetings/R/XXX/races/9"
	for i := 0; i < 5; i++ {
		_, _ = g.Get(context.Background(), u, 0, false)
	}
	if n := f.hits.Load(); n != 1 {
		t.Fatalf("a 404 race was asked for %d times, want 1", n)
	}
	if g.Status().Paused {
		t.Fatal("a 404 must not open the breaker")
	}
}

// A race's time to live comes from the question alone (design step 7): whatever the race says (far, about to jump, closed, paid, unreadable), the copy is kept
// gwRaceTTL; a race of a day long gone is kept long, as before. A caller that wants a race fresher asks (TestGatewayRefetchesAfterTTLAndMaxAge).
func TestRaceTTLReadsNoAnswer(t *testing.T) {
	now := time.Now()
	up := newTabUpstream("https://tab.example/v1/tab-info-service/racing/dates/", "NSW", 4, 0)
	race := "https://tab.example/v1/tab-info-service/racing/dates/" + now.UTC().Format("2006-01-02") + "/meetings/R/RKE/races/3"
	mk := func(status string, start time.Duration, results string) []byte {
		return []byte(fmt.Sprintf(`{"raceStatus":%q,"raceStartTime":%q,"results":%s}`, status, now.Add(start).UTC().Format(time.RFC3339), results))
	}
	for name, body := range map[string][]byte{
		"far":         mk("Normal", 5*time.Hour, "[]"),
		"near":        mk("Normal", 5*time.Minute, "[]"),
		"just closed": mk("Closed", -time.Minute, "[]"),
		"paying":      mk("Paying", -10*time.Minute, `[[1]]`),
		"not cached":  nil,
		"garbage":     []byte("nope"),
	} {
		if got := up.TTL(race, body, now); got != gwRaceTTL {
			t.Errorf("%s: ttl %s, want %s whatever the race says", name, got, gwRaceTTL)
		}
	}
	old := "https://tab.example/v1/tab-info-service/racing/dates/" + now.UTC().AddDate(0, 0, -5).Format("2006-01-02") + "/meetings/R/RKE/races/3"
	if got := up.TTL(old, nil, now); got != gwOldDataTTL {
		t.Errorf("a race five days ago: %s, want %s", got, gwOldDataTTL)
	}
}

func TestReadEndpoint(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	srv := httptest.NewServer(testHub(g).Handler())
	defer srv.Close()
	get := func(path, key string) (*http.Response, string) {
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		if key != "" {
			req.Header.Set("x-gateway-key", key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	meetings := gwPrefix + "/dates/" + today() + "/meetings"

	if r, _ := get(meetings, ""); r.StatusCode != 403 {
		t.Errorf("no key: %d, want 403", r.StatusCode)
	}
	if r, _ := get(meetings, "wrong"); r.StatusCode != 403 {
		t.Errorf("wrong key: %d, want 403", r.StatusCode)
	}
	for _, p := range []string{gwPrefix + "/other", gwPrefix + "/dates/../../x"} {
		if r, _ := get(p, "k"); r.StatusCode != 404 {
			t.Errorf("%s: %d, want 404", p, r.StatusCode)
		}
	}

	for i := 0; i < 30; i++ {
		r, body := get(meetings, "k")
		if r.StatusCode != 200 {
			t.Fatalf("read %d: %d %s", i, r.StatusCode, body)
		}
		if r.Header.Get("x-data-age-ms") == "" {
			t.Fatal("missing x-data-age-ms")
		}
		// links in the body point at the gateway, not at the upstream
		if strings.Contains(body, f.srv.URL) || !strings.Contains(body, srv.URL+gwPrefix) {
			t.Fatalf("links not rewritten: %s", body)
		}
	}
	if n := f.hits.Load(); n != 1 {
		t.Fatalf("30 reads made %d TAB requests, want 1", n)
	}

	// A far-off date that was never collected is not fetched.
	far := time.Now().UTC().AddDate(0, 0, 30).Format("2006-01-02")
	if r, _ := get(gwPrefix+"/dates/"+far+"/meetings", "k"); r.StatusCode != 404 {
		t.Errorf("far date: %d, want 404", r.StatusCode)
	}
	if n := f.hits.Load(); n != 1 {
		t.Fatalf("a far date caused a TAB request (%d total)", n)
	}

	// TAB is down and nothing is cached: 502, not a hang.
	f.setStatus(503)
	if r, _ := get(gwPrefix+"/dates/"+today()+"/meetings/R/ABC/races/3", "k"); r.StatusCode != 502 {
		t.Errorf("TAB down, uncached: %d, want 502", r.StatusCode)
	}
}

func TestReadEndpointServesStaleWhileTABIsDown(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	tabOf(g).listingTTL = 20 * time.Millisecond
	srv := httptest.NewServer(testHub(g).Handler())
	defer srv.Close()
	path := srv.URL + gwPrefix + "/dates/" + today() + "/meetings"
	do := func() *http.Response {
		req, _ := http.NewRequest("GET", path, nil)
		req.Header.Set("x-gateway-key", "k")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	do()
	f.setStatus(503)
	time.Sleep(40 * time.Millisecond)
	r := do()
	if r.StatusCode != 200 || r.Header.Get("x-data-stale") != "1" {
		t.Fatalf("want 200 stale, got %d stale=%q", r.StatusCode, r.Header.Get("x-data-stale"))
	}
}

func TestReadEndpointMaxAge(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	srv := httptest.NewServer(testHub(g).Handler())
	defer srv.Close()
	get := func(maxAge string) *http.Response {
		req, _ := http.NewRequest("GET", srv.URL+gwPrefix+"/dates/"+today()+"/meetings/R/ABC/races/3", nil)
		req.Header.Set("x-gateway-key", "k")
		if maxAge != "" {
			req.Header.Set("x-max-age-ms", maxAge)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	get("")
	get("10") // clamped to the 2 s minimum: the copy is younger, so no new request
	if n := f.hits.Load(); n != 1 {
		t.Fatalf("young copy with max-age: %d requests, want 1", n)
	}
	// Make the cached copy old, then ask for fresh data.
	g.mu.Lock()
	for _, e := range g.mem {
		e.at = e.at.Add(-10 * time.Second)
	}
	g.mu.Unlock()
	r := get("3000")
	if n := f.hits.Load(); n != 2 {
		t.Fatalf("old copy with max-age: %d requests, want 2", n)
	}
	if age := r.Header.Get("x-data-age-ms"); age == "" || len(age) > 4 {
		t.Fatalf("age after refresh = %q, want small", age)
	}
	// TAB down: the old copy comes back with its real age instead of an error.
	g.mu.Lock()
	for _, e := range g.mem {
		e.at = e.at.Add(-10 * time.Second)
	}
	g.mu.Unlock()
	f.setStatus(503)
	r = get("3000")
	if r.StatusCode != 200 || len(r.Header.Get("x-data-age-ms")) < 5 {
		t.Fatalf("TAB down: status %d age %q, want 200 with the old copy's age", r.StatusCode, r.Header.Get("x-data-age-ms"))
	}
}

// The feed follows TAB's own links, which carry ?jurisdiction=; the endpoint must
// use the same URLs so they share a cached copy.
func TestReadEndpointSharesCacheWithTheFeedsURLs(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	srv := httptest.NewServer(testHub(g).Handler())
	defer srv.Close()
	feedURLs := []string{
		tabOf(g).root + "?jurisdiction=NSW",
		tabOf(g).root + today() + "/meetings?jurisdiction=NSW",
		tabOf(g).root + today() + "/meetings/R/RKE/races/1?jurisdiction=NSW",
	}
	for _, u := range feedURLs {
		if _, err := g.Get(context.Background(), u, 0, false); err != nil {
			t.Fatal(err)
		}
	}
	hits := f.hits.Load()
	for _, p := range []string{"/dates", "/dates/", "/dates/" + today() + "/meetings", "/dates/" + today() + "/meetings/R/RKE/races/1"} {
		req, _ := http.NewRequest("GET", srv.URL+gwPrefix+p, nil)
		req.Header.Set("x-gateway-key", "k")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	if f.hits.Load() != hits {
		t.Fatalf("the endpoint made %d TAB requests for data the feed had already fetched", f.hits.Load()-hits)
	}
}

func TestSweepDropsOldCopiesAndTheyReloadFromTheCache(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	ctx := context.Background()
	oldURL := tabOf(g).root + today() + "/meetings/R/OLD/races/1"
	newURL := tabOf(g).root + today() + "/meetings/R/NEW/races/1"
	for _, u := range []string{oldURL, newURL} {
		if _, err := g.Get(ctx, u, 0, false); err != nil {
			t.Fatal(err)
		}
	}
	// Make one copy a day and a half old, and remember a 404 from long ago.
	g.mu.Lock()
	g.mem[cacheKey(oldURL)].at = time.Now().Add(-36 * time.Hour)
	g.missing["gone"] = time.Now().Add(-time.Hour)
	g.missing["recent"] = time.Now()
	g.mu.Unlock()

	if n := g.sweep(time.Now()); n != 1 {
		t.Fatalf("dropped %d copies, want 1", n)
	}
	g.mu.Lock()
	_, hasOld := g.mem[cacheKey(oldURL)]
	_, hasNew := g.mem[cacheKey(newURL)]
	_, hasGone := g.missing["gone"]
	_, hasRecent := g.missing["recent"]
	g.mu.Unlock()
	if hasOld || !hasNew || hasGone || !hasRecent {
		t.Fatalf("after the sweep: old=%v new=%v expired404=%v recent404=%v", hasOld, hasNew, hasGone, hasRecent)
	}

	// Asked for again, the dropped copy comes back from the persistent cache without a request to TAB.
	hits := f.hits.Load()
	if _, ok := g.Peek(ctx, oldURL); !ok {
		t.Fatal("the dropped copy should reload from the cache")
	}
	if f.hits.Load() != hits {
		t.Fatal("reloading from the cache must not call TAB")
	}
	g.mu.Lock()
	reloaded := len(g.mem)
	g.mu.Unlock()
	if reloaded != 2 {
		t.Fatalf("%d copies in memory after reloading, want 2", reloaded)
	}
}

func TestSweepKeepsMemoryUnderTheCap(t *testing.T) {
	g := testGateway(t, newFakeTAB(t))
	now := time.Now()
	g.mu.Lock()
	for i := 0; i < 5; i++ {
		// 100 MB each, one hour apart: only the newest two fit in 256 MB.
		g.mem[fmt.Sprintf("k%d", i)] = &gwEntry{body: make([]byte, 100<<20), at: now.Add(-time.Duration(5-i) * time.Hour)}
	}
	g.mu.Unlock()
	if n := g.sweep(now); n != 3 {
		t.Fatalf("dropped %d, want 3", n)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.mem["k4"]; !ok {
		t.Fatal("the newest copy must stay")
	}
	if _, ok := g.mem["k0"]; ok {
		t.Fatal("the oldest copy must go first")
	}
}

// A race's form (the mounting yard's whole-field form) ends .../races/N/form, so it is not a race detail, and it changes slowly. It used to fall through
// to the 20 s default, however long the caller said it could be kept (a maxAge only ever shortens a time to live), so every mounting yard race asked TAB
// for it every 20 s. It has its own, longer time to live.
func TestFormLinkHasItsOwnLongTTL(t *testing.T) {
	g := testGateway(t, newFakeTAB(t))
	now := time.Now()
	form := tabOf(g).root + today() + "/meetings/R/RKE/races/3/form?jurisdiction=NSW"
	if got := g.up.TTL(form, nil, now); got != gwFormTTL {
		t.Fatalf("a race's form: ttl %s, want %s", got, gwFormTTL)
	}
	old := tabOf(g).root + now.AddDate(0, 0, -5).Format("2006-01-02") + "/meetings/R/RKE/races/3/form?jurisdiction=NSW"
	if got := g.up.TTL(old, nil, now); got != gwOldDataTTL {
		t.Fatalf("an old day's form: ttl %s, want %s", got, gwOldDataTTL)
	}
	// What was not changed: a race's detail has its own time to live (gwRaceTTL, TestRaceTTLReadsNoAnswer), and any other link the 20 s.
	race := tabOf(g).root + today() + "/meetings/R/RKE/races/3"
	if got := g.up.TTL(race, nil, now); got != gwRaceTTL {
		t.Fatalf("a race not cached yet: ttl %s, want %s", got, gwRaceTTL)
	}
	other := tabOf(g).root + today() + "/meetings/R/RKE/races/3/exacta/approximates"
	if got := g.up.TTL(other, nil, now); got != gwNearTTL {
		t.Fatalf("another link: ttl %s, want %s", got, gwNearTTL)
	}
}

// The same, as the feed asks: past the 20 s default, with the 10 minute maxAge it uses, the form is answered from the cache, not fetched again.
// formMaxAge is how old a form the graphics server will accept (server/form.go); here it stands for a caller that asks for a long maxAge.
const formMaxAge = 10 * time.Minute

func TestFormIsNotRefetchedAfterTheDefaultTTL(t *testing.T) {
	old := gwNearTTL
	gwNearTTL = 30 * time.Millisecond
	defer func() { gwNearTTL = old }()
	f := newFakeTAB(t)
	g := testGateway(t, f)
	u := tabOf(g).root + today() + "/meetings/R/RKE/races/3/form?jurisdiction=NSW"
	for i := 0; i < 3; i++ {
		if _, err := g.Get(context.Background(), u, formMaxAge, false); err != nil {
			t.Fatal(err)
		}
		time.Sleep(60 * time.Millisecond)
	}
	if n := f.hits.Load(); n != 1 {
		t.Fatalf("3 reads past the default time to live made %d TAB requests, want 1", n)
	}
}

// A caller that hangs up mid-request is not the API failing: enough of them must not open the breaker.
func TestGatewayBreakerIgnoresCallersWhoGaveUp(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < gwBreakAfter+2; i++ {
		// Every call fails on the cancelled context; those errors are the point.
		_, _ = g.Get(ctx, fmt.Sprintf("%s%s/meetings/R/V%d/races/1", tabOf(g).root, today(), i), 0, false)
	}
	if g.Status().Paused {
		t.Fatal("the breaker opened because callers gave up")
	}
}

// A caller whose time runs out while it waits in our own limiter has not asked the upstream anything: that is not a failure of the upstream, so any number of them must not
// open the breaker (they did, as the DigiAPI's calls were paused for ten minutes after "context deadline exceeded").
func TestGatewayBreakerIgnoresDeadlinesInTheQueue(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	// Take the next slots far into the future, as a long queue does.
	g.mu.Lock()
	g.limiter("").next = time.Now().Add(time.Hour)
	g.mu.Unlock()
	for i := 0; i < gwBreakAfter+2; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		_, err := g.Get(ctx, fmt.Sprintf("%s%s/meetings/R/V%d/races/1", tabOf(g).root, today(), i), 0, false)
		cancel()
		if err == nil {
			t.Fatal("it should have run out of time in the queue")
		}
	}
	if g.Status().Paused {
		t.Fatal("the breaker opened because callers ran out of time in our own queue")
	}
	if f.hits.Load() != 0 {
		t.Errorf("the upstream was asked %d times", f.hits.Load())
	}
	if g.Backlog("", PriorityWarm) < 59*time.Minute {
		t.Errorf("backlog %v", g.Backlog("", PriorityWarm))
	}
}
