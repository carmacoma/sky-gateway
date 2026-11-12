package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

// exampleUpstream is a made-up third GraphQL API, defined here to show what a new one needs: its questions, how long an answer is worth, and a
// constructor. Everything else (name, rate, auth, serving the questions to full callers only) comes from gqlUpstream.
type exampleUpstream struct{ gqlUpstream }

var exampleQueries = map[string]gqlQuery{
	"/meetings": {
		op:  "ExMeetings",
		doc: "query ExMeetings($date: Date!, $codes: [String!]) {\n\tmeetings(date: $date, codes: $codes) { id }\n}",
		vars: []gqlVar{
			{param: "date", name: "date", re: gqlDate, required: true},
			{param: "codes", name: "codes", re: regexp.MustCompile(`^[A-Z]+(,[A-Z]+)*$`), value: gqlList},
		},
	},
	"/race": {op: "ExRace", doc: "query ExRace($id: ID!) { race(id: $id) { id } }", vars: []gqlVar{{param: "id", name: "id", re: gqlID, required: true}}},
}

func (e *exampleUpstream) TTL(string, []byte, time.Time) time.Duration { return e.ttl }

func newExampleUpstream(raw string, auth *bearerAuth) *exampleUpstream {
	g := newGQLUpstream("example", "Example API", raw, 30*time.Second, 3, auth, exampleQueries)
	if g == nil {
		return nil
	}
	return &exampleUpstream{*g}
}

// Every GraphQL upstream is an Upstream and an Authorizer through what it embeds.
var (
	_ Upstream   = (*exampleUpstream)(nil)
	_ Authorizer = (*exampleUpstream)(nil)
	_ Upstream   = (*rasUpstream)(nil)
	_ Authorizer = (*rasUpstream)(nil)
	_ Upstream   = (*bmUpstream)(nil)
	_ Authorizer = (*bmUpstream)(nil)
)

func exampleAuth() *bearerAuth { return newBearerAuth("DEMO", oauthClient{label: "Example"}) }

func TestGQLUpstreamNeedsAnEndpointWithAPathAndAWayToGetAToken(t *testing.T) {
	e := newExampleUpstream("https://gql.example/query?x=1#f", exampleAuth())
	if e == nil || e.Name() != "example" || e.Label() != "Example API" || e.RPS() != 3 || e.endpoint.String() != "https://gql.example/query" {
		t.Fatalf("upstream %+v", e)
	}
	for _, bad := range []string{"", "gql.example/query", "ftp://gql.example/query", "https://gql.example", "https://gql.example/"} {
		if newExampleUpstream(bad, exampleAuth()) != nil {
			t.Errorf("%q should not make an upstream", bad)
		}
	}
	if newExampleUpstream("https://gql.example/query", nil) != nil {
		t.Error("no auth should make no upstream")
	}
	if g := newGQLUpstream("x", "X", "https://gql.example/query", time.Second, 0, exampleAuth(), exampleQueries); g == nil || g.RPS() != 1 {
		t.Errorf("a rate of 0 should be at least 1: %+v", g)
	}
}

func TestGQLUpstreamServesItsQuestionsAsGETsWithCheckedVariables(t *testing.T) {
	e := newExampleUpstream("https://gql.example/query", exampleAuth())
	u, cacheOnly, ok := e.Resolve("/meetings", "codes=R,H&date=2026-11-12&evil=1", ScopeFull, time.Now())
	if !ok || cacheOnly {
		t.Fatalf("%q %v %v", u, cacheOnly, ok)
	}
	p, _ := url.Parse(u)
	q := p.Query()
	if p.Scheme+"://"+p.Host+p.Path != "https://gql.example/query" || q.Get("operationName") != "ExMeetings" {
		t.Errorf("url %s", u)
	}
	if q.Get("query") != "query ExMeetings($date: Date!, $codes: [String!]) { meetings(date: $date, codes: $codes) { id } }" {
		t.Errorf("the document should be folded onto one line: %q", q.Get("query"))
	}
	var vars map[string]any
	if err := json.Unmarshal([]byte(q.Get("variables")), &vars); err != nil {
		t.Fatal(err)
	}
	if vars["date"] != "2026-11-12" || len(vars) != 2 || strings.Join(toStrings(vars["codes"]), ",") != "R,H" {
		t.Errorf("variables %v (evil dropped; codes as a list)", vars)
	}
	// the same question written another way is the same URL, so it is one cache entry
	u2, _, _ := e.Resolve("meetings/", "date=2026-11-12&codes=R,H", ScopeFull, time.Now())
	if u2 != u {
		t.Errorf("same question, different URL:\n%s\n%s", u, u2)
	}
}

func TestGQLUpstreamRefusesWhatIsNotNamedOrNotValid(t *testing.T) {
	e := newExampleUpstream("https://gql.example/query", exampleAuth())
	for _, c := range []struct{ path, query string }{
		{"/meetings", ""},                          // date is required
		{"/meetings", "date=12-11-2026"},           // not a date
		{"/meetings", "date=2026-11-12&codes=r,h"}, // codes not as listed
		{"/race", "id=a b"},                        // not an ID
		{"/other", "date=2026-11-12"},              // not a question
		{"/", ""},
		{"/meetings", "date=2026-11-12&%zz"}, // not a query string
	} {
		if _, _, ok := e.Resolve(c.path, c.query, ScopeFull, time.Now()); ok {
			t.Errorf("%s?%s should be refused", c.path, c.query)
		}
	}
	if _, _, ok := e.Resolve("/race", "id=cmFjZToxNTk0NTkw", ScopeRead, time.Now()); ok {
		t.Error("a reader should not be served")
	}
}

func TestGQLUpstreamPutsTheTokenOnEachRequest(t *testing.T) {
	e := newExampleUpstream("https://gql.example/query", exampleAuth())
	req, _ := http.NewRequest("GET", "https://gql.example/query", nil)
	if err := e.Authorize(context.Background(), req); err != nil || req.Header.Get("Authorization") != "Bearer DEMO" {
		t.Errorf("%v %q", err, req.Header.Get("Authorization"))
	}
	if e.Unauthorized() {
		t.Error("a fixed token: asking again with it is not worth it")
	}
}

func toStrings(v any) []string {
	var out []string
	if l, ok := v.([]any); ok {
		for _, x := range l {
			out = append(out, x.(string))
		}
	}
	return out
}
