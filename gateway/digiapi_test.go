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
	u, _, ok = d.Resolve("/rundown", "before=20&after=20&date=2026-10-26&tabState=NSW&server=a", ScopeFull, time.Now())
	if !ok || u != "https://digi.example/rundown?after=20&before=20&date=2026-10-26&server=a&tabState=NSW" {
		t.Errorf("rundown: %q %v", u, ok)
	}
	if _, _, ok := d.Resolve("/meetings", "date=2026-10-26", ScopeRead, time.Now()); ok {
		t.Error("a reader should not be served")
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
