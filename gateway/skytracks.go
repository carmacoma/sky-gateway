package main

import (
	"net/url"
	"strings"
	"time"
)

// skyTracksUpstream is Sky's track list (the dashboard's /tracks/getskytracklist): every track Sky knows, in all three racing types, with its Sky code (TrackCode), its
// Bravo code (the TAB venueMnemonic), its name, state and whether it is active. Like the DigiAPI it answers only from Sky's own network (the NUC's), so the gateway is the
// one thing that asks it. It is one answer of about 650 KB that changes rarely (a track is added now and then), so it is kept for a week (SKY_TRACKS_SECONDS) and asked
// again after that, or when a full caller forces it (the monitoring page's read-now button).
//
// One path is served, /skytracks/list, to the full scope only, with no query: the address is the one in SKY_TRACKS_URL, so nothing else on that host can be asked for.
type skyTracksUpstream struct {
	target *url.URL
	ttl    time.Duration
}

// newSkyTracksUpstream returns nil for an address that is not an http(s) URL with a path.
func newSkyTracksUpstream(raw string, ttl time.Duration) *skyTracksUpstream {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.Trim(u.Path, "/") == "" {
		return nil
	}
	u.RawQuery, u.Fragment = "", ""
	return &skyTracksUpstream{target: u, ttl: ttl}
}

func (s *skyTracksUpstream) Name() string                                { return "skytracks" }
func (s *skyTracksUpstream) Label() string                               { return "Sky track list" }
func (s *skyTracksUpstream) RPS() int                                    { return 1 }
func (s *skyTracksUpstream) TTL(string, []byte, time.Time) time.Duration { return s.ttl }
func (s *skyTracksUpstream) RewriteLinks(body []byte, _ string) []byte   { return body }

// Resolve serves /list to a full caller and nothing else. A query is refused (the list takes none), so one question is one cache entry.
func (s *skyTracksUpstream) Resolve(path, rawQuery string, scope Scope, _ time.Time) (string, bool, bool) {
	if scope != ScopeFull || strings.Trim(path, "/") != "list" || rawQuery != "" {
		return "", false, false
	}
	return s.target.String(), false, true
}
