package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const rasTestSecret = "s3cret-value-never-logged"

func TestRasResolvesOnlyNamedQuestions(t *testing.T) {
	r := newRasUpstream("https://ras.example/query?x=1", 30*time.Second, 2, newRasAuth("DEMO", "", "", ""))
	if r == nil || r.Name() != "ras" || r.RPS() != 2 {
		t.Fatalf("upstream %+v", r)
	}
	id := "cmFzOjE6UmFjZTo0MTA1MzAw"
	u, cacheOnly, ok := r.Resolve("/race", "id="+id+"&evil=1", ScopeFull, time.Now())
	if !ok || cacheOnly {
		t.Fatalf("race: %q %v %v", u, cacheOnly, ok)
	}
	p, _ := url.Parse(u)
	q := p.Query()
	if p.Host != "ras.example" || p.Path != "/query" || q.Get("operationName") != "RasRace" || q.Get("variables") != `{"id":"`+id+`"}` {
		t.Errorf("race URL %q", u)
	}
	if doc := q.Get("query"); !strings.HasPrefix(doc, "query RasRace($id: ID!) { race(id: $id) {") || strings.ContainsAny(doc, "\n\t") || strings.Contains(doc, "  ") {
		t.Errorf("the document should be the named one on one line: %q", doc)
	}
	if strings.Contains(u, "evil") {
		t.Error("an unknown parameter should be dropped")
	}
	again, _, _ := r.Resolve("race/", "evil=2&id="+id, ScopeFull, time.Now())
	if again != u {
		t.Error("the same question should be the same URL, so it is one cache entry")
	}
	u, _, ok = r.Resolve("/meetings", "date=2026-11-09&after=eyJ2IjoyfQ==", ScopeFull, time.Now())
	if p, _ := url.Parse(u); !ok || p.Query().Get("variables") != `{"after":"eyJ2IjoyfQ==","date":"2026-11-09"}` {
		t.Errorf("meetings with a cursor: %q %v", u, ok)
	}
	u, _, ok = r.Resolve("/speedmaps", "date=2026-11-03&codes=THOROUGHBRED,HARNESS&places=AUS-NSW,AUS-Vic", ScopeFull, time.Now())
	if p, _ := url.Parse(u); !ok || p.Query().Get("operationName") != "RasSpeedMaps" ||
		p.Query().Get("variables") != `{"codes":["THOROUGHBRED","HARNESS"],"date":"2026-11-03","places":[{"countryCode":"AUS","region":"NSW"},{"countryCode":"AUS","region":"Vic"}]}` {
		t.Errorf("a day's speed maps: %q %v", u, ok)
	}
	if u, _, ok = r.Resolve("/speedmaps", "date=2026-11-03", ScopeFull, time.Now()); !ok || !strings.Contains(u, "variables=%7B%22date%22%3A%222026-11-03%22%7D") {
		t.Errorf("speed maps with no codes or places (all the account may read): %q %v", u, ok)
	}
	u, _, ok = r.Resolve("/meetingspeedmaps", "id=cmFzOjE6TWVldGluZzo0NzYyMzA", ScopeFull, time.Now())
	if p, _ := url.Parse(u); !ok || p.Query().Get("operationName") != "RasMeetingSpeedMaps" || p.Query().Get("variables") != `{"id":"cmFzOjE6TWVldGluZzo0NzYyMzA"}` {
		t.Errorf("one meeting's speed maps: %q %v", u, ok)
	}
	if _, _, ok := r.Resolve("/meetingspeedmaps", "", ScopeFull, time.Now()); ok {
		t.Error("a meeting's speed maps need its id")
	}
	if _, _, ok := r.Resolve("/meetings", "date=2026-11-09", ScopeRead, time.Now()); ok {
		t.Error("a reader should not be served")
	}
	for _, c := range []struct{ path, query string }{
		{"/", ""}, {"/query", "query={__schema{types{name}}}"}, {"/races", "date=2026-11-09"}, {"/race/x", "id=" + id},
		{"/meetings", ""}, {"/meetings", "date=today"}, {"/meetings", "date=2026-11-09&after=a}b"},
		{"/race", ""}, {"/race", "id=abc"}, {"/race", `id=a"b+c+d`}, {"/running", "id=" + strings.Repeat("A", 200)},
		{"/speedmaps", "codes=THOROUGHBRED"}, {"/speedmaps", "date=2026-11-03&codes=thoroughbred"}, {"/speedmaps", "date=2026-11-03&codes=THOROUGHBRED,"},
		{"/speedmaps", "date=2026-11-03&places=NSW"}, {"/speedmaps", "date=2026-11-03&places=AUS-NSW}"}, {"/speedmaps", `date=2026-11-03&places=AUS-N"W`},
	} {
		if _, _, ok := r.Resolve(c.path, c.query, ScopeFull, time.Now()); ok {
			t.Errorf("%s?%s should be refused", c.path, c.query)
		}
	}
	for _, bad := range []string{"", "ftp://x/query", "not a url", "https://ras.example", "https://ras.example/"} {
		if newRasUpstream(bad, time.Second, 1, newRasAuth("DEMO", "", "", "")) != nil {
			t.Errorf("%q should be refused", bad)
		}
	}
	if newRasUpstream("https://ras.example/query", time.Second, 1, nil) != nil {
		t.Error("an upstream with no way to get a token should be refused")
	}
}

func TestRasAuthNeedsATokenOrAllThreeClientSettings(t *testing.T) {
	if a := newRasAuth(" DEMO ", "", "", ""); a == nil || a.mode() != "fixed token" {
		t.Errorf("fixed: %+v", a)
	}
	if a := newRasAuth("", "https://sso.example/token", "client-1", "secret"); a == nil || a.mode() != "client client-1" {
		t.Errorf("client: %+v", a)
	}
	for _, c := range [][3]string{{"", "id", "secret"}, {"https://sso.example/token", "", "secret"}, {"https://sso.example/token", "id", ""}, {"ftp://sso.example", "id", "secret"}} {
		if newRasAuth("", c[0], c[1], c[2]) != nil {
			t.Errorf("%q should be refused", c)
		}
	}
}

func TestRasSettings(t *testing.T) {
	t.Setenv("GATEWAY_CLIENTS", "graphics:graphics-key-0123456789:full")
	t.Setenv("RAS_URL", "https://ras.example/query")
	if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "RAS_TOKEN") {
		t.Errorf("RAS_URL without a way to get a token: %v", err)
	}
	t.Setenv("RAS_CLIENT_ID", "client-1")
	t.Setenv("RAS_CLIENT_SECRET", rasTestSecret)
	c, err := loadConfig()
	if err != nil || c.Ras.RPS != 2 || c.Ras.TTL != 30*time.Second || c.rasAuth().mode() != "client client-1" || !strings.HasPrefix(c.Ras.TokenURL, "https://sso.dev.racingandsports.com/") {
		t.Errorf("client settings: %v %+v", err, c)
	}
	t.Setenv("RAS_URL", "https://ras.example")
	if _, err := loadConfig(); err == nil || strings.Contains(err.Error(), rasTestSecret) {
		t.Errorf("an endpoint without a path: %v (and the error must not carry the secret)", err)
	}
}

func TestRasTTL(t *testing.T) {
	r := newRasUpstream("https://ras.example/query", 30*time.Second, 2, newRasAuth("DEMO", "", "", ""))
	now := time.Date(2026, 11, 9, 2, 0, 0, 0, time.UTC)
	raceURL, _, _ := r.Resolve("/race", "id=cmFzOjE6UmFjZTo0MTA1MzAw", ScopeFull, now)
	runningURL, _, _ := r.Resolve("/running", "id=cmFzOjE6UmFjZTo0MTA1MzAw", ScopeFull, now)
	race := func(status string, start time.Time) []byte {
		return []byte(fmt.Sprintf(`{"data":{"race":{"status":%q,"scheduledStartAt":%q,"runs":{"nodes":[]}}}}`, status, start.Format(time.RFC3339)))
	}
	cases := []struct {
		name string
		u    string
		body []byte
		want time.Duration
	}{
		{"nothing held", raceURL, nil, 30 * time.Second},
		{"a GraphQL error", raceURL, []byte(`{"errors":[{"message":"forbidden","extensions":{"code":"FORBIDDEN"}}],"data":{"race":null}}`), rasErrorTTL},
		{"not JSON", raceURL, []byte(`<html>`), rasErrorTTL},
		{"hours away", raceURL, race("OPEN", now.Add(3*time.Hour)), rasFarTTL},
		{"near", raceURL, race("OPEN", now.Add(10*time.Minute)), 30 * time.Second},
		{"running", raceURL, race("RUNNING", now.Add(-time.Minute)), 30 * time.Second},
		{"final", raceURL, race("FINAL", now.Add(-time.Hour)), rasDoneTTL},
		{"abandoned", raceURL, race("ABANDONED", now.Add(time.Hour*3)), rasDoneTTL},
		{"no such race", raceURL, []byte(`{"data":{"race":null}}`), 30 * time.Second},
		{"a day's meetings", "https://ras.example/query?operationName=RasMeetings", []byte(`{"data":{"meetings":{"nodes":[]}}}`), 30 * time.Second},
		{"sectionals not in yet", runningURL, []byte(`{"data":{"race":{"status":"FINAL","sectionals":{"nodes":[]},"runs":{"nodes":[{"sectionals":{"nodes":[]},"inRunning":{"nodes":[]}}]}}}}`), 30 * time.Second},
		{"sectionals in", runningURL, []byte(`{"data":{"race":{"status":"FINAL","sectionals":{"nodes":[]},"runs":{"nodes":[{"sectionals":{"nodes":[]},"inRunning":{"nodes":[{"order":1,"position":3}]}}]}}}}`), rasDoneTTL},
	}
	for _, c := range cases {
		if got := r.TTL(c.u, c.body, now); got != c.want {
			t.Errorf("%s: TTL %s, want %s", c.name, got, c.want)
		}
	}
}

// fakeRAS is the sign-in server and the GraphQL API: a token is good for its lifetime, the API wants a token the sign-in server issued and still
// valid, and every request is recorded.
type fakeRAS struct {
	mu       sync.Mutex
	issued   map[string]time.Time // token: expiry
	life     int                  // expires_in of the next token, in seconds
	signIns  atomic.Int64
	queries  atomic.Int64
	refuse   bool // the API answers 401 to any token (an account that is not enabled)
	signFail bool // the sign-in server refuses the client
	seen     []*http.Request
	sso, api *httptest.Server
}

func newFakeRAS(t *testing.T) *fakeRAS {
	f := &fakeRAS{issued: map[string]time.Time{}, life: 3600}
	f.sso = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.signIns.Add(1)
		_ = r.ParseForm()
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.signFail || r.Method != http.MethodPost || r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Get("client_id") != "client-1" || r.PostForm.Get("client_secret") != rasTestSecret {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized_client","error_description":"Invalid client or Invalid client credentials"}`))
			return
		}
		tok := fmt.Sprintf("token-%d", f.signIns.Load())
		f.issued[tok] = time.Now().Add(time.Duration(f.life) * time.Second)
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": tok, "expires_in": f.life, "token_type": "Bearer"})
	}))
	f.api = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.queries.Add(1)
		f.mu.Lock()
		f.seen = append(f.seen, r)
		exp, ok := f.issued[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		refuse := f.refuse
		f.mu.Unlock()
		if r.Header.Get("Authorization") == "Bearer DEMO" {
			ok, exp = true, time.Now().Add(time.Hour)
		}
		if refuse || !ok || time.Now().After(exp) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("GraphQL authentication required"))
			return
		}
		fmt.Fprintf(w, `{"data":{"race":{"id":%q,"status":"OPEN","scheduledStartAt":"2030-01-01T00:00:00Z","runs":{"nodes":[]}}}}`, r.URL.Query().Get("variables"))
	}))
	t.Cleanup(f.sso.Close)
	t.Cleanup(f.api.Close)
	return f
}

func (f *fakeRAS) set(fn func(*fakeRAS)) { f.mu.Lock(); fn(f); f.mu.Unlock() }

// rasHub serves a RAS upstream that gets its token from f's sign-in server, to a full caller with the key "full-key-0123456789".
func rasHub(t *testing.T, f *fakeRAS, auth *rasAuth) (*httptest.Server, *Engine) {
	t.Helper()
	if auth == nil {
		auth = newRasAuth("", f.sso.URL+"/token", "client-1", rasTestSecret)
	}
	up := newRasUpstream(f.api.URL+"/query", time.Minute, 1000, auth)
	eng := NewEngine(up, &memStore{})
	eng.retryWait = time.Millisecond
	h := NewHub([]Client{{Name: "graphics", Key: "full-key-0123456789", Scope: ScopeFull}, {Name: "portal", Key: "portal-key-0123456789", Scope: ScopeRead}}, "", false)
	h.Add(up, eng)
	srv := httptest.NewServer(h.Handler())
	t.Cleanup(srv.Close)
	return srv, eng
}

func TestRasTokenIsFetchedOnceAndSentInAHeader(t *testing.T) {
	f := newFakeRAS(t)
	srv, _ := rasHub(t, f, nil)
	for i := 0; i < 3; i++ {
		r := request(t, srv, fmt.Sprintf("/ras/race?id=cmFzOjE6UmFjZTo0MTA1MzA%d", i), "full-key-0123456789", nil)
		if r.StatusCode != 200 || !strings.Contains(r.body, `"race"`) || r.Header.Get("x-data-origin") == "" {
			t.Fatalf("ask %d: %d %s", i, r.StatusCode, r.body)
		}
	}
	if f.signIns.Load() != 1 || f.queries.Load() != 3 {
		t.Errorf("%d sign-ins and %d queries: want one token for all three", f.signIns.Load(), f.queries.Load())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.seen {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer token-1" || r.Header.Get("User-Agent") != userAgent {
			t.Errorf("request %s %s, Authorization %q", r.Method, r.URL, r.Header.Get("Authorization"))
		}
		if strings.Contains(r.URL.String(), "token-1") || strings.Contains(r.URL.String(), rasTestSecret) {
			t.Errorf("the credential is in the URL: %s", r.URL)
		}
	}
	if r := request(t, srv, "/ras/race?id=cmFzOjE6UmFjZTo0MTA1MzAw", "portal-key-0123456789", nil); r.StatusCode != 404 {
		t.Errorf("a reader: %d", r.StatusCode)
	}
}

func TestRasTokenIsRenewedBeforeItExpires(t *testing.T) {
	f := newFakeRAS(t)
	f.set(func(f *fakeRAS) { f.life = 61 }) // within a second of tokenRenewBefore: the next request renews it
	auth := newRasAuth("", f.sso.URL+"/token", "client-1", rasTestSecret)
	srv, _ := rasHub(t, f, auth)
	request(t, srv, "/ras/race?id=cmFzOjE6UmFjZTo0MTA1MzAw", "full-key-0123456789", nil)
	time.Sleep(1100 * time.Millisecond)
	if r := request(t, srv, "/ras/race?id=cmFzOjE6UmFjZTo0MTA1MzAx", "full-key-0123456789", nil); r.StatusCode != 200 {
		t.Fatalf("after renewal: %d %s", r.StatusCode, r.body)
	}
	if f.signIns.Load() != 2 {
		t.Errorf("%d sign-ins: want the token renewed once it was within a minute of expiring", f.signIns.Load())
	}
}

// A token the API stops taking (expired early, revoked) is dropped and the question asked once more with a new one.
func TestRasAsksAgainWithANewTokenAfterA401(t *testing.T) {
	f := newFakeRAS(t)
	auth := newRasAuth("", f.sso.URL+"/token", "client-1", rasTestSecret)
	srv, _ := rasHub(t, f, auth)
	request(t, srv, "/ras/race?id=cmFzOjE6UmFjZTo0MTA1MzAw", "full-key-0123456789", nil)
	f.set(func(f *fakeRAS) { delete(f.issued, "token-1") })
	auth.mu.Lock()
	auth.got = time.Now().Add(-time.Minute) // not fetched moments ago, so a 401 says it has lapsed
	auth.mu.Unlock()
	r := request(t, srv, "/ras/race?id=cmFzOjE6UmFjZTo0MTA1MzAx", "full-key-0123456789", nil)
	if r.StatusCode != 200 || f.signIns.Load() != 2 {
		t.Errorf("after the token was revoked: %d, %d sign-ins: want a new token and the answer", r.StatusCode, f.signIns.Load())
	}
}

// An account the API refuses (a fresh token, still a 401) is the API's answer: passed on as a 401, not asked again and again, and the breaker left alone.
func TestRasRefusedAccountIsARejection(t *testing.T) {
	f := newFakeRAS(t)
	f.set(func(f *fakeRAS) { f.refuse = true })
	srv, eng := rasHub(t, f, nil)
	for i := 0; i < 2; i++ {
		r := request(t, srv, "/ras/race?id=cmFzOjE6UmFjZTo0MTA1MzAw", "full-key-0123456789", nil)
		if r.StatusCode != 401 || strings.Contains(r.body, rasTestSecret) || strings.Contains(r.body, "token-") {
			t.Fatalf("ask %d: %d %s", i, r.StatusCode, r.body)
		}
	}
	r := request(t, srv, "/ras/race?id=cmFzOjE6UmFjZTo0MTA1MzAw", "full-key-0123456789", nil)
	if len(r.body) > 500 || !strings.Contains(r.body, "(RasRace)") || !strings.Contains(r.body, "401") {
		t.Errorf("the error should name the question in a short message, not carry the whole document: %d bytes %s", len(r.body), r.body)
	}
	if f.queries.Load() != 1 || f.signIns.Load() != 1 {
		t.Errorf("%d queries and %d sign-ins: want one of each (the rejection is remembered)", f.queries.Load(), f.signIns.Load())
	}
	if eng.Status().Paused {
		t.Error("a refused account is no sign the API is unwell: the breaker should stay closed")
	}
}

// The sign-in server refusing the client is a failure (the API was never asked): a 502 that says why, without the secret, and the breaker opens after a few.
func TestRasSignInFailureSaysWhyWithoutTheSecret(t *testing.T) {
	f := newFakeRAS(t)
	f.set(func(f *fakeRAS) { f.signFail = true })
	srv, eng := rasHub(t, f, nil)
	for i := 0; i < gwBreakAfter; i++ {
		r := request(t, srv, fmt.Sprintf("/ras/race?id=cmFzOjE6UmFjZTo0MTA1MzA%d", i), "full-key-0123456789", nil)
		if r.StatusCode != 502 || !strings.Contains(r.body, "RAS sign-in") || !strings.Contains(r.body, "unauthorized_client") || strings.Contains(r.body, rasTestSecret) {
			t.Fatalf("ask %d: %d %s", i, r.StatusCode, r.body)
		}
	}
	if f.queries.Load() != 0 || !eng.Status().Paused || strings.Contains(eng.Status().Reason, rasTestSecret) {
		t.Errorf("%d queries, status %+v: want the API never asked and the breaker open", f.queries.Load(), eng.Status())
	}
}

func TestRasFixedTokenNeedsNoSignIn(t *testing.T) {
	f := newFakeRAS(t)
	srv, _ := rasHub(t, f, newRasAuth("DEMO", "", "", ""))
	if r := request(t, srv, "/ras/race?id=cmFzOjE6UmFjZTo0MTA1MzAw", "full-key-0123456789", nil); r.StatusCode != 200 || f.signIns.Load() != 0 {
		t.Errorf("fixed token: %d, %d sign-ins", r.StatusCode, f.signIns.Load())
	}
}
