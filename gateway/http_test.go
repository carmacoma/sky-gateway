package main

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type reply struct {
	*http.Response
	body string
}

// request makes a GET to srv with the given key and extra headers.
func request(t *testing.T, srv *httptest.Server, path, key string, headers map[string]string) reply {
	t.Helper()
	req, _ := http.NewRequest("GET", srv.URL+path, nil)
	if key != "" {
		req.Header.Set("x-gateway-key", key)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return reply{resp, string(b)}
}

func TestHealthzNeedsNoKeyButNothingElseDoes(t *testing.T) {
	g := testGateway(t, newFakeTAB(t))
	srv := httptest.NewServer(testHub(g).Handler())
	defer srv.Close()
	if r := request(t, srv, "/healthz", "", nil); r.StatusCode != 200 {
		t.Errorf("/healthz: %d", r.StatusCode)
	}
	for _, p := range []string{"/gateway/status", gwPrefix + "/dates"} {
		if r := request(t, srv, p, "", nil); r.StatusCode != 403 {
			t.Errorf("%s without a key: %d, want 403", p, r.StatusCode)
		}
	}
	req, _ := http.NewRequest("POST", srv.URL+gwPrefix+"/dates", nil)
	req.Header.Set("x-gateway-key", "k")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 405 {
		t.Errorf("POST: %d, want 405", resp.StatusCode)
	}
}

func TestUnknownUpstreamIsNotFound(t *testing.T) {
	g := testGateway(t, newFakeTAB(t))
	srv := httptest.NewServer(testHub(g).Handler())
	defer srv.Close()
	if r := request(t, srv, "/weather/v1/today", "k", nil); r.StatusCode != 404 || !strings.Contains(r.body, "no such upstream") {
		t.Errorf("unknown upstream: %d %s", r.StatusCode, r.body)
	}
}

// A reader gets the paths written for readers; a full caller gets anything under the API, with its own query.
func TestScopes(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	srv := httptest.NewServer(testHub(g).Handler())
	defer srv.Close()
	form := gwPrefix + "/dates/" + today() + "/meetings/R/RKE/races/1/form"
	if r := request(t, srv, form, "k", nil); r.StatusCode != 404 {
		t.Errorf("a reader asked for a form: %d, want 404", r.StatusCode)
	}
	if r := request(t, srv, form, "full", nil); r.StatusCode != 200 {
		t.Errorf("a full caller asked for a form: %d %s", r.StatusCode, r.body)
	}
	// The full caller's own jurisdiction is passed on, and is a copy of its own.
	before := f.hits.Load()
	race := gwPrefix + "/dates/" + today() + "/meetings/R/RKE/races/1"
	request(t, srv, race+"?jurisdiction=VIC", "full", nil)
	request(t, srv, race+"?jurisdiction=VIC", "full", nil)
	request(t, srv, race+"?jurisdiction=QLD", "full", nil)
	if n := f.hits.Load() - before; n != 2 {
		t.Errorf("two jurisdictions made %d TAB requests, want 2", n)
	}
	// A path that could climb out, or is not under /dates, is refused even for a full caller.
	for _, p := range []string{gwPrefix + "/dates/../secret", gwPrefix + "/other", "/tab/v1/other-service/x"} {
		if r := request(t, srv, p, "full", nil); r.StatusCode != 404 {
			t.Errorf("%s: %d, want 404", p, r.StatusCode)
		}
	}
	// A full caller may ask about a date a reader may not (the day picker lets a controller choose a later day).
	far := time.Now().UTC().AddDate(0, 0, 30).Format("2006-01-02")
	if r := request(t, srv, gwPrefix+"/dates/"+far+"/meetings", "k", nil); r.StatusCode != 404 {
		t.Errorf("a reader asked for a far date: %d, want 404", r.StatusCode)
	}
	if r := request(t, srv, gwPrefix+"/dates/"+far+"/meetings", "full", nil); r.StatusCode != 200 {
		t.Errorf("a full caller asked for a far date: %d, want 200", r.StatusCode)
	}
}

func TestFreshAndForceHeaders(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	tabOf(g).listingTTL = 40 * time.Millisecond
	srv := httptest.NewServer(testHub(g).Handler())
	defer srv.Close()
	meetings := gwPrefix + "/dates/" + today() + "/meetings"

	r := request(t, srv, meetings, "full", map[string]string{"x-gateway-fresh": "ttl"})
	if r.StatusCode != 200 || r.Header.Get("x-data-fetched") != "1" {
		t.Fatalf("first read: %d fetched=%q", r.StatusCode, r.Header.Get("x-data-fetched"))
	}
	r = request(t, srv, meetings, "full", map[string]string{"x-gateway-fresh": "ttl"})
	if r.Header.Get("x-data-fetched") != "" || f.hits.Load() != 1 {
		t.Fatalf("a fresh copy was fetched again (hits %d)", f.hits.Load())
	}
	// Past its time to live a "ttl" read waits for a new copy; a plain read would have been answered from the old one.
	time.Sleep(60 * time.Millisecond)
	r = request(t, srv, meetings, "full", map[string]string{"x-gateway-fresh": "ttl"})
	if r.Header.Get("x-data-fetched") != "1" || f.hits.Load() != 2 {
		t.Fatalf("an old copy was not refreshed for a ttl read (hits %d)", f.hits.Load())
	}
	// Force refreshes a fresh copy, but not more often than the minimum gap, and not for a reader.
	old := gwMinRefetch
	gwMinRefetch = time.Millisecond
	defer func() { gwMinRefetch = old }()
	tabOf(g).listingTTL = time.Hour
	time.Sleep(10 * time.Millisecond)
	request(t, srv, meetings, "full", map[string]string{"x-gateway-force": "1"})
	if f.hits.Load() != 3 {
		t.Fatalf("force made no request (hits %d)", f.hits.Load())
	}
	request(t, srv, meetings, "k", map[string]string{"x-gateway-force": "1"})
	if f.hits.Load() != 3 {
		t.Fatalf("a reader forced a refresh (hits %d)", f.hits.Load())
	}
}

func TestStaleCopyCarriesTheReason(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	tabOf(g).listingTTL = 20 * time.Millisecond
	srv := httptest.NewServer(testHub(g).Handler())
	defer srv.Close()
	meetings := gwPrefix + "/dates/" + today() + "/meetings"
	request(t, srv, meetings, "full", map[string]string{"x-gateway-fresh": "ttl"})
	f.setStatus(503)
	time.Sleep(40 * time.Millisecond)
	r := request(t, srv, meetings, "full", map[string]string{"x-gateway-fresh": "ttl"})
	if r.StatusCode != 200 || r.Header.Get("x-data-stale") != "1" || !strings.Contains(r.Header.Get("x-data-error"), "503") {
		t.Fatalf("want 200, stale, with the reason: %d stale=%q error=%q", r.StatusCode, r.Header.Get("x-data-stale"), r.Header.Get("x-data-error"))
	}
	if strings.ContainsAny(r.Header.Get("x-data-error"), "\r\n") {
		t.Fatal("the reason is not one line")
	}
}

func TestCacheOnlyServesTheCacheAndNeverCallsTheUpstream(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	h := testHub(g)
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()
	meetings := gwPrefix + "/dates/" + today() + "/meetings"
	request(t, srv, meetings, "full", nil) // one live read fills the cache
	h.cacheOnly = true
	hits := f.hits.Load()
	if r := request(t, srv, meetings, "full", map[string]string{"x-gateway-fresh": "ttl"}); r.StatusCode != 200 {
		t.Errorf("cached, cache only: %d", r.StatusCode)
	}
	if r := request(t, srv, gwPrefix+"/dates/"+today()+"/meetings/R/NEW/races/1", "full", nil); r.StatusCode != 404 {
		t.Errorf("not cached, cache only: %d, want 404", r.StatusCode)
	}
	if f.hits.Load() != hits {
		t.Errorf("cache only made %d upstream requests", f.hits.Load()-hits)
	}
	// A full caller's forced refresh is the one thing that still reaches the upstream.
	old := gwMinRefetch
	gwMinRefetch = time.Millisecond
	defer func() { gwMinRefetch = old }()
	time.Sleep(10 * time.Millisecond)
	request(t, srv, meetings, "full", map[string]string{"x-gateway-force": "1"})
	if f.hits.Load() != hits+1 {
		t.Errorf("a forced refresh made %d requests, want 1", f.hits.Load()-hits)
	}
}

func TestStatusEndpoint(t *testing.T) {
	g := testGateway(t, newFakeTAB(t))
	srv := httptest.NewServer(testHub(g).Handler())
	defer srv.Close()
	request(t, srv, gwPrefix+"/dates/"+today()+"/meetings", "k", nil)
	r := request(t, srv, "/gateway/status", "k", nil)
	if r.StatusCode != 200 || !strings.Contains(r.body, `"tab"`) || !strings.Contains(r.body, `"upstreamRequests":1`) {
		t.Fatalf("status: %d %s", r.StatusCode, r.body)
	}
}

func TestMetricsEndpoint(t *testing.T) {
	g := testGateway(t, newFakeTAB(t))
	srv := httptest.NewServer(testHub(g).Handler())
	defer srv.Close()
	request(t, srv, gwPrefix+"/dates/"+today()+"/meetings", "k", nil)
	if r := request(t, srv, "/metrics", "wrong", nil); r.StatusCode != 403 {
		t.Errorf("metrics without a valid key: %d", r.StatusCode)
	}
	r := request(t, srv, "/metrics", "k", nil)
	for _, want := range []string{
		"# TYPE gfx_gateway_upstream_requests_total counter",
		`gfx_gateway_upstream_requests_total{upstream="tab"} 1`,
		`gfx_gateway_paused{upstream="tab"} 0`,
		"gfx_gateway_goroutines ",
		"gfx_gateway_uptime_seconds ",
	} {
		if r.StatusCode != 200 || !strings.Contains(r.body, want) {
			t.Errorf("metrics: %d, missing %q in:\n%s", r.StatusCode, want, r.body)
		}
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain; version=0.0.4") {
		t.Errorf("content type %q", ct)
	}
}

func TestPublicBaseIsUsedForLinks(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	h := testHub(g)
	h.publicBase = "https://gateway.example"
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()
	r := request(t, srv, gwPrefix+"/dates/"+today()+"/meetings", "k", nil)
	if !strings.Contains(r.body, "https://gateway.example/tab/v1/tab-info-service/racing") || strings.Contains(r.body, f.srv.URL) {
		t.Fatalf("links: %s", r.body)
	}
}

// The upstream's definite answer for one URL (a 401 page, a 400 query) reaches the caller as that code, not as a 502; the answer says
// which API it came from.
func TestRejectionsPassThroughAndOriginIsNamed(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	srv := httptest.NewServer(testHub(g).Handler())
	defer srv.Close()
	p := gwPrefix + "/dates/" + today() + "/meetings"
	if r := request(t, srv, p, "k", nil); r.StatusCode != 200 || r.Header.Get("x-data-origin") != strings.TrimPrefix(f.srv.URL, "http://") {
		t.Errorf("origin: %d %q", r.StatusCode, r.Header.Get("x-data-origin"))
	}
	f.setStatus(401)
	if r := request(t, srv, gwPrefix+"/dates/"+today()+"/meetings?x=1", "full", nil); r.StatusCode != 401 {
		t.Errorf("a 401 from the upstream: %d, want 401", r.StatusCode)
	}
	f.setStatus(500)
	if r := request(t, srv, gwPrefix+"/dates/"+today()+"/meetings?x=2", "full", nil); r.StatusCode != 502 {
		t.Errorf("a 500 with nothing cached: %d, want 502", r.StatusCode)
	}
}

// A full caller may ask for a path with parentheses (a futures market, an overseas venue named with its country): the request reaches TAB.
func TestParenthesesInAPathReachTheUpstream(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	srv := httptest.NewServer(testHub(g).Handler())
	defer srv.Close()
	p := gwPrefix + "/dates/" + today() + "/meetings/R/Racing%20Futures/races/Golden%20Eagle%20(All%20In)?fixedOdds=true"
	before := f.hits.Load()
	request(t, srv, p, "full", nil)
	if f.hits.Load() == before {
		t.Error("the gateway refused a path with parentheses for a full caller")
	}
	before = f.hits.Load()
	request(t, srv, p, "k", nil)
	if f.hits.Load() != before {
		t.Error("a reader's request for such a path reached TAB")
	}
}

func TestTheHTTPServerHasLimits(t *testing.T) {
	srv := newHTTPServer(":0", http.NotFoundHandler())
	if srv.ReadHeaderTimeout == 0 || srv.ReadTimeout == 0 || srv.WriteTimeout == 0 || srv.IdleTimeout == 0 || srv.MaxHeaderBytes == 0 {
		t.Errorf("a limit is missing: %+v", srv)
	}
	if srv.WriteTimeout < 60*time.Second {
		t.Errorf("the write timeout (%s) must be longer than a request can wait for the upstream (40 s)", srv.WriteTimeout)
	}
}

// A client that connects and says nothing, or sends its request line and then stalls, is cut off; a request with a huge header is refused.
func TestASlowOrOversizedClientIsCutOff(t *testing.T) {
	g := testGateway(t, newFakeTAB(t))
	srv := newHTTPServer("127.0.0.1:0", testHub(g).Handler())
	srv.ReadHeaderTimeout = 300 * time.Millisecond
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }() // Serve returns ErrServerClosed when the test closes the server
	defer srv.Close()

	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = c.Write([]byte("GET /healthz HTTP/1.1\r\nHost: x\r\n")) // the headers never finish
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	start := time.Now()
	if _, err := io.ReadAll(c); err != nil && !errors.Is(err, io.EOF) {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			t.Fatal("a client that stalls in its headers was not cut off")
		}
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("the stalled client was held for %s", time.Since(start))
	}

	big, err := http.NewRequest("GET", "http://"+ln.Addr().String()+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	big.Header.Set("x-padding", strings.Repeat("a", 64<<10))
	resp, err := http.DefaultClient.Do(big)
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
			t.Errorf("a 64 KB header got %d, want 431", resp.StatusCode)
		}
	}
}
