package main

import "time"

// Upstream is one outside API the gateway fronts. The Engine (engine.go) does what every upstream needs (cache, share, rate limit, back off);
// an Upstream says what is particular to this API: which paths a caller may ask for and what they map to, how long each kind of answer is
// worth keeping, and how the links inside an answer are pointed back at the gateway. tab.go is the first; a second API is another file that
// satisfies this interface and one line in main.go.
type Upstream interface {
	// Name is the first segment of the paths it is served at ("tab": /tab/...), and the folder of its cache.
	Name() string
	// Label is how messages and logs name it ("TAB API").
	Label() string
	// RPS is the most requests per second it may be sent, across all callers.
	RPS() int
	// TTL says how long a copy of upstream URL u is good for, given what it contains (body is nil when nothing is cached yet).
	TTL(u string, body []byte, now time.Time) time.Duration
	// Resolve maps a request (the path after /<name>, and its raw query) to the upstream URL, for a caller with that scope; ok is false for a
	// path that is not served. cacheOnly says a copy that is not held must not be fetched (a date far from today, for a reader).
	Resolve(path, rawQuery string, scope Scope, now time.Time) (u string, cacheOnly, ok bool)
	// RewriteLinks points the upstream's own links in a response at the gateway, so a caller following them stays on it. publicBase is where
	// this upstream is served from, with no trailing slash (https://gateway.example/tab).
	RewriteLinks(body []byte, publicBase string) []byte
}

// Scope is what a caller's key allows.
type Scope int

const (
	// ScopeRead is for another system that wants the data (the Tips Portal): only the paths an upstream lists for readers, and a request for
	// something not held is fetched only for data that is current, so it can't be used to sweep the upstream.
	ScopeRead Scope = iota
	// ScopeFull is for the system that runs on this data (the graphics server): any path under the upstream's API, with its own query, and
	// it may ask for a refresh. Still shares the cache, the budget and the breaker.
	ScopeFull
)

func (s Scope) String() string {
	if s == ScopeFull {
		return "full"
	}
	return "read"
}
