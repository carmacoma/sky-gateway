package main

import (
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// digiUpstream is Sky's Data-DigiAPI (meetings, races, race details, runners, tips, results, pools), the second API on the host the tips feed is
// on. It has no key: it answers by the caller's address (the NUC's VLAN), and it allows one call every five seconds, so the gateway is its only caller
// and spaces its requests out by Interval, not the whole-number RPS the other upstreams use.
//
// Only the full scope may ask (the Tips Portal has no use for it), only for the paths below, and only with the parameters the API takes (see digiParams;
// the portal's scripts/digiapi-crawl.mjs is where they were found out), so nothing can ask it anything else.
type digiUpstream struct {
	base     *url.URL
	ttl      time.Duration
	interval time.Duration
}

// newDigiUpstream returns nil for an address that is not an http(s) URL.
func newDigiUpstream(raw string, ttl, interval time.Duration) *digiUpstream {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil
	}
	u.Path, u.RawQuery = "", ""
	return &digiUpstream{base: u, ttl: ttl, interval: interval}
}

var (
	digiPath = regexp.MustCompile(`^/(meetings|races|racedetails|racerunners|racetips|raceresults|exoticresults|racepools|rundown|getliverundown|races-schedule-by-channel|tab-odd-runners-market-order)$`)
	// digiParams are the query parameters it passes on, each checked: the day, the state (tabState: whose card; trackState: where the track is), which of
	// Sky's servers to ask (server: a, c...), the venue (Sky's code), the race, and the racing type (R, T, G) that the runner, detail and pool answers want.
	digiParams = []struct {
		name string
		re   *regexp.Regexp
	}{
		{"date", regexp.MustCompile(`^\d{4}-\d\d-\d\d$`)},
		{"locationCode", regexp.MustCompile(`^[A-Za-z0-9]{1,12}$`)},
		{"raceNumber", regexp.MustCompile(`^\d{1,2}$`)},
		{"racingType", regexp.MustCompile(`^[A-Z]$`)},
		{"server", regexp.MustCompile(`^[a-z]$`)},
		{"tabState", regexp.MustCompile(`^[A-Za-z]{2,3}$`)},
		{"trackState", regexp.MustCompile(`^[A-Za-z]{2,3}$`)},
		// The broadcast side: the rundown's window in minutes around now, the channel and its Jupiter id (the JupiterID the race details carry), and the
		// odds market's racing type as a word ("greyhound").
		{"before", regexp.MustCompile(`^\d{1,4}$`)},
		{"after", regexp.MustCompile(`^\d{1,4}$`)},
		{"jupiterId", regexp.MustCompile(`^\d{1,4}$`)},
		{"channelName", regexp.MustCompile(`^[A-Za-z0-9_-]{1,20}$`)},
		{"channelName1", regexp.MustCompile(`^[A-Za-z0-9_-]{1,20}$`)},
		{"channelName2", regexp.MustCompile(`^[A-Za-z0-9_-]{1,20}$`)},
		{"includeBothChannels", regexp.MustCompile(`^(true|false)$`)},
		{"trackcode", regexp.MustCompile(`^[A-Za-z0-9]{1,12}$`)},
		{"raceType", regexp.MustCompile(`^[a-z]{1,12}$`)},
	}
)

func (d *digiUpstream) Name() string                                { return "digiapi" }
func (d *digiUpstream) Label() string                               { return "Data-DigiAPI" }
func (d *digiUpstream) RPS() int                                    { return 1 }
func (d *digiUpstream) Interval() time.Duration                     { return d.interval }
func (d *digiUpstream) TTL(string, []byte, time.Time) time.Duration { return d.ttl }
func (d *digiUpstream) RewriteLinks(body []byte, _ string) []byte   { return body }

// Resolve serves a listed path to a full caller, with only the parameters the API takes, each checked and in a fixed order (so one question is one
// cache entry however the caller wrote it).
func (d *digiUpstream) Resolve(path, rawQuery string, scope Scope, _ time.Time) (string, bool, bool) {
	p := "/" + strings.Trim(path, "/")
	if scope != ScopeFull || !digiPath.MatchString(p) {
		return "", false, false
	}
	in, err := url.ParseQuery(rawQuery)
	if err != nil {
		return "", false, false
	}
	var keep []string
	for _, k := range digiParams {
		if v := in.Get(k.name); v != "" {
			if !k.re.MatchString(v) {
				return "", false, false
			}
			keep = append(keep, k.name+"="+url.QueryEscape(v))
		}
	}
	sort.Strings(keep)
	u := *d.base
	u.Path = p
	u.RawQuery = strings.Join(keep, "&")
	return u.String(), false, true
}
