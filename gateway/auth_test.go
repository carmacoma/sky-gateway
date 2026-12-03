package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const authTestSecret = "s3cr3t-never-shown"

// signIn is a stand-in OAuth sign-in server: it records each token request and answers with a new token each time (tok-1, tok-2...) that lives `life`
// seconds, or with `status` and an OAuth error.
type signIn struct {
	srv    *httptest.Server
	mu     sync.Mutex
	reqs   []*http.Request
	forms  []url.Values
	n      atomic.Int64
	life   int
	status int
	delay  time.Duration
}

func newSignIn(t *testing.T) *signIn {
	t.Helper()
	s := &signIn{life: 3600, status: http.StatusOK}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(b))
		s.mu.Lock()
		s.reqs = append(s.reqs, r)
		s.forms = append(s.forms, form)
		life, status, delay := s.life, s.status, s.delay
		s.mu.Unlock()
		time.Sleep(delay)
		if status != http.StatusOK {
			w.WriteHeader(status)
			fmt.Fprint(w, `{"error":"invalid_client","error_description":"Client authentication failed"}`)
			return
		}
		fmt.Fprintf(w, `{"access_token":"tok-%d","expires_in":%d,"token_type":"Bearer"}`, s.n.Add(1), life)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *signIn) last() (*http.Request, url.Values) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reqs[len(s.reqs)-1], s.forms[len(s.forms)-1]
}

func TestBearerAuthSendsTheClientInTheBody(t *testing.T) {
	s := newSignIn(t)
	a := newBearerAuth("", oauthClient{label: "RAS", tokenURL: s.srv.URL + "/token", clientID: "client-1", secret: authTestSecret, style: clientAuthInBody})
	req, _ := http.NewRequest("GET", "https://api.example/query", nil)
	if err := a.authorize(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer tok-1" {
		t.Errorf("Authorization %q", got)
	}
	r, form := s.last()
	if r.Method != "POST" || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.Header.Get("User-Agent") != userAgent {
		t.Errorf("sign-in request: %s %q %q", r.Method, r.Header.Get("Content-Type"), r.Header.Get("User-Agent"))
	}
	if form.Get("grant_type") != "client_credentials" || form.Get("client_id") != "client-1" || form.Get("client_secret") != authTestSecret {
		t.Errorf("form %v: want the client in the body", form)
	}
	if r.Header.Get("Authorization") != "" || form.Has("scope") {
		t.Errorf("Basic auth %q or a scope %q sent where neither was asked for", r.Header.Get("Authorization"), form.Get("scope"))
	}
}

func TestBearerAuthSendsTheClientAsBasicAuthWithAScope(t *testing.T) {
	s := newSignIn(t)
	a := newBearerAuth("", oauthClient{label: "BetMakers", tokenURL: s.srv.URL + "/oauth2/token", clientID: "client-1", secret: authTestSecret, scope: "graphql/api", style: clientAuthBasic})
	if _, err := a.token(context.Background()); err != nil {
		t.Fatal(err)
	}
	r, form := s.last()
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("client-1:"+authTestSecret))
	if r.Header.Get("Authorization") != want {
		t.Errorf("Authorization %q, want the client as Basic auth", r.Header.Get("Authorization"))
	}
	if form.Get("grant_type") != "client_credentials" || form.Get("scope") != "graphql/api" || form.Has("client_id") || form.Has("client_secret") {
		t.Errorf("form %v: want the grant and scope, and the client only in the header", form)
	}
}

func TestBearerAuthFixedTokenWinsAndFetchesNothing(t *testing.T) {
	s := newSignIn(t)
	a := newBearerAuth(" DEMO ", oauthClient{label: "RAS", tokenURL: s.srv.URL, clientID: "client-1", secret: authTestSecret})
	if a == nil || a.mode() != "fixed token" {
		t.Fatalf("auth %+v", a)
	}
	req, _ := http.NewRequest("GET", "https://api.example/", nil)
	if err := a.authorize(context.Background(), req); err != nil || req.Header.Get("Authorization") != "Bearer DEMO" {
		t.Errorf("%v %q", err, req.Header.Get("Authorization"))
	}
	if s.n.Load() != 0 {
		t.Error("a fixed token fetched one from the sign-in server")
	}
	if a.drop() {
		t.Error("dropping a fixed token said asking again is worth it")
	}
}

func TestBearerAuthNeedsAFixedTokenOrAWholeClient(t *testing.T) {
	ok := oauthClient{label: "X", tokenURL: "https://sso.example/token", clientID: "c", secret: "s"}
	if a := newBearerAuth("", ok); a == nil || a.mode() != "client c" {
		t.Errorf("a whole client: %+v", a)
	}
	for _, oc := range []oauthClient{
		{label: "X"},
		{label: "X", tokenURL: "ftp://sso.example/token", clientID: "c", secret: "s"},
		{label: "X", tokenURL: "sso.example/token", clientID: "c", secret: "s"},
		{label: "X", tokenURL: "https://sso.example/token", secret: "s"},
		{label: "X", tokenURL: "https://sso.example/token", clientID: "c"},
	} {
		if newBearerAuth("  ", oc) != nil {
			t.Errorf("%+v should give no auth", oc)
		}
	}
}

func TestBearerAuthKeepsATokenUntilItIsAboutToLapse(t *testing.T) {
	s := newSignIn(t)
	a := newBearerAuth("", oauthClient{label: "X", tokenURL: s.srv.URL, clientID: "c", secret: authTestSecret})
	for i := 0; i < 3; i++ {
		if tok, _ := a.token(context.Background()); tok != "tok-1" {
			t.Fatalf("ask %d: %q, want the first token reused", i, tok)
		}
	}
	// a token within tokenRenewBefore of its expiry is renewed before use
	a.mu.Lock()
	a.expires = time.Now().Add(tokenRenewBefore - time.Second)
	a.mu.Unlock()
	if tok, _ := a.token(context.Background()); tok != "tok-2" {
		t.Errorf("near its expiry: %q, want a new token", tok)
	}
}

func TestBearerAuthFetchesOneTokenForManyCallers(t *testing.T) {
	s := newSignIn(t)
	s.delay = 50 * time.Millisecond
	a := newBearerAuth("", oauthClient{label: "X", tokenURL: s.srv.URL, clientID: "c", secret: authTestSecret})
	var wg sync.WaitGroup
	toks := make([]string, 8)
	for i := range toks {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			toks[i], _ = a.token(context.Background())
		}(i)
	}
	wg.Wait()
	if s.n.Load() != 1 {
		t.Errorf("%d fetches for 8 callers at once, want 1", s.n.Load())
	}
	for i, tok := range toks {
		if tok != "tok-1" {
			t.Errorf("caller %d got %q", i, tok)
		}
	}
}

func TestBearerAuthErrorsNameTheProviderAndNotTheSecret(t *testing.T) {
	s := newSignIn(t)
	s.status = http.StatusUnauthorized
	a := newBearerAuth("", oauthClient{label: "BetMakers", tokenURL: s.srv.URL, clientID: "client-1", secret: authTestSecret, style: clientAuthBasic})
	_, err := a.token(context.Background())
	if err == nil || !strings.HasPrefix(err.Error(), "BetMakers sign-in: 401") || !strings.Contains(err.Error(), "invalid_client") {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(err.Error(), authTestSecret) {
		t.Error("the error shows the secret")
	}
	// an answer without a token is an error too, with the same name
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"token_type":"Bearer"}`) }))
	defer bad.Close()
	b := newBearerAuth("", oauthClient{label: "RAS", tokenURL: bad.URL, clientID: "c", secret: authTestSecret})
	if _, err := b.token(context.Background()); err == nil || err.Error() != "RAS sign-in: the answer has no access_token and expires_in" {
		t.Errorf("err %v", err)
	}
}

func TestBearerAuthDropsAnOldTokenButNotAFreshOne(t *testing.T) {
	s := newSignIn(t)
	a := newBearerAuth("", oauthClient{label: "X", tokenURL: s.srv.URL, clientID: "c", secret: authTestSecret})
	if _, err := a.token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if a.drop() {
		t.Error("a token fetched moments ago: a refusal of it is the account's answer, so asking again is not worth it")
	}
	if tok, _ := a.token(context.Background()); tok != "tok-2" {
		t.Errorf("after a drop the next token is fetched again: %q", tok)
	}
	a.mu.Lock()
	a.got = time.Now().Add(-tokenFresh - time.Second)
	a.mu.Unlock()
	if !a.drop() {
		t.Error("an older token that is refused has probably lapsed: asking again is worth it")
	}
	if a.drop() {
		t.Error("with no token held there is nothing to drop")
	}
}
