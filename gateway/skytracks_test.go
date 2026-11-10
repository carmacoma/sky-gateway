package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSkyTracksServesTheListToAFullCallerOnly(t *testing.T) {
	s := newSkyTracksUpstream("https://dash.example/tracks/getskytracklist?x=1#f", 168*time.Hour)
	if s == nil || s.Name() != "skytracks" || s.RPS() != 1 {
		t.Fatalf("upstream %+v", s)
	}
	for _, p := range []string{"/list", "list", "/list/"} {
		u, cacheOnly, ok := s.Resolve(p, "", ScopeFull, time.Now())
		if !ok || cacheOnly || u != "https://dash.example/tracks/getskytracklist" {
			t.Errorf("%q: %q %v %v (the configured address, with no query or fragment)", p, u, cacheOnly, ok)
		}
	}
	if _, _, ok := s.Resolve("/list", "", ScopeRead, time.Now()); ok {
		t.Error("a reader should not be served")
	}
	for _, c := range []struct{ path, query string }{{"/", ""}, {"/other", ""}, {"/list/extra", ""}, {"/../list", ""}, {"/list", "x=1"}, {"/list", "pos=10"}} {
		if _, _, ok := s.Resolve(c.path, c.query, ScopeFull, time.Now()); ok {
			t.Errorf("%q?%q should not be served", c.path, c.query)
		}
	}
	if got := s.TTL("", nil, time.Now()); got != 168*time.Hour {
		t.Errorf("ttl %v", got)
	}
}

func TestSkyTracksNeedsAnAddressWithAPath(t *testing.T) {
	for _, bad := range []string{"", "dash.example/tracks", "ftp://dash.example/tracks", "https://dash.example", "https://dash.example/"} {
		if newSkyTracksUpstream(bad, time.Hour) != nil {
			t.Errorf("%q should not make an upstream", bad)
		}
	}
}

// Through the gateway: a full key gets the list, a reader does not, a second ask is the cached copy, and a forced ask goes to Sky again.
func TestSkyTracksThroughTheGateway(t *testing.T) {
	var hits atomic.Int64
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/tracks/getskytracklist" || r.URL.RawQuery != "" {
			t.Errorf("Sky was asked for %q", r.URL.String())
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"data":[{"Id":1,"Name":"Aalborg","TrackCode":"AAL","RacingType":"T","BravoCode":"AAL"}],"pos":0,"total_count":1}`))
	}))
	defer api.Close()
	up := newSkyTracksUpstream(api.URL+"/tracks/getskytracklist", 168*time.Hour)
	eng := NewEngine(up, &memStore{})
	h := NewHub([]Client{{Name: "graphics", Key: "graphics-key-0123456789", Scope: ScopeFull}, {Name: "portal", Key: "portal-key-0123456789", Scope: ScopeRead}}, "", false)
	h.Add(up, eng)
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()

	if r := request(t, srv, "/skytracks/list", "portal-key-0123456789", nil); r.StatusCode != 404 || hits.Load() != 0 {
		t.Fatalf("a reader: %d, %d calls", r.StatusCode, hits.Load())
	}
	r := request(t, srv, "/skytracks/list", "graphics-key-0123456789", nil)
	if r.StatusCode != 200 || !strings.Contains(r.body, `"total_count":1`) {
		t.Fatalf("full: %d %s", r.StatusCode, r.body)
	}
	request(t, srv, "/skytracks/list", "graphics-key-0123456789", nil)
	if hits.Load() != 1 {
		t.Errorf("a second ask made %d calls: want the cached copy", hits.Load())
	}
	time.Sleep(2100 * time.Millisecond) // the engine never re-asks sooner than its minimum gap, even forced
	request(t, srv, "/skytracks/list", "graphics-key-0123456789", map[string]string{"x-gateway-force": "1"})
	if hits.Load() != 2 {
		t.Errorf("a forced ask made %d calls in all: want it to go to Sky again", hits.Load())
	}
	if r := request(t, srv, "/skytracks/list?pos=5", "graphics-key-0123456789", nil); r.StatusCode != 404 {
		t.Errorf("a query: %d", r.StatusCode)
	}
}
