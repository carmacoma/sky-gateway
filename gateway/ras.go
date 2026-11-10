package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// rasUpstream is Racing and Sports' GraphQL API (docs/RAS.md). We take from it only what TAB does not have: speed maps, RAS comments, ratings, gear
// changes, silks, and after a race its sectional times and in-running positions.
//
// A caller does not send GraphQL. It asks one of the named questions below (/ras/meetings?date=..., /ras/speedmaps?date=..., /ras/race?id=...,
// /ras/running?id=...), and the
// gateway turns that into a fixed query document with checked variables, asked as a GET (the API takes queries as GET, which keeps the engine's
// one way of asking). So nothing can ask the API anything else, every question is one cache entry, and the documents are sized under the API's
// complexity limit (10,000 points a query). Only the full scope may ask.
//
// Every request needs a bearer token (rasAuth): either a fixed one (RAS_TOKEN, e.g. the public DEMO token) or one fetched with the account's client
// ID and secret from RAS's sign-in server, renewed before it expires. The token goes in a header, never in the URL, so it is not in any log or error.
type rasUpstream struct {
	endpoint *url.URL // the GraphQL endpoint, e.g. https://demogql.dev.racingandsports.com/query
	ttl      time.Duration
	rps      int
	auth     *rasAuth
}

// newRasUpstream returns nil for an endpoint that is not an http(s) URL with a path, or without a way to get a token.
func newRasUpstream(raw string, ttl time.Duration, rps int, auth *rasAuth) *rasUpstream {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.Trim(u.Path, "/") == "" || auth == nil {
		return nil
	}
	u.RawQuery, u.Fragment = "", ""
	return &rasUpstream{endpoint: u, ttl: ttl, rps: max(rps, 1), auth: auth}
}

func (r *rasUpstream) Name() string                              { return "ras" }
func (r *rasUpstream) Label() string                             { return "Racing and Sports API" }
func (r *rasUpstream) RPS() int                                  { return r.rps }
func (r *rasUpstream) RewriteLinks(body []byte, _ string) []byte { return body }

// rasQuery is one named question: its GraphQL document and the variables a caller may set, each checked.
type rasQuery struct {
	op   string
	doc  string
	vars []rasVar
}

type rasVar struct {
	param, name string // the caller's query parameter, and the GraphQL variable it becomes
	re          *regexp.Regexp
	required    bool
	// value turns the checked parameter into the variable's JSON value (a list, say); nil: the parameter as a string.
	value func(string) any
}

// rasList is a comma-separated parameter as a list.
func rasList(s string) any { return strings.Split(s, ",") }

// rasJurisdictions is AUS-NSW,AUS-VIC as RAS's TrackJurisdictionInput list.
func rasJurisdictions(s string) any {
	var out []map[string]string
	for _, p := range strings.Split(s, ",") {
		country, region, _ := strings.Cut(p, "-")
		out = append(out, map[string]string{"countryCode": country, "region": region})
	}
	return out
}

var (
	rasDate = regexp.MustCompile(`^\d{4}-\d\d-\d\d$`)
	// RAS graph IDs are opaque base64 text (cmFzOjE6UmFjZTo0MTA1MzAw); cursors are longer base64.
	rasID     = regexp.MustCompile(`^[A-Za-z0-9+/=_-]{4,128}$`)
	rasCursor = regexp.MustCompile(`^[A-Za-z0-9+/=_-]{1,512}$`)
	// A list of racing codes (THOROUGHBRED,HARNESS) and of places, each a track's ISO alpha-3 country and its state or region (AUS-NSW,AUS-VIC).
	rasCodes  = regexp.MustCompile(`^(THOROUGHBRED|HARNESS|GREYHOUND|ARABIAN)(,(THOROUGHBRED|HARNESS|GREYHOUND|ARABIAN)){0,3}$`)
	rasPlaces = regexp.MustCompile(`^[A-Z]{3}-[A-Za-z]{2,4}(,[A-Z]{3}-[A-Za-z]{2,4}){0,9}$`)
)

// rasQueries are the questions served, by the path after /ras. Complexity, measured against the API on 2026-11-09: meetings about 7,800 a page,
// speedmaps about 8,250 a page, meetingspeedmaps about 5,400, race about 4,400, running about 4,700, so each stays under the 10,000 limit.
var rasQueries = map[string]rasQuery{
	// A day's meetings, 40 a page, with each meeting's races (number, start, status) and the providers' own IDs, to match them to TAB's venues.
	// More than 40 meetings: ask again with after=<pageInfo.endCursor>.
	"/meetings": {
		op: "RasMeetings",
		doc: `query RasMeetings($date: Date!, $after: Cursor) {
			meetings(filter: {date: $date}, first: 40, after: $after) {
				nodes {
					id date racingCode firstRaceAt
					track { id name abbreviation country region timeZone externalIds(first: 3) { nodes { value source { code } } } }
					externalIds(first: 5) { nodes { value source { code } } }
					races(first: 20) { nodes { id number name status scheduledStartAt } }
				}
				pageInfo { hasNextPage endCursor }
			}
		}`,
		vars: []rasVar{
			{param: "date", name: "date", re: rasDate, required: true},
			{param: "after", name: "after", re: rasCursor},
		},
	},
	// A day's speed maps in one question, without finding the meetings first (the way RAS's own example does it, docs/RAS.md): the races of that
	// local date, of the racing codes asked for (codes=THOROUGHBRED,HARNESS) at tracks in the places asked for (places=AUS-NSW,AUS-VIC; none: all the
	// account may read), 30 a page, each with RAS's speed map and every runner's pace word. More than 30 races: ask again with after=<endCursor>. A map
	// whose entries.totalCount is more than the entries returned, or whose pageInfo.hasNextPage is true, is incomplete.
	"/speedmaps": {
		op: "RasSpeedMaps",
		doc: `query RasSpeedMaps($date: Date!, $codes: [RacingCode!], $places: [TrackJurisdictionInput!], $after: Cursor) {
			races(filter: {fromDate: $date, throughDate: $date, racingCodes: $codes, trackJurisdictions: $places}, first: 30, after: $after) {
				nodes {
					id number name scheduledStartAt
					meeting { id date racingCode track { name country region } }
					speedMaps(first: 1) {
						nodes { id phase source { code } entries(first: 25) { totalCount nodes { availability description expectedPosition score scoreScale run { runnerNumber entryStatus } } } }
						pageInfo { hasNextPage }
					}
				}
				pageInfo { hasNextPage endCursor }
			}
		}`,
		vars: []rasVar{
			{param: "date", name: "date", re: rasDate, required: true},
			{param: "codes", name: "codes", re: rasCodes, value: rasList},
			{param: "places", name: "places", re: rasPlaces, value: rasJurisdictions},
			{param: "after", name: "after", re: rasCursor},
		},
	},
	// One meeting's races and their RAS speed maps (the meeting's RAS ID from /meetings), up to 20 races: what the graphics server asks for the venues
	// the controllers have chosen (docs/RAS.md). A map whose entries.totalCount is more than the entries returned is incomplete.
	"/meetingspeedmaps": {
		op: "RasMeetingSpeedMaps",
		doc: `query RasMeetingSpeedMaps($id: ID!) {
			meeting(id: $id) {
				id date racingCode
				track { id name country region }
				races(first: 20) {
					nodes {
						id number name scheduledStartAt
						speedMaps(first: 1) {
							nodes { id phase source { code } entries(first: 25) { totalCount nodes { availability description expectedPosition score scoreScale run { runnerNumber entryStatus } } } }
							pageInfo { hasNextPage }
						}
					}
					pageInfo { hasNextPage }
				}
			}
		}`,
		vars: []rasVar{{param: "id", name: "id", re: rasID, required: true}},
	},
	// One race before it runs: its comments and speed maps, and each runner's silks, gear changes, comments and ratings.
	"/race": {
		op: "RasRace",
		doc: `query RasRace($id: ID!) {
			race(id: $id) {
				id number name status statusCode scheduledStartAt actualStartAt updatedAt
				meeting { id date racingCode track { name } }
				comments(first: 10) { nodes { text source { code } updatedAt } }
				speedMaps(first: 4) { nodes { phase source { code } entries(first: 24) { nodes { run { runnerNumber } availability expectedPosition score scoreScale description } } } }
				runs(first: 24) {
					nodes {
						runnerNumber publishedName entryStatus
						silks { description image { url } }
						gearChanges(first: 8) { nodes { order equipment action description } }
						comments(first: 5) { nodes { text source { code } updatedAt } }
						ratings(first: 8) { nodes { name value unit source { code } updatedAt } }
					}
				}
			}
		}`,
		vars: []rasVar{{param: "id", name: "id", re: rasID, required: true}},
	},
	// One race after it has run: the race's and each runner's sectional times, and each runner's positions in running.
	"/running": {
		op: "RasRunning",
		doc: `query RasRunning($id: ID!) {
			race(id: $id) {
				id number status
				sectionals(first: 30) { nodes { order label fromMetres toMetres distanceMetres seconds basis isEstimated source { code } } }
				runs(first: 24) {
					nodes {
						runnerNumber
						sectionals(first: 12) { nodes { order label fromMetres toMetres distanceMetres seconds basis isEstimated source { code } } }
						inRunning(first: 12) { nodes { order label distanceFromStartMetres position } }
					}
				}
			}
		}`,
		vars: []rasVar{{param: "id", name: "id", re: rasID, required: true}},
	},
}

// compactDoc folds a query document onto one line, so the URL is short and the same document is always the same URL.
func compactDoc(doc string) string { return strings.Join(strings.Fields(doc), " ") }

// Resolve serves a named question to a full caller, with its variables checked; a reader is not served, nor anything not named.
func (r *rasUpstream) Resolve(path, rawQuery string, scope Scope, _ time.Time) (string, bool, bool) {
	q, ok := rasQueries["/"+strings.Trim(path, "/")]
	if !ok || scope != ScopeFull {
		return "", false, false
	}
	u, ok := q.url(r.endpoint, rawQuery)
	return u, false, ok
}

// url is the question asked as a GET to a GraphQL endpoint, with the caller's parameters (rawQuery) checked and turned into its variables; ok is
// false for a parameter that is missing or does not match. Parameters it does not name are dropped. Also used by betmakers.go.
func (q rasQuery) url(endpoint *url.URL, rawQuery string) (string, bool) {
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

// How long an answer is worth. r.ttl (RAS_SECONDS) is the base; the others are variables so tests can shrink them.
var (
	rasFarTTL   = 10 * time.Minute // the race is more than rasFarAfter away: its comments and speed map barely change
	rasDoneTTL  = 30 * time.Minute // the race is final or will not be run, or its sectionals are in: nothing changes again
	rasFarAfter = 60 * time.Minute
	// rasErrorTTL is the life of an answer that carries GraphQL errors: short, so a passing error clears soon, but not zero, so an error that stays
	// (a field the account may not read, the complexity limit) costs one call every few seconds rather than one each time it is asked.
	rasErrorTTL = 5 * time.Second
)

// rasDone are the race statuses after which nothing about the race changes.
var rasDone = map[string]bool{"FINAL": true, "ABANDONED": true, "CANCELLED": true, "VOID": true}

// TTL says how long a copy is good for. The API answers some errors with a 200 and an errors list (a field the account may not read, the complexity
// limit): such an answer is worth only rasErrorTTL, so it is not kept as if it were good. A race's answer is worth more the further away the race
// is, and a finished race's sectionals, once they are in, do not change.
func (r *rasUpstream) TTL(u string, body []byte, now time.Time) time.Duration {
	if body == nil {
		return r.ttl
	}
	var a struct {
		Errors []json.RawMessage `json:"errors"`
		Data   struct {
			Race *struct {
				Status     string    `json:"status"`
				Start      time.Time `json:"scheduledStartAt"`
				Sectionals rasNodes  `json:"sectionals"`
				Runs       struct {
					Nodes []struct {
						Sectionals rasNodes `json:"sectionals"`
						InRunning  rasNodes `json:"inRunning"`
					} `json:"nodes"`
				} `json:"runs"`
			} `json:"race"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &a) != nil || len(a.Errors) > 0 {
		return min(rasErrorTTL, r.ttl)
	}
	race := a.Data.Race
	if race == nil {
		return r.ttl
	}
	op := ""
	if p, err := url.Parse(u); err == nil {
		op = p.Query().Get("operationName")
	}
	if op != "RasRace" && op != "RasRunning" {
		return r.ttl // a day-wide question (meetings, speed maps): r.ttl
	}
	if op == "RasRunning" {
		in := len(race.Sectionals.Nodes) > 0
		for _, n := range race.Runs.Nodes {
			in = in || len(n.Sectionals.Nodes) > 0 || len(n.InRunning.Nodes) > 0
		}
		if in {
			return max(rasDoneTTL, r.ttl)
		}
		return r.ttl
	}
	switch {
	case rasDone[race.Status]:
		return max(rasDoneTTL, r.ttl)
	case !race.Start.IsZero() && race.Start.Sub(now) > rasFarAfter:
		return max(rasFarTTL, r.ttl)
	}
	return r.ttl
}

type rasNodes struct {
	Nodes []json.RawMessage `json:"nodes"`
}

// Authorize puts the bearer token on a request (Authorizer, engine.go).
func (r *rasUpstream) Authorize(ctx context.Context, req *http.Request) error {
	tok, err := r.auth.token(ctx)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	return nil
}

// Unauthorized drops a fetched token after a 401, and says whether asking again with a new one is worth it (Authorizer).
func (r *rasUpstream) Unauthorized() bool { return r.auth.drop() }

// rasAuth gives the bearer token. With a fixed token (RAS_TOKEN) it is that, always. With client credentials it fetches one from the sign-in server
// (grant_type=client_credentials) and keeps it until rasRenewBefore its expiry, so a request never goes out with a token about to lapse.
type rasAuth struct {
	fixed                      string
	tokenURL, clientID, secret string
	client                     *http.Client

	mu      sync.Mutex
	tok     string
	expires time.Time
	got     time.Time
}

var (
	rasRenewBefore = time.Minute      // a token this close to its expiry is renewed before use
	rasFreshToken  = 30 * time.Second // a 401 with a token fetched this recently is the account's answer, not an expired token
)

// newRasAuth returns nil unless it has a fixed token, or all three of the token URL (http(s)), client ID and secret.
func newRasAuth(fixed, tokenURL, clientID, secret string) *rasAuth {
	if fixed = strings.TrimSpace(fixed); fixed != "" {
		return &rasAuth{fixed: fixed}
	}
	u, err := url.Parse(strings.TrimSpace(tokenURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || clientID == "" || secret == "" {
		return nil
	}
	return &rasAuth{tokenURL: u.String(), clientID: clientID, secret: secret, client: newAPIClient()}
}

// mode says how the token is got, for the start-up line (never the token or the secret).
func (a *rasAuth) mode() string {
	if a.fixed != "" {
		return "fixed token"
	}
	return "client " + a.clientID
}

func (a *rasAuth) token(ctx context.Context) (string, error) {
	if a.fixed != "" {
		return a.fixed, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock() // one fetch at a time; the others wait for it and use its token
	if a.tok != "" && time.Until(a.expires) > rasRenewBefore {
		return a.tok, nil
	}
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {a.clientID}, "client_secret": {a.secret}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent) // the sign-in server is behind Cloudflare, which refuses some clients' default names (error 1010)
	resp, err := a.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("RAS sign-in: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("RAS sign-in: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		// The sign-in server's error is an OAuth error code and description ("invalid_client"); it does not repeat the secret.
		return "", fmt.Errorf("RAS sign-in: %s: %s", resp.Status, describeErrorBody(body))
	}
	var t struct {
		Token   string `json:"access_token"`
		Expires int    `json:"expires_in"`
	}
	if json.Unmarshal(body, &t) != nil || t.Token == "" || t.Expires <= 0 {
		return "", errors.New("RAS sign-in: the answer has no access_token and expires_in")
	}
	a.tok, a.got, a.expires = t.Token, time.Now(), time.Now().Add(time.Duration(t.Expires)*time.Second)
	return a.tok, nil
}

// drop forgets a fetched token, so the next request fetches a new one. It reports whether that is worth doing: not for a fixed token, nor for one
// fetched moments ago (the API is refusing the account, and asking again will not change that).
func (a *rasAuth) drop() bool {
	if a.fixed != "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	had := a.tok != "" && time.Since(a.got) > rasFreshToken
	a.tok = ""
	return had
}
