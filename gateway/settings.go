package main

import (
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The settings shape every upstream shares (docs/EGRESS-GATEWAY.md, "One settings shape for every upstream"): each reads the same names with its
// own prefix, so a new upstream is a line in upstreamSpecs, not new code in config.go, and gateway/docker-compose.yml lists them by the pattern
// (TestComposeFileListsEverySetting checks it).
//
//	<NAME>_URL                                            the API's address; empty leaves the upstream out (TAB has a default)
//	<NAME>_SECONDS                                        the default time to live of a copy
//	<NAME>_RPS or <NAME>_INTERVAL_MS                      the rate, or the least gap between two requests (the gap wins when both are set)
//	<NAME>_BUDGET                                         calls allowed an hour, for an API that counts them (none: no budget)
//	<NAME>_TOKEN                                          a fixed token            } only for an upstream that signs in (auth below)
//	<NAME>_CLIENT_ID, <NAME>_CLIENT_SECRET, <NAME>_TOKEN_URL  OAuth client credentials }
//
// A client certificate (<NAME>_CERT, <NAME>_KEY) joins when an upstream needs one. The names from before the shape (TAB_API_ROOT, GATEWAY_RPS,
// GATEWAY_LISTING_SECONDS, SKY_TRACKS_HOURS) are still read, as the old names of the new ones; a new name that is set wins. A name must not be one the
// graphics server reads too, since the two often share a .env (TestNoSettingIsAlsoTheServers).

// upstreamSettings is one upstream's settings, read by readUpstream.
type upstreamSettings struct {
	Prefix   string
	URL      string
	TTL      time.Duration
	RPS      int
	Interval time.Duration // the least gap between two requests; 0: from RPS
	Budget   int           // calls an hour; 0: none
	// Only for an upstream that signs in. Never logged.
	Token, TokenURL, ClientID, Secret string
	OldNames                          []string // the old names this was read from, for the start-up log
}

// gap is the least time between two requests: Interval, or a second over RPS.
func (s upstreamSettings) gap() time.Duration {
	if s.Interval > 0 {
		return s.Interval
	}
	return time.Second / time.Duration(max(s.RPS, 1))
}

// upstreamSpec says what an upstream reads and its defaults.
type upstreamSpec struct {
	prefix   string
	url      string        // default address ("": the upstream is left out unless <NAME>_URL is set)
	ttl      time.Duration // default <NAME>_SECONDS
	rps      int           // default <NAME>_RPS
	interval time.Duration // default <NAME>_INTERVAL_MS (0: from the rate)
	tokenURL string        // default <NAME>_TOKEN_URL
	auth     bool          // reads _TOKEN, _CLIENT_ID, _CLIENT_SECRET and _TOKEN_URL
	old      map[string]oldName
}

// oldName is the name a setting had before the shape, and what one of its units is in the new name's (SKY_TRACKS_HOURS: 3600 seconds).
type oldName struct {
	name  string
	scale int
}

// The upstreams' settings. Defaults are those the gateway had before the shape.
var (
	specTab = upstreamSpec{prefix: "TAB", url: "https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/", ttl: 20 * time.Second, rps: 4,
		old: map[string]oldName{"_URL": {"TAB_API_ROOT", 1}, "_RPS": {"GATEWAY_RPS", 1}, "_SECONDS": {"GATEWAY_LISTING_SECONDS", 1}}}
	specFeed      = upstreamSpec{prefix: "TIPS_FEED", ttl: 30 * time.Second, rps: 1}
	specDigi      = upstreamSpec{prefix: "DIGIAPI", ttl: 30 * time.Second, rps: 1, interval: 5 * time.Second}
	specSkyTracks = upstreamSpec{prefix: "SKY_TRACKS", ttl: 168 * time.Hour, rps: 1, old: map[string]oldName{"_SECONDS": {"SKY_TRACKS_HOURS", 3600}}}
	// Sky's silks host is SILKS_HOST, not SILKS: SILKS_URL is the graphics server's own setting (where the displays reach the gateway's /silks), in the
	// same .env, and the gateway must not take it for the host it fetches from.
	specSilks = upstreamSpec{prefix: "SILKS_HOST", ttl: 7 * 24 * time.Hour, rps: 5}
	// The dev realm's sign-in server: the one the account in use was issued on (docs/RAS.md).
	specRas = upstreamSpec{prefix: "RAS", ttl: 30 * time.Second, rps: 2, auth: true, tokenURL: "https://sso.dev.racingandsports.com/realms/ras/protocol/openid-connect/token"}
	// The integration environment's issuer (docs/betmakers); production has its own, given at go-live.
	specBm = upstreamSpec{prefix: "BETMAKERS", ttl: 15 * time.Second, rps: 4, auth: true, tokenURL: "https://issuer.coreapi.gcpintau.tbm.sh/oauth2/token"}

	upstreamSpecs = []upstreamSpec{specTab, specFeed, specDigi, specSkyTracks, specSilks, specRas, specBm}
)

// suffixes are the names an upstream reads after its prefix.
func (sp upstreamSpec) suffixes() []string {
	s := []string{"_URL", "_SECONDS", "_RPS", "_INTERVAL_MS", "_BUDGET"}
	if sp.auth {
		s = append(s, "_TOKEN", "_TOKEN_URL", "_CLIENT_ID", "_CLIENT_SECRET")
	}
	return s
}

// settingNames are every name of the shape the gateway reads, new names only: what gateway/docker-compose.yml must pass in.
func settingNames() []string {
	var out []string
	for _, sp := range upstreamSpecs {
		for _, suf := range sp.suffixes() {
			out = append(out, sp.prefix+suf)
		}
	}
	sort.Strings(out)
	return out
}

// readUpstream reads an upstream's settings from the environment.
func readUpstream(sp upstreamSpec) upstreamSettings {
	s := upstreamSettings{Prefix: sp.prefix}
	// get is the new name's value, else the old name's (and the old name is noted), else "".
	get := func(suffix string) (string, int) {
		if v := strings.TrimSpace(os.Getenv(sp.prefix + suffix)); v != "" {
			return v, 1
		}
		if o, ok := sp.old[suffix]; ok {
			if v := strings.TrimSpace(os.Getenv(o.name)); v != "" {
				s.OldNames = append(s.OldNames, o.name)
				return v, o.scale
			}
		}
		return "", 1
	}
	number := func(suffix string) int { // a positive whole number in the new name's unit, or 0
		v, scale := get(suffix)
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return 0
		}
		return n * scale
	}
	str := func(suffix, def string) string {
		if v, _ := get(suffix); v != "" {
			return v
		}
		return def
	}
	s.URL = str("_URL", sp.url)
	s.TTL = sp.ttl
	if n := number("_SECONDS"); n > 0 {
		s.TTL = time.Duration(n) * time.Second
	}
	s.RPS, s.Interval = sp.rps, sp.interval
	if n := number("_RPS"); n > 0 {
		s.RPS, s.Interval = n, 0 // a rate that is set replaces a default gap (the DigiAPI's 5 s)
	}
	if n := number("_INTERVAL_MS"); n > 0 {
		s.Interval = time.Duration(n) * time.Millisecond
	}
	s.Budget = number("_BUDGET")
	if sp.auth {
		s.Token = str("_TOKEN", "")
		s.TokenURL = str("_TOKEN_URL", sp.tokenURL)
		s.ClientID = str("_CLIENT_ID", "")
		s.Secret = str("_CLIENT_SECRET", "")
	}
	return s
}
