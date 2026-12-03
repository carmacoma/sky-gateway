package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// GraphQL upstreams served as named questions (docs/EGRESS-GATEWAY.md, "The upstream model"): Racing and Sports (ras.go) and BetMakers (betmakers.go).
// A caller never sends GraphQL. It asks a named question (/ras/meetings?date=..., /betmakers/race?id=...), which the gateway turns into a fixed query
// document with checked variables, asked as a GET (both APIs take GET as well as POST, which keeps the engine's one way of asking). So nothing can ask
// the API anything else, every question is one cache entry, and each document is sized to stay under the API's limits. Only the full scope may ask.
//
// What is shared lives here: the question and variable types and how a question becomes a URL (gqlQuery.url), the checks most APIs' variables need,
// and gqlUpstream, which an upstream embeds for its name, rate, bearer auth (auth.go) and serving of its questions. An upstream adds only its own: its
// questions, any change to a caller's parameters before they are checked (BetMakers' next-to-go window), and how long an answer is worth.

// gqlQuery is one named question: its GraphQL document and the variables a caller may set, each checked.
type gqlQuery struct {
	op   string
	doc  string
	vars []gqlVar
}

// gqlVar is one variable of a question: the caller's query parameter, the GraphQL variable it becomes, its check, and whether it must be given.
type gqlVar struct {
	param, name string
	re          *regexp.Regexp
	required    bool
	// value turns the checked parameter into the variable's JSON value (a list, say); nil: the parameter as a string.
	value func(string) any
}

// Checks most GraphQL APIs' variables need, and a helper for lists. An upstream adds its own beside its questions.
var (
	gqlDate = regexp.MustCompile(`^\d{4}-\d\d-\d\d$`)
	// Graph IDs are opaque base64 text (RAS: cmFzOjE6UmFjZTo0MTA1MzAw; BetMakers: cmFjZToxNTk0NTkw); cursors are longer base64.
	gqlID     = regexp.MustCompile(`^[A-Za-z0-9+/=_-]{4,128}$`)
	gqlCursor = regexp.MustCompile(`^[A-Za-z0-9+/=_-]{1,512}$`)
)

// gqlList is a comma-separated parameter as a list.
func gqlList(s string) any { return strings.Split(s, ",") }

// compactDoc folds a query document onto one line, so the URL is short and the same document is always the same URL.
func compactDoc(doc string) string { return strings.Join(strings.Fields(doc), " ") }

// url is the question asked as a GET to a GraphQL endpoint, with the caller's parameters (rawQuery) checked and turned into its variables; ok is
// false for a parameter that is missing or does not match. Parameters it does not name are dropped.
func (q gqlQuery) url(endpoint *url.URL, rawQuery string) (string, bool) {
	in, err := url.ParseQuery(rawQuery)
	if err != nil {
		return "", false
	}
	vars := map[string]any{}
	for _, v := range q.vars {
		val := in.Get(v.param)
		if val == "" {
			if v.required {
				return "", false
			}
			continue
		}
		if !v.re.MatchString(val) {
			return "", false
		}
		if v.value != nil {
			vars[v.name] = v.value(val)
		} else {
			vars[v.name] = val
		}
	}
	vj, err := json.Marshal(vars) // keys in order, so one question is one URL
	if err != nil {
		return "", false
	}
	u := *endpoint
	u.RawQuery = url.Values{"operationName": {q.op}, "query": {compactDoc(q.doc)}, "variables": {string(vj)}}.Encode()
	return u.String(), true
}

// gqlUpstream is what a GraphQL upstream of named questions has in common. An upstream embeds it and adds its TTL (and, if it needs one, its own Resolve
// that adjusts the caller's parameters and then calls resolve).
type gqlUpstream struct {
	name, label string
	endpoint    *url.URL // e.g. https://demogql.dev.racingandsports.com/query
	ttl         time.Duration
	rps         int
	auth        *bearerAuth
	queries     map[string]gqlQuery // by the path after /<name>
}

// newGQLUpstream returns nil for an endpoint that is not an http(s) URL with a path, or without a way to get a token.
func newGQLUpstream(name, label, raw string, ttl time.Duration, rps int, auth *bearerAuth, queries map[string]gqlQuery) *gqlUpstream {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.Trim(u.Path, "/") == "" || auth == nil {
		return nil
	}
	u.RawQuery, u.Fragment = "", ""
	return &gqlUpstream{name: name, label: label, endpoint: u, ttl: ttl, rps: max(rps, 1), auth: auth, queries: queries}
}

func (g *gqlUpstream) Name() string                              { return g.name }
func (g *gqlUpstream) Label() string                             { return g.label }
func (g *gqlUpstream) RPS() int                                  { return g.rps }
func (g *gqlUpstream) RewriteLinks(body []byte, _ string) []byte { return body }

// Authorize puts the bearer token on a request (Authorizer, engine.go).
func (g *gqlUpstream) Authorize(ctx context.Context, req *http.Request) error {
	return g.auth.authorize(ctx, req)
}

// Unauthorized drops a fetched token after a refusal, and says whether asking again with a new one is worth it (Authorizer).
func (g *gqlUpstream) Unauthorized() bool { return g.auth.drop() }

// Resolve serves a named question to a full caller, with its variables checked; a reader is not served, nor anything not named.
func (g *gqlUpstream) Resolve(path, rawQuery string, scope Scope, _ time.Time) (string, bool, bool) {
	return g.resolve(path, rawQuery, scope)
}

// resolve is Resolve for an upstream that has adjusted the caller's parameters first.
func (g *gqlUpstream) resolve(path, rawQuery string, scope Scope) (string, bool, bool) {
	q, ok := g.queries["/"+strings.Trim(path, "/")]
	if !ok || scope != ScopeFull {
		return "", false, false
	}
	u, ok := q.url(g.endpoint, rawQuery)
	return u, false, ok
}
