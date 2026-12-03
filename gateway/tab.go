package main

import (
	"bytes"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// tabUpstream is the TAB racing API (api.tab.com.au, or the beta one, or a stand-in for it such as the fake API). It is served at
//
//	GET /tab/v1/tab-info-service/racing/dates
//	GET /tab/v1/tab-info-service/racing/dates/<date>/meetings
//	GET /tab/v1/tab-info-service/racing/dates/<date>/meetings/<R|H|G>/<venue>/races/<n>
//
// that is, at TAB's own paths behind /tab, so anything written for TAB works by changing its base URL. A reader (ScopeRead) gets those three
// shapes, with the configured jurisdiction, and a copy that is not held is fetched only for dates close to today. A full caller (ScopeFull)
// may ask for anything under .../racing/dates (a race's form, its exacta approximates, a tote's own jurisdiction) with its own query.
type tabUpstream struct {
	root         string        // the dates endpoint, e.g. https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/
	jurisdiction string        // appended as ?jurisdiction= when a request has none
	listingTTL   time.Duration // how long the day's meetings listing is reused; 0 is gwDefaultListTL
	rps          int           // most requests per second
}

func newTabUpstream(root, jurisdiction string, rps int, listingTTL time.Duration) *tabUpstream {
	return &tabUpstream{root: root, jurisdiction: jurisdiction, rps: rps, listingTTL: listingTTL}
}

func (t *tabUpstream) Name() string  { return "tab" }
func (t *tabUpstream) Label() string { return "TAB API" }
func (t *tabUpstream) RPS() int      { return t.rps }

// base is the racing API's own address, without the /dates: https://api.beta.tab.com.au/v1/tab-info-service/racing.
func (t *tabUpstream) base() string {
	return strings.TrimSuffix(strings.TrimRight(t.root, "/"), "/dates")
}

// basePath is base's path: /v1/tab-info-service/racing.
func (t *tabUpstream) basePath() string {
	u, err := url.Parse(t.base())
	if err != nil {
		return ""
	}
	return strings.TrimRight(u.Path, "/")
}

// What each kind of TAB data is worth. Variables rather than constants so tests can shrink them.
var (
	gwOldDataTTL    = 6 * time.Hour
	gwDatesTTL      = 5 * time.Minute
	gwResultedTTL   = 30 * time.Minute
	gwFarTTL        = 10 * time.Minute
	gwMidTTL        = 2 * time.Minute
	gwNearTTL       = 20 * time.Second
	gwFormTTL       = 10 * time.Minute // a race's form (.../races/N/form): it changes slowly, so it is kept as long as the graphics server is willing to (formMaxAge)
	gwFarAfter      = 60 * time.Minute
	gwMidAfter      = 15 * time.Minute
	gwDefaultListTL = 20 * time.Second
	gwNextToGoTTL   = 10 * time.Second // the next-to-go list: a race leaves it when it closes
)

var (
	racePathRe     = regexp.MustCompile(`/dates/(\d{4}-\d\d-\d\d)/meetings/[A-Za-z]/[^/]+/races/[^/]+$`)
	formPathRe     = regexp.MustCompile(`/dates/(\d{4}-\d\d-\d\d)/meetings/[A-Za-z]/[^/]+/races/[^/]+/form$`)
	meetingsPathRe = regexp.MustCompile(`/dates/(\d{4}-\d\d-\d\d)/meetings/?$`)
)

// TTL says how long a copy of u is good for, given what it contains.
// body is nil when nothing is cached yet.
func (t *tabUpstream) TTL(u string, body []byte, now time.Time) time.Duration {
	p, err := url.Parse(u)
	if err != nil {
		return gwNearTTL
	}
	path := strings.TrimRight(p.Path, "/")
	if m := meetingsPathRe.FindStringSubmatch(p.Path); m != nil {
		if old(m[1], now) {
			return gwOldDataTTL
		}
		return t.listingTTLOrDefault()
	}
	if m := racePathRe.FindStringSubmatch(p.Path); m != nil {
		if old(m[1], now) {
			return gwOldDataTTL
		}
		return raceTTL(body, now)
	}
	// A race's form is not a race detail (its path goes on past the race number), so it would fall through to the 20 s default below; it is slow data.
	if m := formPathRe.FindStringSubmatch(path); m != nil {
		if old(m[1], now) {
			return gwOldDataTTL
		}
		return gwFormTTL
	}
	if strings.HasSuffix(path, "/dates") {
		return gwDatesTTL
	}
	if strings.HasSuffix(path, "/next-to-go/races") {
		return gwNextToGoTTL
	}
	return gwNearTTL
}

// listingTTL is a little under the poll interval, so each poll gets fresh data
// but a faster caller doesn't cause extra requests.
func (t *tabUpstream) listingTTLOrDefault() time.Duration {
	if t.listingTTL > 0 {
		return t.listingTTL
	}
	return gwDefaultListTL
}

// old reports whether a YYYY-MM-DD date is before yesterday (UTC), when
// nothing about it is going to change.
func old(date string, now time.Time) bool {
	d, err := time.Parse("2006-01-02", date)
	return err == nil && d.Before(now.UTC().AddDate(0, 0, -2))
}

// raceTTL reads a race's status and start time from its detail. A race hours
// away barely changes, one about to close changes constantly, and a resulted
// one is done.
func raceTTL(body []byte, now time.Time) time.Duration {
	if body == nil {
		return gwNearTTL
	}
	var r struct {
		Status  string          `json:"raceStatus"`
		Start   string          `json:"raceStartTime"`
		Results json.RawMessage `json:"results"`
	}
	if json.Unmarshal(body, &r) != nil {
		return gwMidTTL
	}
	switch strings.ToLower(r.Status) {
	case "paying", "final", "abandoned":
		return gwResultedTTL
	case "closed", "interim":
		return gwNearTTL
	}
	if len(bytes.TrimSpace(r.Results)) > 2 && string(bytes.TrimSpace(r.Results)) != "null" {
		return gwResultedTTL
	}
	start, err := time.Parse(time.RFC3339, r.Start)
	if err != nil {
		return gwMidTTL
	}
	switch until := start.Sub(now); {
	case until > gwFarAfter:
		return gwFarTTL
	case until > gwMidAfter:
		return gwMidTTL
	}
	return gwNearTTL
}

var (
	servedDates    = regexp.MustCompile(`^/dates/?$`)
	servedMeetings = regexp.MustCompile(`^/dates/(\d{4}-\d\d-\d\d)/meetings/?$`)
	servedRace     = regexp.MustCompile(`^/dates/(\d{4}-\d\d-\d\d)/meetings/[A-Za-z]/[A-Za-z0-9_-]{1,20}/races/[A-Za-z0-9%_.-]{1,40}$`)
	// fullPath is any path under /dates made of ordinary segments: no empty or dot segments, so it cannot climb out of the API. A segment may have
	// parentheses, as futures markets and overseas venues do ("Golden Eagle (All In)", "Southwell (GBR)").
	fullPath = regexp.MustCompile(`^/dates(/[A-Za-z0-9%_~()-][A-Za-z0-9%_.~()-]{0,59}){0,14}/?$`)
	// servedNextToGo is TAB's next-to-go list: the races still to close across every code, soonest first, as the strip on TAB's site shows them. It is
	// one URL about now, so a reader may ask for it too: it cannot be used to sweep the API.
	servedNextToGo = regexp.MustCompile(`^/next-to-go/races/?$`)
)

// Resolve maps a request path (the part after /tab, which repeats the upstream's own path) to the TAB URL.
func (t *tabUpstream) Resolve(path, rawQuery string, scope Scope, now time.Time) (u string, cacheOnly, ok bool) {
	bp := t.basePath()
	if bp == "" || !strings.HasPrefix(path, bp+"/") {
		return "", false, false
	}
	sub := strings.TrimPrefix(path, bp)
	var date string
	switch {
	case servedNextToGo.MatchString(sub):
	case scope == ScopeFull:
		if !fullPath.MatchString(sub) {
			return "", false, false
		}
	case servedDates.MatchString(sub):
	case servedMeetings.MatchString(sub):
		date = servedMeetings.FindStringSubmatch(sub)[1]
	case servedRace.MatchString(sub):
		date = servedRace.FindStringSubmatch(sub)[1]
	default:
		return "", false, false
	}
	u = t.base() + strings.TrimRight(sub, "/")
	q := url.Values{}
	if scope == ScopeFull {
		// The caller's own query (a tote's jurisdiction, a channel), tidied; a request without a jurisdiction gets the configured one.
		if parsed, err := url.ParseQuery(rawQuery); err == nil {
			q = parsed
		}
	}
	// Every URL carries a jurisdiction, as TAB's own links do (the meetings link ends ?jurisdiction=NSW), so every caller shares one cached copy
	// and one request per URL.
	if q.Get("jurisdiction") == "" {
		q.Set("jurisdiction", t.jurisdiction)
	}
	if date == "" && strings.TrimRight(sub, "/") == "/dates" {
		u += "/" // the dates list is asked for with its trailing slash, as TAB_API_ROOT has it
	}
	u += "?" + q.Encode()
	if date != "" {
		d, err := time.Parse("2006-01-02", date)
		cacheOnly = err != nil || d.Before(now.UTC().AddDate(0, 0, -1).Truncate(24*time.Hour)) || d.After(now.UTC().AddDate(0, 0, 2))
	}
	return u, cacheOnly, true
}

var tabHostRe = regexp.MustCompile(`https?://[^"/\\]*tab\.com\.au/v1/tab-info-service/racing`)

// RewriteLinks points TAB's links at the gateway, so a client following them stays on it. publicBase is the gateway's address with /tab.
func (t *tabUpstream) RewriteLinks(body []byte, publicBase string) []byte {
	to := []byte(publicBase + t.basePath())
	body = tabHostRe.ReplaceAll(body, to)
	// A stand-in for TAB (the fake API) has its own host.
	if up := t.base(); up != "" && !strings.Contains(up, "tab.com.au") {
		body = []byte(strings.ReplaceAll(string(body), up, string(to)))
	}
	return body
}
