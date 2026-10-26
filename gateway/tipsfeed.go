package main

import (
	"net/url"
	"strings"
	"time"
)

// feedUpstream is the third-party tips feed the Tips Portal imports (see the portal's docs/FEED.md): one fixed address, e.g.
// https://sra-digiapi.skyracing.cloud/ott-tips?server=a&legacy=0&asjson=true&limit=5000, which only the machine the gateway runs on can reach. The gateway
// serves it at /tipsfeed/<the address's last path segment> whatever query a caller sends, so nothing can ask the feed anything else, and the
// portal and any other reader share one copy, one rate limit and one breaker.
type feedUpstream struct {
	target *url.URL      // the feed's address, query included
	path   string        // what a caller asks for after /tipsfeed, e.g. /ott-tips
	ttl    time.Duration // how long a copy is reused
	rps    int
}

// newFeedUpstream returns nil for an address that is not an http(s) URL with a path.
func newFeedUpstream(raw string, ttl time.Duration, rps int) *feedUpstream {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.Trim(u.Path, "/") == "" {
		return nil
	}
	return &feedUpstream{target: u, path: "/" + strings.Trim(u.Path, "/"), ttl: ttl, rps: rps}
}

func (f *feedUpstream) Name() string                                { return "tipsfeed" }
func (f *feedUpstream) Label() string                               { return "tips feed" }
func (f *feedUpstream) RPS() int                                    { return f.rps }
func (f *feedUpstream) TTL(string, []byte, time.Time) time.Duration { return f.ttl }
func (f *feedUpstream) RewriteLinks(body []byte, _ string) []byte   { return body }

// Resolve serves the one path, with the configured query, for either scope. The caller's own query is ignored.
func (f *feedUpstream) Resolve(path, _ string, _ Scope, _ time.Time) (string, bool, bool) {
	if "/"+strings.Trim(path, "/") != f.path {
		return "", false, false
	}
	return f.target.String(), false, true
}
