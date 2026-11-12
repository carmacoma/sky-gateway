package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// bmUpstream is BetMakers' RaceOdds GraphQL API, the Deltafusor endpoint (docs/betmakers): meetings, races, runners, prices and results.
//
// It is served the way ras.go serves Racing and Sports: a caller does not send GraphQL, it asks one of the named questions below (/betmakers/sources,
// /betmakers/meetings?date=..., /betmakers/meeting?id=..., /betmakers/races (next-to-go), /betmakers/race?id=...&sources=...), which the gateway
// turns into a fixed document with checked variables, asked as a GET (the endpoint takes GET as well as POST). So nothing can ask the API anything
// else, every question is one cache entry, and the documents leave out the fields BetMakers says make meetingsDated answer 429 (form, statistics,
// ratings, comments). Only the full scope may ask. Integration is https://graphql.deltafusor.gcpintau.tbm.sh/query, production
// https://ql.betmakers.com/query (each with its own issuer and credentials; DEMO-ALL works on integration only).
//
// Every request needs a bearer token (bmAuth): a fixed one (BETMAKERS_TOKEN, e.g. the integration environment's public DEMO-ALL) or one fetched with
// the account's client ID and secret from BetMakers' issuer (OAuth2 client credentials, scope graphql/api), renewed before its hour is up.
type bmUpstream struct {
	endpoint *url.URL // e.g. https://graphql.deltafusor.gcpintau.tbm.sh/query
	ttl      time.Duration
	rps      int
	auth     *bmAuth
}

// newBmUpstream returns nil for an endpoint that is not an http(s) URL with a path, or without a way to get a token.
func newBmUpstream(raw string, ttl time.Duration, rps int, auth *bmAuth) *bmUpstream {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.Trim(u.Path, "/") == "" || auth == nil {
		return nil
	}
	u.RawQuery, u.Fragment = "", ""
	return &bmUpstream{endpoint: u, ttl: ttl, rps: max(rps, 1), auth: auth}
}

func (b *bmUpstream) Name() string                              { return "betmakers" }
func (b *bmUpstream) Label() string                             { return "BetMakers RaceOdds API" }
func (b *bmUpstream) RPS() int                                  { return b.rps }
func (b *bmUpstream) RewriteLinks(body []byte, _ string) []byte { return body }

var (
	// BetMakers' IDs are opaque base64 text (cmFjZToxNTk0NTkw, checked with rasID); a source is a provider code (V, SP, OP).
	bmSources = regexp.MustCompile(`^[A-Za-z0-9_]{1,16}(,[A-Za-z0-9_]{1,16}){0,9}$`)
	// A time to the minute, in UTC (2026-11-10T03:40Z, or with :00 seconds).
	bmTime  = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d(:00)?Z$`)
	bmLimit = regexp.MustCompile(`^([1-9]|[1-9]\d|100)$`)
	// The API's own race filters, comma separated: MeetingType:HARNESS,Country:AUS. Filters with the same key are either-or, different keys both.
	bmFilters = regexp.MustCompile(`^(MeetingType:(THOROUGHBRED|HARNESS|GREYHOUND)|Country:[A-Z]{3})(,(MeetingType:(THOROUGHBRED|HARNESS|GREYHOUND)|Country:[A-Z]{3})){0,7}$`)
)

// bmMidnight is a YYYY-MM-DD date as the API's Time for a whole day: midnight UTC.
func bmMidnight(s string) any { return s + "T00:00:00Z" }

// bmMinute is a checked bmTime as the API's Time, always with seconds, so one moment is one variable.
func bmMinute(s string) any { return s[:len("2006-01-02T15:04")] + ":00Z" }

// bmInt is a checked number as a JSON number.
func bmInt(s string) any {
	n, _ := strconv.Atoi(s)
	return n
}

// bmFilterList is MeetingType:HARNESS,Country:AUS as the API's [Filter] list.
func bmFilterList(s string) any {
	var out []map[string]string
	for _, p := range strings.Split(s, ",") {
		k, v, _ := strings.Cut(p, ":")
		out = append(out, map[string]string{"key": k, "value": v})
	}
	return out
}

// The window /races covers when the caller gives no end, and the longest it may ask for (the API answers nothing at all without an end).
var (
	bmRacesWindow = 24 * time.Hour
	bmRacesMax    = 5 * 24 * time.Hour
)

// bmQueries are the questions served, by the path after /betmakers. The fields were checked against the integration endpoint's schema on 2026-11-10.
var bmQueries = map[string]rasQuery{
	// The providers the account may read: their codes are what /race's sources= takes. Asked once in a while, it barely changes.
	"/sources": {
		op:  "BmSources",
		doc: `query BmSources { sources { code name isPriceSource platformType } }`,
	},
	// A day's meetings (date is the meeting's date, midnight UTC), with each meeting's track and its races (number, start, status).
	"/meetings": {
		op: "BmMeetings",
		doc: `query BmMeetings($date: Time!) {
			meetingsDated(date: $date) {
				id type date firstRaceTime railPosition
				track { id name abbreviation country state }
				races { id number name status startTime }
			}
		}`,
		vars: []rasVar{{param: "date", name: "date", re: rasDate, required: true, value: bmMidnight}},
	},
	// One meeting (its id from /meetings), with its track and races: a venue's card without the whole day's list.
	"/meeting": {
		op: "BmMeeting",
		doc: `query BmMeeting($id: ID!) {
			meeting(id: $id) {
				id type date firstRaceTime railPosition
				track { id name abbreviation country state }
				races { id number name status startTime }
			}
		}`,
		vars: []rasVar{{param: "id", name: "id", re: rasID, required: true}},
	},
	// Races by start time, soonest first: next-to-go. from and to are UTC times to the minute (from: this minute; to: bmRacesWindow after from),
	// limit is 1 to 100 (the API's default is 10), and include and exclude are the API's filters (include=MeetingType:HARNESS,Country:AUS).
	"/races": {
		op: "BmRaces",
		doc: `query BmRaces($from: Time!, $to: Time, $limit: Int, $include: [Filter], $exclude: [Filter]) {
			races(from: $from, to: $to, limit: $limit, include: $include, exclude: $exclude) {
				id number name status startTime
				meeting { id type date track { id name country state } }
			}
		}`,
		vars: []rasVar{
			{param: "from", name: "from", re: bmTime, required: true, value: bmMinute},
			{param: "to", name: "to", re: bmTime, required: true, value: bmMinute},
			{param: "limit", name: "limit", re: bmLimit, value: bmInt},
			{param: "include", name: "include", re: bmFilters, value: bmFilterList},
			{param: "exclude", name: "exclude", re: bmFilters, value: bmFilterList},
		},
	},
	// One race: its details, each runner with its scratching state and the prices of the sources asked for (sources=V,SP), and its results from
	// those sources once it has run.
	"/race": {
		op: "BmRace",
		doc: `query BmRace($id: ID!, $sources: [String!]!) {
			race(id: $id) {
				id number name status startTime jumpTime updated class starters trackCondition weather
				race_distance { value unit }
				meeting { id type date track { name state country } }
				competitors {
					tabNo name barrier jockey trainer scratchingType emergencyIndicator lateScratchingTime
					prices(sources: $sources) { source type price displayPrice updated }
				}
				results(sources: $sources) {
					source status updated
					positions { position tabNo margin }
					dividends { type dividend dividendNumbers dividendCombinations poolSize status }
				}
			}
		}`,
		vars: []rasVar{
			{param: "id", name: "id", re: rasID, required: true},
			{param: "sources", name: "sources", re: bmSources, required: true, value: rasList},
		},
	},
	// One race's trigger states, for the BetMakers trigger controller (apps/controller-betmakers, server/betmakers.go): status, jump, the pre-jump steps with
	// their times, each runner's scratching, the results of each source (interim and final) and when each source's prices last moved. One question for every
	// indicator, asked every 2 seconds near the race (docs/BETMAKERS.md). Checked against the integration endpoint on 2026-11-12.
	"/triggers": {
		op: "BmTriggers",
		doc: `query BmTriggers($id: ID!, $sources: [String!]!) {
			race(id: $id) {
				id number name status startTime jumpTime updated
				preJumpStatus preJumpStatusHistory { status timestamp } predictJumpTime
				meeting { id type date track { name state country } }
				competitors { tabNo name scratchingType emergencyIndicator }
				results(sources: $sources, includeInterim: true) { source status created updated }
				priceSets(sources: $sources) { source type updated suspendedPrice poolSize }
			}
		}`,
		vars: []rasVar{
			{param: "id", name: "id", re: rasID, required: true},
			{param: "sources", name: "sources", re: bmSources, required: true, value: rasList},
		},
	},
	// A whole meeting's trigger data in one question, for the trigger survey (server/betmakers_survey.go): every race's status, jump, pre-jump steps, scratchings,
	// results and price sets, asked once after the meeting has finished, to log which venues have which triggers. Checked against the integration endpoint
	// on 2026-11-12 (Capalaba, 12 races, 11.7 KB, no errors).
	"/meeting-triggers": {
		op: "BmMeetingTriggers",
		doc: `query BmMeetingTriggers($id: ID!, $sources: [String!]!) {
			meeting(id: $id) {
				id type date
				track { name state country }
				races {
					id number name status startTime jumpTime
					preJumpStatus preJumpStatusHistory { status timestamp } predictJumpTime
					competitors { tabNo scratchingType }
					results(sources: $sources, includeInterim: true) { source status created updated }
					priceSets(sources: $sources) { source type updated suspendedPrice }
				}
			}
		}`,
		vars: []rasVar{
			{param: "id", name: "id", re: rasID, required: true},
			{param: "sources", name: "sources", re: bmSources, required: true, value: rasList},
		},
	},
}

// Resolve serves a named question to a full caller, with its variables checked; a reader is not served, nor anything not named.
func (b *bmUpstream) Resolve(path, rawQuery string, scope Scope, now time.Time) (string, bool, bool) {
	path = "/" + strings.Trim(path, "/")
	q, ok := bmQueries[path]
	if !ok || scope != ScopeFull {
		return "", false, false
	}
	if path == "/races" {
		if rawQuery, ok = bmRacesWindowQuery(rawQuery, now); !ok {
			return "", false, false
		}
	}
	u, ok := q.url(b.endpoint, rawQuery)
	return u, false, ok
}

// bmRacesWindowQuery fills in /races' from (this minute) and to (bmRacesWindow after from) when they are not given, and refuses a window that
// ends before it starts or is longer than bmRacesMax. With from as this minute, every caller asking next-to-go in the same minute shares one answer.
func bmRacesWindowQuery(rawQuery string, now time.Time) (string, bool) {
	in, err := url.ParseQuery(rawQuery)
	if err != nil {
		return "", false
	}
	parse := func(s string) (time.Time, bool) {
		if !bmTime.MatchString(s) {
			return time.Time{}, false
		}
		t, err := time.Parse(time.RFC3339, bmMinute(s).(string))
		return t, err == nil
	}
	var ok bool
	from := now.UTC().Truncate(time.Minute)
	if s := in.Get("from"); s != "" {
		if from, ok = parse(s); !ok {
			return "", false
		}
	}
	to := from.Add(bmRacesWindow)
	if s := in.Get("to"); s != "" {
		if to, ok = parse(s); !ok {
			return "", false
		}
	}
	if !to.After(from) || to.Sub(from) > bmRacesMax {
		return "", false
	}
	in.Set("from", from.Format("2006-01-02T15:04Z"))
	in.Set("to", to.Format("2006-01-02T15:04Z"))
	return in.Encode(), true
}

// How long an answer is worth. b.ttl (BETMAKERS_SECONDS) is the base; the others are variables so tests can shrink them.
var (
	bmSourcesTTL = time.Hour        // the account's providers
	bmFarTTL     = 10 * time.Minute // the race is more than bmFarAfter away
	bmDoneTTL    = 30 * time.Minute // the race is final or abandoned: nothing changes again
	bmFarAfter   = 60 * time.Minute
	// bmErrorTTL is the life of an answer that carries GraphQL errors (a field the account may not read): short, so a passing error clears soon.
	bmErrorTTL = 5 * time.Second
)

// bmDone are the race statuses after which nothing about the race changes (INTERIM, PROTEST and PROVISIONAL still can).
var bmDone = map[string]bool{"FINAL": true, "ABANDONED": true}

// TTL says how long a copy is good for. An answer with GraphQL errors is worth bmErrorTTL; a race's answer is worth more the further away the race is,
// and a final or abandoned race's does not change.
func (b *bmUpstream) TTL(u string, body []byte, now time.Time) time.Duration {
	if body == nil {
		return b.ttl
	}
	var a struct {
		Errors []json.RawMessage `json:"errors"`
		Data   struct {
			Race *struct {
				Status string    `json:"status"`
				Start  time.Time `json:"startTime"`
			} `json:"race"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &a) != nil || len(a.Errors) > 0 {
		return min(bmErrorTTL, b.ttl)
	}
	op := ""
	if p, err := url.Parse(u); err == nil {
		op = p.Query().Get("operationName")
	}
	race := a.Data.Race
	switch {
	case op == "BmSources":
		return max(bmSourcesTTL, b.ttl)
	case (op != "BmRace" && op != "BmTriggers") || race == nil:
		return b.ttl
	case bmDone[race.Status]:
		return max(bmDoneTTL, b.ttl)
	case !race.Start.IsZero() && race.Start.Sub(now) > bmFarAfter:
		return max(bmFarTTL, b.ttl)
	}
	return b.ttl
}

// Authorize puts the bearer token on a request (Authorizer, engine.go).
func (b *bmUpstream) Authorize(ctx context.Context, req *http.Request) error {
	tok, err := b.auth.token(ctx)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	return nil
}

// Unauthorized drops a fetched token, and says whether asking again with a new one is worth it (Authorizer).
func (b *bmUpstream) Unauthorized() bool { return b.auth.drop() }

// TokenExpired: the API answers an expired token with 403 "Token is expired" (TokenExpiry, engine.go). Its other 403, "Invalid token", is the API
// refusing the token outright (wrong scope or issuer), which a new token of the same kind will not change: that one opens the breaker.
func (b *bmUpstream) TokenExpired(code int, body []byte) bool {
	return code == http.StatusForbidden && bytes.Contains(body, []byte("Token is expired"))
}

// bmAuth gives the bearer token. With a fixed token (BETMAKERS_TOKEN) it is that, always. With client credentials it fetches one from the issuer
// (grant_type=client_credentials, scope graphql/api, the client ID and secret as HTTP Basic auth) and keeps it until bmRenewBefore its expiry.
type bmAuth struct {
	fixed                      string
	tokenURL, clientID, secret string
	client                     *http.Client

	mu      sync.Mutex
	tok     string
	expires time.Time
	got     time.Time
}

var (
	bmRenewBefore = time.Minute      // a token this close to its expiry is renewed before use (BetMakers' advice)
	bmFreshToken  = 30 * time.Second // a refusal of a token fetched this recently is the account's answer, not an expired token
)

// bmScope is the scope the GraphQL API requires: a token without it is refused with 403.
const bmScope = "graphql/api"

// newBmAuth returns nil unless it has a fixed token, or all three of the token URL (http(s)), client ID and secret.
func newBmAuth(fixed, tokenURL, clientID, secret string) *bmAuth {
	if fixed = strings.TrimSpace(fixed); fixed != "" {
		return &bmAuth{fixed: fixed}
	}
	u, err := url.Parse(strings.TrimSpace(tokenURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || clientID == "" || secret == "" {
		return nil
	}
	return &bmAuth{tokenURL: u.String(), clientID: clientID, secret: secret, client: newAPIClient()}
}

// mode says how the token is got, for the start-up line (never the token or the secret).
func (a *bmAuth) mode() string {
	if a.fixed != "" {
		return "fixed token"
	}
	return "client " + a.clientID
}

func (a *bmAuth) token(ctx context.Context) (string, error) {
	if a.fixed != "" {
		return a.fixed, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock() // one fetch at a time; the others wait for it and use its token
	if a.tok != "" && time.Until(a.expires) > bmRenewBefore {
		return a.tok, nil
	}
	form := url.Values{"grant_type": {"client_credentials"}, "scope": {bmScope}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(a.clientID, a.secret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := a.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("BetMakers sign-in: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("BetMakers sign-in: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		// The issuer's error is an OAuth error code ("invalid_client"); it does not repeat the secret.
		return "", fmt.Errorf("BetMakers sign-in: %s: %s", resp.Status, describeErrorBody(body))
	}
	var t struct {
		Token   string `json:"access_token"`
		Expires int    `json:"expires_in"`
	}
	if json.Unmarshal(body, &t) != nil || t.Token == "" || t.Expires <= 0 {
		return "", errors.New("BetMakers sign-in: the answer has no access_token and expires_in")
	}
	a.tok, a.got, a.expires = t.Token, time.Now(), time.Now().Add(time.Duration(t.Expires)*time.Second)
	return a.tok, nil
}

// drop forgets a fetched token, so the next request fetches a new one. It reports whether that is worth doing: not for a fixed token, nor for one
// fetched moments ago (the API is refusing the account, and asking again will not change that).
func (a *bmAuth) drop() bool {
	if a.fixed != "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	had := a.tok != "" && time.Since(a.got) > bmFreshToken
	a.tok = ""
	return had
}
