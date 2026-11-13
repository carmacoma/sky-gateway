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

const bmTestSecret = "bm-s3cret-value-never-logged"

func bmTestUpstream() *bmUpstream {
	return newBmUpstream("https://bm.example/query?x=1", 15*time.Second, 4, newBmAuth("DEMO-ALL", "", "", ""))
}

// vars is the variables of a resolved question, and its operation name.
func bmVars(t *testing.T, u string) (op, vars string) {
	t.Helper()
	p, err := url.Parse(u)
	if err != nil || p.Host != "bm.example" || p.Path != "/query" {
		t.Fatalf("URL %q", u)
	}
	return p.Query().Get("operationName"), p.Query().Get("variables")
}

func TestBmResolvesOnlyNamedQuestions(t *testing.T) {
	b := bmTestUpstream()
	if b == nil || b.Name() != "betmakers" || b.RPS() != 4 {
		t.Fatalf("upstream %+v", b)
	}
	now := time.Date(2026, 11, 10, 3, 40, 27, 0, time.UTC)
	cases := []struct{ path, query, op, vars string }{
		{"/sources", "evil=1", "BmSources", `{}`},
		{"/meetings", "date=2026-11-10", "BmMeetings", `{"date":"2026-11-10T00:00:00Z"}`},
		{"/meeting", "id=bWVldGluZzo2NDQ5MjA4NTQ3Mzk2ODM4NjQ=", "BmMeeting", `{"id":"bWVldGluZzo2NDQ5MjA4NTQ3Mzk2ODM4NjQ="}`},
		{"/race", "id=cmFjZToxNTk0NTkw&sources=V,N,OP", "BmRace", `{"id":"cmFjZToxNTk0NTkw","sources":["V","N","OP"]}`},
		{"/triggers", "id=cmFjZToxNTk0NTkw&sources=V,N,Q", "BmTriggers", `{"id":"cmFjZToxNTk0NTkw","sources":["V","N","Q"]}`},
		{"/meeting-triggers", "id=bWVldGluZzo2NDQ5MjA4NTQ3Mzk2ODM4NjQ=&sources=V,N,Q", "BmMeetingTriggers", `{"id":"bWVldGluZzo2NDQ5MjA4NTQ3Mzk2ODM4NjQ=","sources":["V","N","Q"]}`},
		// next-to-go with nothing given: from this minute, for a day
		{"/races", "", "BmRaces", `{"from":"2026-11-10T03:40:00Z","to":"2026-11-11T03:40:00Z"}`},
		{"races/", "from=2026-11-10T00:00Z&to=2026-11-10T06:00:00Z&limit=50&include=MeetingType:HARNESS,Country:AUS&exclude=MeetingType:GREYHOUND", "BmRaces",
			`{"exclude":[{"key":"MeetingType","value":"GREYHOUND"}],"from":"2026-11-10T00:00:00Z","include":[{"key":"MeetingType","value":"HARNESS"},{"key":"Country","value":"AUS"}],"limit":50,"to":"2026-11-10T06:00:00Z"}`},
	}
	for _, c := range cases {
		u, cacheOnly, ok := b.Resolve(c.path, c.query, ScopeFull, now)
		if !ok || cacheOnly {
			t.Errorf("%s?%s: %q %v %v", c.path, c.query, u, cacheOnly, ok)
			continue
		}
		if op, vars := bmVars(t, u); op != c.op || vars != c.vars {
			t.Errorf("%s?%s: %s %s, want %s %s", c.path, c.query, op, vars, c.op, c.vars)
		}
		if doc, _ := url.Parse(u); strings.ContainsAny(doc.Query().Get("query"), "\n\t") || strings.Contains(u, "evil") {
			t.Errorf("%s: the document should be the named one on one line, and unknown parameters dropped: %q", c.path, u)
		}
	}
	a, _, _ := b.Resolve("/races", "", ScopeFull, now)
	again, _, _ := b.Resolve("/races", "", ScopeFull, now.Add(20*time.Second))
	if a != again {
		t.Error("next-to-go asked within the same minute should be one URL, so it is one cache entry")
	}
	if _, _, ok := b.Resolve("/meetings", "date=2026-11-10", ScopeRead, now); ok {
		t.Error("a reader should not be served")
	}
	for _, c := range []struct{ path, query string }{
		{"/", ""}, {"/query", "query={__schema{types{name}}}"}, {"/race/x", "id=cmFjZToxNTk0NTkw&sources=V"},
		{"/meetings", ""}, {"/meetings", "date=today"}, {"/meeting", ""}, {"/meeting", `id=a"b+c`},
		{"/race", "id=cmFjZToxNTk0NTkw"}, {"/race", "sources=V"}, {"/triggers", "id=cmFjZToxNTk0NTkw"}, {"/triggers", "sources=V"}, {"/meeting-triggers", "id=bWVldGluZzo2NDQ5MjA4NTQ3Mzk2ODM4NjQ="}, {"/meeting-triggers", "sources=V"}, {"/race", "id=cmFjZToxNTk0NTkw&sources=V%22"}, {"/race", "id=cmFjZToxNTk0NTkw&sources=V,"},
		{"/races", "from=2026-11-10T03:40:15Z"}, {"/races", "from=2026-11-10"}, {"/races", "to=2026-11-10T03:00Z"},
		{"/races", "from=2026-11-10T05:00Z&to=2026-11-10T04:00Z"}, {"/races", "from=2026-11-10T00:00Z&to=2026-11-16T00:00Z"},
		{"/races", "limit=0"}, {"/races", "limit=101"}, {"/races", "limit=-1"},
		{"/races", "include=Country:aus"}, {"/races", "include=Venue:X"}, {"/races", "include=MeetingType:HARNESS,"}, {"/races", "exclude=MeetingType:TROTS"},
	} {
		if _, _, ok := b.Resolve(c.path, c.query, ScopeFull, now); ok {
			t.Errorf("%s?%s should be refused", c.path, c.query)
		}
	}
	for _, bad := range []string{"", "ftp://x/query", "not a url", "https://bm.example", "https://bm.example/"} {
		if newBmUpstream(bad, time.Second, 1, newBmAuth("DEMO-ALL", "", "", "")) != nil {
			t.Errorf("%q should be refused", bad)
		}
	}
	if newBmUpstream("https://bm.example/query", time.Second, 1, nil) != nil {
		t.Error("an upstream with no way to get a token should be refused")
	}
}

func TestBmAuthNeedsATokenOrAllThreeClientSettings(t *testing.T) {
	if a := newBmAuth(" DEMO-ALL ", "", "", ""); a == nil || a.mode() != "fixed token" {
		t.Errorf("fixed: %+v", a)
	}
	if a := newBmAuth("", "https://issuer.example/oauth2/token", "client-1", "secret"); a == nil || a.mode() != "client client-1" {
		t.Errorf("client: %+v", a)
	}
	for _, c := range [][3]string{{"", "id", "secret"}, {"https://issuer.example/oauth2/token", "", "secret"}, {"https://issuer.example/oauth2/token", "id", ""}, {"ftp://issuer.example", "id", "secret"}} {
		if newBmAuth("", c[0], c[1], c[2]) != nil {
			t.Errorf("%q should be refused", c)
		}
	}
}

func TestBmSettings(t *testing.T) {
	t.Setenv("GATEWAY_CLIENTS", "graphics:graphics-key-0123456789:full")
	t.Setenv("BETMAKERS_URL", "https://bm.example/query")
	if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "BETMAKERS_TOKEN") {
		t.Errorf("BETMAKERS_URL without a way to get a token: %v", err)
	}
	t.Setenv("BETMAKERS_CLIENT_ID", "client-1")
	t.Setenv("BETMAKERS_CLIENT_SECRET", bmTestSecret)
	c, err := loadConfig()
	if err != nil || c.Bm.RPS != 4 || c.Bm.TTL != 15*time.Second || c.bmAuth().mode() != "client client-1" || c.Bm.TokenURL != "https://issuer.coreapi.gcpintau.tbm.sh/oauth2/token" {
		t.Errorf("client settings: %v %+v", err, c)
	}
	t.Setenv("BETMAKERS_URL", "https://bm.example")
	if _, err := loadConfig(); err == nil || strings.Contains(err.Error(), bmTestSecret) {
		t.Errorf("an endpoint without a path: %v (and the error must not carry the secret)", err)
	}
}

func TestBmTTL(t *testing.T) {
	b := bmTestUpstream()
	now := time.Date(2026, 11, 10, 3, 0, 0, 0, time.UTC)
	raceURL, _, _ := b.Resolve("/race", "id=cmFjZToxNTk0NTkw&sources=V", ScopeFull, now)
	sourcesURL, _, _ := b.Resolve("/sources", "", ScopeFull, now)
	meetingsURL, _, _ := b.Resolve("/meetings", "date=2026-11-10", ScopeFull, now)
	triggersURL, _, _ := b.Resolve("/triggers", "id=cmFjZToxNTk0NTkw&sources=V", ScopeFull, now)
	race := func(status string, start time.Time) []byte {
		return []byte(fmt.Sprintf(`{"data":{"race":{"status":%q,"startTime":%q,"competitors":[]}}}`, status, start.Format(time.RFC3339)))
	}
	cases := []struct {
		name string
		u    string
		body []byte
		want time.Duration
	}{
		{"nothing held", raceURL, nil, 15 * time.Second},
		{"a GraphQL error", raceURL, []byte(`{"errors":[{"message":"not permitted"}],"data":{"race":null}}`), bmErrorTTL},
		{"not JSON", raceURL, []byte(`Invalid token`), bmErrorTTL},
		{"hours away", raceURL, race("OPEN", now.Add(3*time.Hour)), bmFarTTL},
		{"near", raceURL, race("OPEN", now.Add(10*time.Minute)), 15 * time.Second},
		{"closed", raceURL, race("CLOSED", now.Add(-time.Minute)), 15 * time.Second},
		{"interim (can still change)", raceURL, race("INTERIM", now.Add(-5*time.Minute)), 15 * time.Second},
		{"final", raceURL, race("FINAL", now.Add(-time.Hour)), bmDoneTTL},
		{"abandoned", raceURL, race("ABANDONED", now.Add(3*time.Hour)), bmDoneTTL},
		{"no such race", raceURL, []byte(`{"data":{"race":null}}`), 15 * time.Second},
		{"sources", sourcesURL, []byte(`{"data":{"sources":[]}}`), bmSourcesTTL},
		{"a day's meetings", meetingsURL, []byte(`{"data":{"meetingsDated":[]}}`), 15 * time.Second},
		{"triggers, final", triggersURL, race("FINAL", now.Add(-time.Hour)), bmDoneTTL},
		{"triggers, near", triggersURL, race("OPEN", now.Add(5*time.Minute)), 15 * time.Second},
	}
	for _, c := range cases {
		if got := b.TTL(c.u, c.body, now); got != c.want {
			t.Errorf("%s: TTL %s, want %s", c.name, got, c.want)
		}
	}
}

// fakeBM is BetMakers' issuer and GraphQL API: the issuer wants the client as HTTP Basic auth and the graphql/api scope; the API answers 403
// "Token is expired" to a token it issued that has lapsed and 403 "Invalid token" to anything else, as the real one does. Requests are recorded.
type fakeBM struct {
	mu       sync.Mutex
	issued   map[string]time.Time // token: expiry
	life     int                  // expires_in of the next token, in seconds
	signIns  atomic.Int64
	queries  atomic.Int64
	refuse   bool // the API answers "Invalid token" to any token (wrong scope or issuer)
	signFail bool // the issuer refuses the client
	seen     []*http.Request
	iss, api *httptest.Server
}

func newFakeBM(t *testing.T) *fakeBM {
	f := &fakeBM{issued: map[string]time.Time{}, life: 3600}
	f.iss = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.signIns.Add(1)
		_ = r.ParseForm()
		id, secret, basic := r.BasicAuth()
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.signFail || r.Method != http.MethodPost || !basic || id != "client-1" || secret != bmTestSecret ||
			r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Get("scope") != "graphql/api" || r.PostForm.Get("client_secret") != "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
			return
		}
		tok := fmt.Sprintf("token-%d", f.signIns.Load())
		f.issued[tok] = time.Now().Add(time.Duration(f.life) * time.Second)
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": tok, "expires_in": f.life, "token_type": "Bearer"})
	}))
	f.api = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.queries.Add(1)
		auth := r.Header.Get("Authorization")
		f.mu.Lock()
		f.seen = append(f.seen, r)
		exp, ok := f.issued[strings.TrimPrefix(auth, "Bearer ")]
		refuse := f.refuse
		f.mu.Unlock()
		if auth == "Bearer DEMO-ALL" {
			ok, exp = true, time.Now().Add(time.Hour)
		}
		switch {
		case refuse || !ok:
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("Invalid token"))
			return
		case time.Now().After(exp):
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("Token is expired"))
			return
		}
		fmt.Fprintf(w, `{"data":{"race":{"id":%q,"status":"OPEN","startTime":"2030-01-01T00:00:00Z","competitors":[]}}}`, r.URL.Query().Get("variables"))
	}))
	t.Cleanup(f.iss.Close)
	t.Cleanup(f.api.Close)
	return f
}

func (f *fakeBM) set(fn func(*fakeBM)) { f.mu.Lock(); fn(f); f.mu.Unlock() }

// bmHub serves a BetMakers upstream that gets its token from f's issuer, to a full caller with the key "full-key-0123456789".
func bmHub(t *testing.T, f *fakeBM, auth *bmAuth) (*httptest.Server, *Engine) {
	t.Helper()
	if auth == nil {
		auth = newBmAuth("", f.iss.URL+"/oauth2/token", "client-1", bmTestSecret)
	}
	up := newBmUpstream(f.api.URL+"/query", time.Minute, 1000, auth)
	eng := NewEngine(up, &memStore{})
	eng.retryWait = time.Millisecond
	h := NewHub([]Client{{Name: "graphics", Key: "full-key-0123456789", Scope: ScopeFull}, {Name: "portal", Key: "portal-key-0123456789", Scope: ScopeRead}}, "", false)
	h.Add(up, eng)
	srv := httptest.NewServer(h.Handler())
	t.Cleanup(srv.Close)
	return srv, eng
}

func bmRacePath(i int) string {
	return fmt.Sprintf("/betmakers/race?id=cmFjZToxNTk0NTk%d&sources=V", i)
}

func TestBmTokenIsFetchedOnceWithBasicAuthAndSentInAHeader(t *testing.T) {
	f := newFakeBM(t)
	srv, _ := bmHub(t, f, nil)
	for i := 0; i < 3; i++ {
		r := request(t, srv, bmRacePath(i), "full-key-0123456789", nil)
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
		if strings.Contains(r.URL.String(), "token-1") || strings.Contains(r.URL.String(), bmTestSecret) {
			t.Errorf("the credential is in the URL: %s", r.URL)
		}
	}
	if r := request(t, srv, bmRacePath(0), "portal-key-0123456789", nil); r.StatusCode != 404 {
		t.Errorf("a reader: %d", r.StatusCode)
	}
}

func TestBmTokenIsRenewedBeforeItExpires(t *testing.T) {
	f := newFakeBM(t)
	f.set(func(f *fakeBM) { f.life = 61 }) // within a second of tokenRenewBefore: the next request renews it
	srv, _ := bmHub(t, f, nil)
	request(t, srv, bmRacePath(0), "full-key-0123456789", nil)
	time.Sleep(1100 * time.Millisecond)
	if r := request(t, srv, bmRacePath(1), "full-key-0123456789", nil); r.StatusCode != 200 {
		t.Fatalf("after renewal: %d %s", r.StatusCode, r.body)
	}
	if f.signIns.Load() != 2 {
		t.Errorf("%d sign-ins: want the token renewed once it was within a minute of expiring", f.signIns.Load())
	}
}

// BetMakers answers a lapsed token with 403 "Token is expired": the token is dropped and the question asked once more with a new one, and the
// breaker (which any other 403 opens) stays closed.
func TestBmExpiredTokenIsRenewedAndAskedAgain(t *testing.T) {
	f := newFakeBM(t)
	auth := newBmAuth("", f.iss.URL+"/oauth2/token", "client-1", bmTestSecret)
	srv, eng := bmHub(t, f, auth)
	request(t, srv, bmRacePath(0), "full-key-0123456789", nil)
	f.set(func(f *fakeBM) { f.issued["token-1"] = time.Now().Add(-time.Second) }) // lapsed at BetMakers' end before ours
	auth.mu.Lock()
	auth.got = time.Now().Add(-time.Minute) // not fetched moments ago
	auth.mu.Unlock()
	r := request(t, srv, bmRacePath(1), "full-key-0123456789", nil)
	if r.StatusCode != 200 || f.signIns.Load() != 2 || f.queries.Load() != 3 {
		t.Errorf("after the token lapsed: %d, %d sign-ins, %d queries: want a new token and the answer", r.StatusCode, f.signIns.Load(), f.queries.Load())
	}
	if eng.Status().Paused {
		t.Errorf("an expired token is not the API refusing us: %+v", eng.Status())
	}
}

// "Invalid token" (wrong scope or issuer) is the API refusing us: a new token of the same kind won't help, so it opens the breaker at once.
func TestBmInvalidTokenOpensTheBreaker(t *testing.T) {
	f := newFakeBM(t)
	f.set(func(f *fakeBM) { f.refuse = true })
	srv, eng := bmHub(t, f, nil)
	r := request(t, srv, bmRacePath(0), "full-key-0123456789", nil)
	if r.StatusCode != 502 || !strings.Contains(r.body, "Invalid token") || strings.Contains(r.body, "token-1") || strings.Contains(r.body, bmTestSecret) {
		t.Fatalf("%d %s", r.StatusCode, r.body)
	}
	if !eng.Status().Paused || f.queries.Load() != 1 || f.signIns.Load() != 1 {
		t.Errorf("status %+v, %d queries, %d sign-ins: want the breaker open after one question", eng.Status(), f.queries.Load(), f.signIns.Load())
	}
	request(t, srv, bmRacePath(1), "full-key-0123456789", nil)
	if f.queries.Load() != 1 {
		t.Errorf("%d queries: the open breaker should stop the next question reaching the API", f.queries.Load())
	}
}

// The issuer refusing the client is a failure (the API was never asked): a 502 that says why, without the secret, and the breaker opens after a few.
func TestBmSignInFailureSaysWhyWithoutTheSecret(t *testing.T) {
	f := newFakeBM(t)
	f.set(func(f *fakeBM) { f.signFail = true })
	srv, eng := bmHub(t, f, nil)
	for i := 0; i < gwBreakAfter; i++ {
		r := request(t, srv, bmRacePath(i), "full-key-0123456789", nil)
		if r.StatusCode != 502 || !strings.Contains(r.body, "BetMakers sign-in") || !strings.Contains(r.body, "invalid_client") || strings.Contains(r.body, bmTestSecret) {
			t.Fatalf("ask %d: %d %s", i, r.StatusCode, r.body)
		}
	}
	if f.queries.Load() != 0 || !eng.Status().Paused || strings.Contains(eng.Status().Reason, bmTestSecret) {
		t.Errorf("%d queries, status %+v: want the API never asked and the breaker open", f.queries.Load(), eng.Status())
	}
}

func TestBmFixedTokenNeedsNoSignIn(t *testing.T) {
	f := newFakeBM(t)
	srv, _ := bmHub(t, f, newBmAuth("DEMO-ALL", "", "", ""))
	if r := request(t, srv, bmRacePath(0), "full-key-0123456789", nil); r.StatusCode != 200 || f.signIns.Load() != 0 {
		t.Errorf("fixed token: %d, %d sign-ins", r.StatusCode, f.signIns.Load())
	}
}
