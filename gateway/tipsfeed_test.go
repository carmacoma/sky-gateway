package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFeedUpstreamResolvesOnePath(t *testing.T) {
	f := newFeedUpstream("https://sra.example/ott-tips?server=c&legacy=0&asjson=true", 30*time.Second, 1)
	if f == nil || f.Name() != "tipsfeed" {
		t.Fatalf("upstream %+v", f)
	}
	for _, scope := range []Scope{ScopeRead, ScopeFull} {
		u, cacheOnly, ok := f.Resolve("/ott-tips", "server=x&evil=1", scope, time.Now())
		if !ok || cacheOnly || u != "https://sra.example/ott-tips?server=c&legacy=0&asjson=true" {
			t.Errorf("%v: %q %v %v (the caller's query is ignored)", scope, u, cacheOnly, ok)
		}
	}
	for _, p := range []string{"/", "/other", "/ott-tips/extra", "/ott-tips/../x"} {
		if _, _, ok := f.Resolve(p, "", ScopeFull, time.Now()); ok {
			t.Errorf("%q should not be served", p)
		}
	}
	if f.TTL("", nil, time.Now()) != 30*time.Second || string(f.RewriteLinks([]byte("x"), "b")) != "x" {
		t.Error("ttl or links")
	}
	for _, bad := range []string{"", "ftp://x/y", "https://x", "https://x/", "not a url", "/ott-tips"} {
		if newFeedUpstream(bad, time.Second, 1) != nil {
			t.Errorf("%q should be refused", bad)
		}
	}
}

// Through the hub: both kinds of caller get the feed, the caller's query changes nothing, a second ask is served from the copy, and the
// feed is asked with the fixed query.
func TestFeedIsServedAndCached(t *testing.T) {
	var hits atomic.Int64
	var gotQuery atomic.Value
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotQuery.Store(r.URL.RawQuery)
		w.Write([]byte(`[{"Action":"Insert","Type":"Tips","Body":[]}]`))
	}))
	defer feed.Close()

	up := newFeedUpstream(feed.URL+"/ott-tips?server=c&legacy=0&asjson=true", time.Minute, 100)
	eng := NewEngine(up, &memStore{})
	h := NewHub([]Client{{Name: "portal", Key: "portal-key-0123456789", Scope: ScopeRead}}, "", false)
	h.Add(up, eng)
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()

	for i := 0; i < 3; i++ {
		r := request(t, srv, "/tipsfeed/ott-tips?evil=1", "portal-key-0123456789", nil)
		if r.StatusCode != 200 || !strings.Contains(r.body, `"Action":"Insert"`) {
			t.Fatalf("ask %d: %d %s", i, r.StatusCode, r.body)
		}
	}
	if hits.Load() != 1 || gotQuery.Load() != "server=c&legacy=0&asjson=true" {
		t.Errorf("the feed was asked %d times with %q", hits.Load(), gotQuery.Load())
	}
	if r := request(t, srv, "/tipsfeed/other", "portal-key-0123456789", nil); r.StatusCode != 404 {
		t.Errorf("another path: %d", r.StatusCode)
	}
	if r := request(t, srv, "/tipsfeed/ott-tips", "", nil); r.StatusCode != 403 {
		t.Errorf("no key: %d", r.StatusCode)
	}
}
