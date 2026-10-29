package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// silksUpstream is Sky's silks host (https://silks.skyracing.com.au): one small PNG for each runner entry, at /silks/JC<SilkColor>.png, where SilkColor is the
// number the DigiAPI's /racerunners gives the runner. It is a plain image host, not a data API, so the displays' browsers load these pictures from the
// gateway directly (serveSilk, no key: an <img> cannot send one) and the gateway keeps each picture on its disk, going to Sky's host only the first time.
// Only a path of the form /JC<digits>.png is served, so nothing else on that host can be asked for.
type silksUpstream struct {
	base *url.URL
	ttl  time.Duration
	rps  int
}

var silkPath = regexp.MustCompile(`^/JC\d{1,12}\.png$`)

// tabSilksUpstream is TAB's own silk pictures, for the runners Sky's host has no picture for (and the ones without a Sky code): TAB's silkURL of a runner is
// <TAB root>/silk/<name>, a plain image, which a display's browser cannot ask for through the gateway's keyed /tab path (and which that path does not serve), so it is
// served like Sky's, with no key, at /silks/tab/<name>, fetched once from TAB (shared, rate limited, under its own breaker) and then kept. Only a name of the characters
// TAB's silk names are made of is served, one path segment, so nothing else under TAB's root can be asked for.
type tabSilksUpstream struct {
	root string // TAB's racing root, without a trailing slash
	ttl  time.Duration
	rps  int
}

var tabSilkName = regexp.MustCompile(`^/[A-Za-z0-9%+,._()'-]{1,200}$`)

func newTabSilksUpstream(tabRoot string, ttl time.Duration, rps int) *tabSilksUpstream {
	u, err := url.Parse(strings.TrimSpace(tabRoot))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil
	}
	return &tabSilksUpstream{root: strings.TrimRight(strings.TrimSuffix(strings.TrimRight(u.String(), "/"), "/dates"), "/"), ttl: ttl, rps: rps}
}

func (s *tabSilksUpstream) Name() string                                { return "tabsilks" }
func (s *tabSilksUpstream) Label() string                               { return "TAB silks" }
func (s *tabSilksUpstream) RPS() int                                    { return s.rps }
func (s *tabSilksUpstream) TTL(string, []byte, time.Time) time.Duration { return s.ttl }
func (s *tabSilksUpstream) RewriteLinks(body []byte, _ string) []byte   { return body }

func (s *tabSilksUpstream) Resolve(path, _ string, _ Scope, _ time.Time) (string, bool, bool) {
	if !tabSilkName.MatchString(path) || strings.Contains(path, "..") {
		return "", false, false
	}
	return s.root + "/silk" + path, false, true
}

// newSilksUpstream returns nil for an address that is not an http(s) URL.
func newSilksUpstream(raw string, ttl time.Duration, rps int) *silksUpstream {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil
	}
	u.Path, u.RawQuery = "", ""
	return &silksUpstream{base: u, ttl: ttl, rps: rps}
}

func (s *silksUpstream) Name() string                                { return "silks" }
func (s *silksUpstream) Label() string                               { return "silks host" }
func (s *silksUpstream) RPS() int                                    { return s.rps }
func (s *silksUpstream) TTL(string, []byte, time.Time) time.Duration { return s.ttl }
func (s *silksUpstream) RewriteLinks(body []byte, _ string) []byte   { return body }

func (s *silksUpstream) Resolve(path, _ string, _ Scope, _ time.Time) (string, bool, bool) {
	if !silkPath.MatchString(path) {
		return "", false, false
	}
	return s.base.String() + "/silks" + path, false, true
}

// silkMiss remembers for a while that Sky's host has no picture for a code, so a display that asks for it at every draw does not send the host a call each time.
type silkMiss struct {
	mu     sync.Mutex
	till   map[string]time.Time
	recent []time.Time // when the host last said it had no picture, for the budget below
}

const silkMissFor = 10 * time.Minute

// silkMissBudget is how many codes the host may say it does not have in a minute before the gateway stops asking it about codes it has no copy of (silkMissWindow). A runner
// always has a picture, so ordinary use hardly ever misses; a client trying code after code (the path needs no key) does, and each of its guesses would cost the host a call
// and use the budget the real pictures need. Pictures already kept are still served.
const (
	silkMissBudget = 60
	silkMissWindow = time.Minute
)

// spent says whether the budget is used up now.
func (m *silkMiss) spent(now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(now)
	return len(m.recent) >= silkMissBudget
}

func (m *silkMiss) pruneLocked(now time.Time) {
	i := 0
	for i < len(m.recent) && now.Sub(m.recent[i]) >= silkMissWindow {
		i++
	}
	m.recent = m.recent[i:]
}

func (m *silkMiss) has(k string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.till[k]
	if ok && now.After(t) {
		delete(m.till, k)
		return false
	}
	return ok
}

func (m *silkMiss) add(k string, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.till == nil {
		m.till = map[string]time.Time{}
	}
	if len(m.till) > 5000 { // forget the ones that have run out first, and only if that is not enough, everything
		for c, t := range m.till {
			if now.After(t) {
				delete(m.till, c)
			}
		}
		if len(m.till) > 5000 {
			m.till = map[string]time.Time{}
		}
	}
	m.till[k] = now.Add(silkMissFor)
	m.pruneLocked(now)
	m.recent = append(m.recent, now)
}

var pngSignature = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

// serveSilk answers GET and HEAD /silks/JC<digits>.png with no key. The picture comes from the disk copy when there is one and is fetched from Sky's host
// (shared, rate limited and under the breaker like any other upstream) when there is not. Anything that is not a PNG from the host is a 502, and a code the
// host does not have is a 404 that is remembered for ten minutes. The pictures never change, so browsers may keep them for a day.
func (h *Hub) serveSilk(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		jsonError(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/silks")
	name := "silks" // Sky's; /silks/tab/<name> is TAB's (tabSilksUpstream)
	if strings.HasPrefix(path, "/tab/") {
		name, path = "tabsilks", strings.TrimPrefix(path, "/tab")
	}
	s := h.ups[name]
	if s == nil {
		jsonError(w, http.StatusNotFound, "no such upstream")
		return
	}
	u, _, ok := s.up.Resolve(path, "", ScopeRead, time.Now())
	if !ok {
		jsonError(w, http.StatusNotFound, "not a path served here")
		return
	}
	now := time.Now()
	path = name + path // the misses of the two hosts are kept apart
	if h.silkMiss.has(path, now) {
		jsonError(w, http.StatusNotFound, "silks host has no such picture")
		return
	}
	var body []byte
	if ent, have := s.eng.Peek(r.Context(), u); have {
		body = ent.body
	} else {
		if h.cacheOnly {
			jsonError(w, http.StatusNotFound, "not collected")
			return
		}
		if h.silkMiss.spent(now) {
			w.Header().Set("Retry-After", "30")
			jsonError(w, http.StatusTooManyRequests, "too many pictures the silks host does not have; try again in a little while")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		res, err := s.eng.Get(ctx, u, 0, false)
		var se *statusError
		switch {
		case errors.As(err, &se) && se.code == http.StatusNotFound:
			h.silkMiss.add(path, now)
			jsonError(w, http.StatusNotFound, "silks host has no such picture")
			return
		case err != nil:
			jsonError(w, http.StatusBadGateway, err.Error())
			return
		}
		body = res.Body
	}
	ctype := "image/png"
	if name == "tabsilks" {
		// TAB's pictures are of whatever type TAB sends: an image, which is told by what it is (an SVG starts with its tag or an XML line); nothing else is passed on.
		ctype = http.DetectContentType(body)
		if t := strings.TrimSpace(string(body[:min(len(body), 512)])); strings.HasPrefix(t, "<svg") || (strings.HasPrefix(t, "<?xml") && strings.Contains(t, "<svg")) {
			ctype = "image/svg+xml"
		}
		if !strings.HasPrefix(ctype, "image/") {
			jsonError(w, http.StatusBadGateway, "TAB did not send a picture")
			return
		}
	} else if !bytes.HasPrefix(body, pngSignature) {
		jsonError(w, http.StatusBadGateway, "silks host did not send a PNG")
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if r.Method == http.MethodGet {
		_, _ = w.Write(body)
	}
}
