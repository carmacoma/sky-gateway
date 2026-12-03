package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestSilksUpstreamResolvesOnlyPictures(t *testing.T) {
	s := newSilksUpstream("https://silks.example/ignored?x=1", time.Hour, 5)
	if s == nil || s.Name() != "silks" {
		t.Fatalf("upstream %+v", s)
	}
	u, _, ok := s.Resolve("/JC52131185.png", "evil=1", ScopeRead, time.Now())
	if !ok || u != "https://silks.example/silks/JC52131185.png" {
		t.Errorf("resolved %q %v", u, ok)
	}
	for _, p := range []string{"/", "/JC.png", "/jc1.png", "/JC12.jpg", "/JC1234567890123.png", "/JC1/../x.png", "/x/JC1.png", "/JC1.png/more"} {
		if _, _, ok := s.Resolve(p, "", ScopeFull, time.Now()); ok {
			t.Errorf("%q should not be served", p)
		}
	}
	for _, bad := range []string{"", "ftp://x", "not a url", "/silks"} {
		if newSilksUpstream(bad, time.Hour, 1) != nil {
			t.Errorf("%q should be refused", bad)
		}
	}
}

// Through the hub with no key: the picture is fetched once and then comes from the copy, with the right headers; a code the host does not have is a 404 that
// is remembered; something that is not a PNG is a 502; a path that is not a picture is refused.
func TestSilksAreServedWithoutAKeyAndKept(t *testing.T) {
	var hits, misses atomic.Int64
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/silks/JC111.png":
			hits.Add(1)
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(append(append([]byte{}, pngSignature...), 1, 2, 3))
		case "/silks/JC222.png":
			_, _ = w.Write([]byte("<html>not a picture</html>"))
		default:
			misses.Add(1)
			http.NotFound(w, r)
		}
	}))
	defer host.Close()
	up := newSilksUpstream(host.URL, time.Hour, 100)
	h := NewHub([]Client{{Name: "server", Key: "server-key-0123456789", Scope: ScopeFull}}, "", false)
	h.Add(up, NewEngine(up, &memStore{}))
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()
	get := func(method, path string) (*http.Response, []byte) {
		req, _ := http.NewRequest(method, srv.URL+path, nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res, b
	}

	for i := 0; i < 3; i++ {
		res, b := get("GET", "/silks/JC111.png")
		if res.StatusCode != 200 || res.Header.Get("Content-Type") != "image/png" || len(b) != len(pngSignature)+3 {
			t.Fatalf("ask %d: %d %q %d bytes", i, res.StatusCode, res.Header.Get("Content-Type"), len(b))
		}
		if res.Header.Get("Cache-Control") != "public, max-age=86400" || res.Header.Get("Access-Control-Allow-Origin") != "*" {
			t.Errorf("headers: %v", res.Header)
		}
	}
	if hits.Load() != 1 {
		t.Errorf("the host was asked %d times for one picture", hits.Load())
	}
	if res, b := get("HEAD", "/silks/JC111.png"); res.StatusCode != 200 || len(b) != 0 || res.Header.Get("Content-Length") == "" {
		t.Errorf("HEAD: %d, %d bytes", res.StatusCode, len(b))
	}
	for i := 0; i < 3; i++ {
		if res, _ := get("GET", "/silks/JC333.png"); res.StatusCode != 404 {
			t.Errorf("a code the host does not have: %d", res.StatusCode)
		}
	}
	if misses.Load() != 1 {
		t.Errorf("the host was asked %d times for a missing picture (one is enough)", misses.Load())
	}
	if res, _ := get("GET", "/silks/JC222.png"); res.StatusCode != 502 {
		t.Errorf("not a PNG: %d", res.StatusCode)
	}
	for _, p := range []string{"/silks/", "/silks/JC1.jpg", "/silks/JCabc.png"} {
		if res, _ := get("GET", p); res.StatusCode != 404 {
			t.Errorf("%s: %d", p, res.StatusCode)
		}
	}
	if res, _ := get("GET", "/silks/../tab/x"); res.StatusCode != 403 {
		t.Errorf("a path that climbs out to another upstream still needs a key: %d", res.StatusCode)
	}
	if res, _ := get("POST", "/silks/JC111.png"); res.StatusCode != 405 {
		t.Errorf("POST: %d", res.StatusCode)
	}
}

// A client that tries code after code (the path needs no key) uses the budget of codes the host does not have, and is then refused without the host being asked; a picture that
// is already kept is still served, and the budget comes back after a minute.
func TestGuessingSilkCodesIsLimited(t *testing.T) {
	var asked atomic.Int64
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.URL.Path == "/silks/JC1.png" {
			_, _ = w.Write(append(append([]byte{}, pngSignature...), 9))
			return
		}
		http.NotFound(w, r)
	}))
	defer host.Close()
	up := newSilksUpstream(host.URL, time.Hour, 1000)
	h := NewHub([]Client{{Name: "server", Key: "server-key-0123456789", Scope: ScopeFull}}, "", false)
	h.Add(up, NewEngine(up, &memStore{}))
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()
	code := func(path string) int {
		res, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		return res.StatusCode
	}
	if got := code("/silks/JC1.png"); got != 200 {
		t.Fatalf("a real picture: %d", got)
	}
	for i := 0; i < silkMissBudget; i++ {
		if got := code("/silks/JC9" + strconv.Itoa(1000+i) + ".png"); got != 404 {
			t.Fatalf("guess %d: %d, want 404", i, got)
		}
	}
	before := asked.Load()
	if got := code("/silks/JC99999999.png"); got != 429 {
		t.Errorf("after the budget: %d, want 429", got)
	}
	if asked.Load() != before {
		t.Error("the host was asked although the budget was used up")
	}
	if got := code("/silks/JC1.png"); got != 200 {
		t.Errorf("a picture already kept is still served: %d", got)
	}
	if got := code("/silks/JC91000.png"); got != 404 {
		t.Errorf("a code already known to be missing is still a 404, not a 429: %d", got)
	}
	// a minute later the budget is back
	h.silkMiss.mu.Lock()
	for i := range h.silkMiss.recent {
		h.silkMiss.recent[i] = h.silkMiss.recent[i].Add(-2 * silkMissWindow)
	}
	h.silkMiss.mu.Unlock()
	if got := code("/silks/JC77777777.png"); got != 404 {
		t.Errorf("after the window: %d, want 404 (asked again)", got)
	}
}

// TAB's own silk pictures are served with no key at /silks/tab/<name>: fetched once from <TAB root>/silk/<name> and kept, told as the image they are; a picture TAB does
// not have is a 404 that is remembered, a reply that is not an image is a 502, and a name that is not one path segment of the usual characters is refused.
func TestTabSilksAreServedWithoutAKey(t *testing.T) {
	var hits, misses atomic.Int64
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/v1/tab-info-service/racing/silk/PURPLE%2C%20GOLD":
			hits.Add(1)
			_, _ = w.Write(append(append([]byte{}, pngSignature...), 1, 2, 3))
		case "/v1/tab-info-service/racing/silk/STRIPES":
			_, _ = w.Write([]byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg"></svg>`))
		case "/v1/tab-info-service/racing/silk/HTML":
			_, _ = w.Write([]byte("<html>not a picture</html>"))
		default:
			misses.Add(1)
			http.NotFound(w, r)
		}
	}))
	defer host.Close()
	up := newTabSilksUpstream(host.URL+"/v1/tab-info-service/racing/dates/", time.Hour, 100)
	if up == nil || up.Name() != "tabsilks" {
		t.Fatalf("upstream %+v", up)
	}
	h := NewHub([]Client{{Name: "server", Key: "server-key-0123456789", Scope: ScopeFull}}, "", false)
	h.Add(up, NewEngine(up, &memStore{}))
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()
	get := func(path string) (*http.Response, []byte) {
		res, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res, b
	}
	for i := 0; i < 3; i++ {
		res, b := get("/silks/tab/PURPLE%2C%20GOLD")
		if res.StatusCode != 200 || res.Header.Get("Content-Type") != "image/png" || len(b) != len(pngSignature)+3 || res.Header.Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("ask %d: %d %q %d bytes", i, res.StatusCode, res.Header.Get("Content-Type"), len(b))
		}
	}
	if hits.Load() != 1 {
		t.Errorf("TAB was asked %d times for one picture", hits.Load())
	}
	if res, _ := get("/silks/tab/STRIPES"); res.StatusCode != 200 || res.Header.Get("Content-Type") != "image/svg+xml" {
		t.Errorf("an SVG: %d %q", res.StatusCode, res.Header.Get("Content-Type"))
	}
	if res, _ := get("/silks/tab/HTML"); res.StatusCode != 502 {
		t.Errorf("not a picture: %d", res.StatusCode)
	}
	for i := 0; i < 3; i++ {
		if res, _ := get("/silks/tab/GONE"); res.StatusCode != 404 {
			t.Errorf("a silk TAB does not have: %d", res.StatusCode)
		}
	}
	if misses.Load() != 1 {
		t.Errorf("TAB was asked %d times for a missing picture (one is enough)", misses.Load())
	}
	for _, p := range []string{"/silks/tab/", "/silks/tab/a/b", "/silks/tab/..%2Fdates", "/silks/tab/x?y=z%00"} {
		if res, _ := get(p); res.StatusCode == 200 {
			t.Errorf("%s should not be served", p)
		}
	}
	if newTabSilksUpstream("ftp://x", time.Hour, 1) != nil || newTabSilksUpstream("", time.Hour, 1) != nil {
		t.Error("an address that is not http(s) is refused")
	}
}
