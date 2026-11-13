package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Engine is the gateway's one-upstream machinery: everything that wants data from one outside API asks its Engine, which
//
//   - answers from its cache while the copy is fresh enough, with a time to
//     live that the upstream decides (a race hours from the jump changes slowly;
//     one about to close changes constantly);
//   - shares one request between callers that want the same URL at once;
//   - spaces requests out (the upstream's budget) however many callers there are;
//   - opens a circuit breaker after a 403 or 429, or repeated failures, and
//     backs off exponentially, serving the last good copy meanwhile;
//
// so the number of calls to the upstream depends on the data and the budget, never on how often anything asks. Which API it is
// talking to, and what its data is worth, is the Upstream's business (upstream.go, tab.go).
type Engine struct {
	up     Upstream
	client *http.Client
	cache  BlobStore // persistent copy; survives restarts

	mu       sync.Mutex
	mem      map[string]*gwEntry // decompressed copies by cache key
	inflight map[string]*gwCall
	missing  map[string]time.Time // upstream 404s, so a bad URL isn't asked again for a while
	rejected map[string]rejection // upstream 400, 401, 410 and 422 answers, remembered the same way
	lims     map[string]*limiter  // the limiters, by class: "" for the ordinary requests, and one for each class the upstream paces apart (see Pacer)
	seq      uint64               // arrival order for the limiters' queues
	gap      time.Duration        // the least time between two ordinary requests, from the settings (SetLimits); 0: from the upstream's RPS or Interval
	budget   int                  // calls allowed an hour (<NAME>_BUDGET); 0: none
	spent    []time.Time          // when the calls of the last hour went out, while there is a budget
	rec      *Recorder            // writes every request to the upstream and its answer (record.go); nil: not recording
	br       breaker

	retryWait   time.Duration // pause before the first retry; doubles for the second
	backoffBase time.Duration

	stats struct {
		upstream, fresh, stale, shared, refused, errors, busy, overBudget atomic.Int64
	}
}

type gwEntry struct {
	body []byte
	at   time.Time
}

// rejection is a remembered answer that says something about one URL, not about whether the upstream is well.
type rejection struct {
	at  time.Time
	err *statusError
}

// isRejection reports whether a status is the upstream's definite answer for that one URL (a malformed query, a page that needs a login,
// a page that is gone), which asking again won't change and which must not count as the upstream being unwell. 403 and 429 are not
// here: they mean the upstream is refusing us, and open the breaker.
func isRejection(code int) bool {
	return code == http.StatusBadRequest || code == http.StatusUnauthorized || code == http.StatusGone || code == http.StatusUnprocessableEntity
}

type gwCall struct {
	done chan struct{}
	ent  *gwEntry
	err  error
	prio atomic.Int32 // the highest priority of the callers sharing it (Priority): where its request waits in the limiter
}

// breaker state, guarded by Engine.mu.
type breaker struct {
	failures int       // consecutive failures
	opens    int       // times opened in a row without a success (for the backoff)
	until    time.Time // closed once this has passed
	reason   string
}

// Result is what a caller gets back.
type Result struct {
	Body    []byte
	At      time.Time // when the data was received from the upstream (x-data-at)
	Age     time.Duration
	Stale   bool  // older than its time to live because the upstream could not be asked (or was not allowed to be)
	Fetched bool  // this call made a request to the upstream
	Err     error // why it is stale, when it is
}

// Limits and timings. Variables rather than constants so tests can shrink them. (What each kind of data is worth is the upstream's own, e.g. tab.go.)
var (
	gwNotFoundTTL = 5 * time.Minute  // how long an upstream 404 is remembered
	gwMinRefetch  = 2 * time.Second  // even a forced refresh won't re-ask sooner than this
	gwBackoffBase = 30 * time.Second // first breaker opening (Engine.backoffBase)
	gwBackoffMax  = 10 * time.Minute
	gwBreakAfter  = 3              // consecutive failures that open the breaker (403 and 429 open it at once)
	gwMemKeep     = 24 * time.Hour // a copy older than this is dropped from memory (it stays in the cache and is reloaded if asked for)
	gwMemMaxBytes = 256 << 20      // and the oldest go first if the copies in memory add up to more than this
	gwSweepEvery  = 10 * time.Minute
)

func NewEngine(up Upstream, cache BlobStore) *Engine {
	return &Engine{
		up:       up,
		client:   newAPIClient(),
		cache:    cache,
		mem:      map[string]*gwEntry{},
		inflight: map[string]*gwCall{},
		missing:  map[string]time.Time{},
		rejected: map[string]rejection{},
		lims:     map[string]*limiter{},

		retryWait:   time.Second,
		backoffBase: gwBackoffBase,
	}
}

func newAPIClient() *http.Client {
	return &http.Client{Timeout: 10 * time.Second}
}

// userAgent is what the gateway calls itself to every upstream. It is the name the graphics server used before the gateway became its own
// service, so an upstream that knows it by name still does.
const userAgent = "gfx-poc/1.0"

// statusError is a non-200 answer from the upstream.
type statusError struct {
	code       int
	msg        string
	retryAfter time.Duration
}

func (e *statusError) Error() string { return e.msg }

// Run sweeps the in-memory copies now and then, so a server that runs for weeks
// doesn't keep every response it has ever fetched. Copies are still in the
// persistent cache; Peek reloads one from there if it is asked for again.
func (g *Engine) Run(ctx context.Context) {
	t := time.NewTicker(gwSweepEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			g.sweep(now)
		}
	}
}

// sweep drops in-memory copies older than gwMemKeep, then the oldest until what
// is left fits in gwMemMaxBytes, and forgets remembered 404s that have expired.
func (g *Engine) sweep(now time.Time) (dropped int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	total := 0
	for k, e := range g.mem {
		if now.Sub(e.at) > gwMemKeep {
			delete(g.mem, k)
			dropped++
			continue
		}
		total += len(e.body)
	}
	for total > gwMemMaxBytes && len(g.mem) > 0 {
		oldest, oldestKey := now, ""
		for k, e := range g.mem {
			if oldestKey == "" || e.at.Before(oldest) {
				oldest, oldestKey = e.at, k
			}
		}
		total -= len(g.mem[oldestKey].body)
		delete(g.mem, oldestKey)
		dropped++
	}
	for k, t := range g.missing {
		if now.Sub(t) > gwNotFoundTTL {
			delete(g.missing, k)
		}
	}
	for k, r := range g.rejected {
		if now.Sub(r.at) > gwNotFoundTTL {
			delete(g.rejected, k)
		}
	}
	return dropped
}

// Peek returns the cached copy of u, however old, without any request.
func (g *Engine) Peek(ctx context.Context, u string) (*gwEntry, bool) {
	key := cacheKey(u)
	g.mu.Lock()
	e := g.mem[key]
	g.mu.Unlock()
	if e != nil {
		return e, true
	}
	body, at, err := g.cache.Get(ctx, u)
	if err != nil {
		return nil, false
	}
	e = &gwEntry{body: body, at: at}
	g.mu.Lock()
	g.mem[key] = e
	g.mu.Unlock()
	return e, true
}

// Get returns u from the cache if it is fresh enough, else from the upstream. maxAge, if
// positive and shorter than the data's own time to live, asks for fresher data
// (the graphics server does this for the races it is showing). force skips the freshness
// check but not the limiter, the breaker or the minimum refetch gap.
func (g *Engine) Get(ctx context.Context, u string, maxAge time.Duration, force bool) (Result, error) {
	now := time.Now()
	ent, have := g.Peek(ctx, u)
	if have {
		ttl := g.up.TTL(u, ent.body, now)
		if maxAge > 0 && maxAge < ttl {
			ttl = maxAge
		}
		age := now.Sub(ent.at)
		if force {
			ttl = gwMinRefetch
		}
		if age < ttl {
			g.stats.fresh.Add(1)
			return Result{Body: ent.body, At: ent.at, Age: age}, nil
		}
	}
	return g.refresh(ctx, u, ent)
}

// Revalidate starts a refresh in the background if the copy of u is past its
// time to live, and returns immediately. Used by the read endpoint, so that a
// stream of reads costs at most one request per time to live. The refresh waits
// its turn at the priority of the read that started it.
func (g *Engine) Revalidate(u string, ent *gwEntry, p Priority) {
	if ent != nil && time.Since(ent.at) < g.up.TTL(u, ent.body, time.Now()) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(withPriority(context.Background(), p), 40*time.Second)
		defer cancel()
		_, _ = g.refresh(ctx, u, ent)
	}()
}

// refresh asks the upstream for u (sharing the request with anyone else asking), or
// returns the old copy as stale if it can't or mustn't.
func (g *Engine) refresh(ctx context.Context, u string, old *gwEntry) (Result, error) {
	key := cacheKey(u)
	fallback := func(err error) (Result, error) {
		if old != nil {
			g.stats.stale.Add(1)
			return Result{Body: old.body, At: old.at, Age: time.Since(old.at), Stale: true, Err: err}, nil
		}
		g.stats.errors.Add(1)
		return Result{}, err
	}

	g.mu.Lock()
	if t, ok := g.missing[key]; ok && time.Since(t) < gwNotFoundTTL {
		g.mu.Unlock()
		return Result{}, &statusError{code: http.StatusNotFound, msg: "not found (remembered): " + key}
	}
	if r, ok := g.rejected[key]; ok && time.Since(r.at) < gwNotFoundTTL {
		g.mu.Unlock()
		return Result{}, r.err
	}
	if cur := g.mem[key]; cur != nil && (old == nil || cur.at.After(old.at)) {
		// Someone else refreshed it between the caller's check and now.
		g.mu.Unlock()
		g.stats.shared.Add(1)
		return Result{Body: cur.body, At: cur.at, Age: time.Since(cur.at)}, nil
	}
	if call, ok := g.inflight[key]; ok {
		if raise(&call.prio, priorityOf(ctx)) {
			g.queueChanged() // the call it joins may be waiting for its turn: it now waits at this caller's priority
		}
		g.mu.Unlock()
		g.stats.shared.Add(1)
		select {
		case <-call.done:
		case <-ctx.Done():
			return fallback(ctx.Err())
		}
		if call.err != nil {
			return fallback(call.err)
		}
		return Result{Body: call.ent.body, At: call.ent.at, Age: time.Since(call.ent.at), Fetched: true}, nil
	}
	if wait := time.Until(g.br.until); wait > 0 {
		reason := g.br.reason
		g.mu.Unlock()
		g.stats.refused.Add(1)
		return fallback(fmt.Errorf("%s calls paused for %s after: %s", g.up.Label(), wait.Round(time.Second), reason))
	}
	call := &gwCall{done: make(chan struct{})}
	call.prio.Store(int32(priorityOf(ctx)))
	g.inflight[key] = call
	g.mu.Unlock()

	ent, err := g.fetchUpstream(ctx, u, &call.prio)

	g.mu.Lock()
	delete(g.inflight, key)
	var se *statusError
	var qe *queueError
	switch {
	case err == nil:
		g.mem[key] = ent
		g.br = breaker{}
	case errors.As(err, &se) && se.code == http.StatusNotFound:
		// The API lists the race but has no detail for it (often an abandoned or
		// overseas race); asking again won't help, and isn't a sign it is unwell.
		g.missing[key] = time.Now()
	case errors.As(err, &se) && isRejection(se.code):
		// The upstream answered for this URL alone (e.g. "should be NSW, VIC, ..." for a link without a jurisdiction, or 401 for a page
		// that needs a login). That is no sign it is unwell, so the breaker is left alone and the answer is remembered.
		g.rejected[key] = rejection{at: time.Now(), err: se}
	case ctx.Err() != nil && errors.Is(err, context.Canceled):
		// The caller gave up (the server stopped asking, e.g. when a controller changed day); the API did nothing wrong, so the breaker is left alone.
	case errors.As(err, &qe):
		// The caller's time ran out while it waited for its turn in our limiter (a long queue is ours, not the upstream's): nothing was asked, the breaker is left alone.
	case errors.As(err, new(*budgetError)):
		// Our own budget for the upstream is spent: nothing was asked, the breaker is left alone.
	default:
		g.noteFailure(err)
	}
	g.mu.Unlock()
	call.ent, call.err = ent, err
	close(call.done)

	if err != nil {
		if errors.As(err, &se) && (se.code == http.StatusNotFound || isRejection(se.code)) {
			return Result{}, err
		}
		return fallback(err)
	}
	if perr := g.cache.Put(ctx, u, ent.body); perr != nil {
		slog.Warn("cache", "key", key, "err", perr)
	}
	return Result{Body: ent.body, At: ent.at, Fetched: true}, nil
}

// noteFailure counts a failed request and opens the breaker when it should.
// Caller holds g.mu.
func (g *Engine) noteFailure(err error) {
	g.br.failures++
	var se *statusError
	hard := errors.As(err, &se) && (se.code == http.StatusForbidden || se.code == http.StatusTooManyRequests)
	if !hard && g.br.failures < gwBreakAfter {
		return
	}
	g.br.opens++
	backoff := g.backoffBase
	for i := 1; i < g.br.opens && backoff < gwBackoffMax; i++ {
		backoff *= 2
	}
	if se != nil && se.retryAfter > backoff {
		backoff = se.retryAfter
	}
	backoff = min(backoff, gwBackoffMax)
	g.br.until = time.Now().Add(backoff)
	g.br.reason = err.Error()
	g.br.failures = 0
	slog.Warn("pausing calls", "upstream", g.up.Label(), "for", backoff.Round(time.Second), "err", err)
}

// fetchUpstream makes the request, retrying network errors and 5xx twice. Each
// attempt waits its turn in the limiter, at the call's priority (which a caller joining it may raise).
func (g *Engine) fetchUpstream(ctx context.Context, u string, prio *atomic.Int32) (*gwEntry, error) {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt) * g.retryWait):
			}
		}
		if werr := g.wait(ctx, u, prio); werr != nil {
			return nil, &queueError{werr}
		}
		if berr := g.spend(Priority(prio.Load())); berr != nil {
			return nil, berr
		}
		var body []byte
		var retry bool
		g.stats.upstream.Add(1)
		body, retry, err = g.getOnce(ctx, u)
		if err == nil {
			return &gwEntry{body: body, at: time.Now()}, nil
		}
		if !retry {
			return nil, err
		}
	}
	return nil, err
}

// Pacer is an upstream that spaces some of its requests on their own, apart from the rest: Pace says, for a URL, the class it belongs to ("" for the
// ordinary one) and the gap after a request of that class. Each class has its own limiter, so the requests of one never wait behind another's.
type Pacer interface {
	Pace(u string) (class string, gap time.Duration)
}

// queueError is a caller's deadline (or giving up) while it waited in our own limiter for its turn: the upstream was never asked, so it says nothing about whether the
// upstream is well and must not count towards opening the breaker.
type queueError struct{ err error }

func (e *queueError) Error() string { return e.err.Error() }
func (e *queueError) Unwrap() error { return e.err }

// Backlog is how long a request for u of priority p that asks now would wait in the limiter before it goes out: until the next turn, and a turn
// for each request already waiting that goes before it.
func (g *Engine) Backlog(u string, p Priority) time.Duration {
	class, gap := g.pace(u)
	g.mu.Lock()
	defer g.mu.Unlock()
	l := g.limiter(class)
	return max(time.Until(l.next), 0) + time.Duration(l.ahead(p))*gap
}

// SetLimits sets the least time between two ordinary requests (0 leaves the upstream's own RPS or Interval) and the calls allowed an hour (0: no
// budget), from the upstream's settings (settings.go).
func (g *Engine) SetLimits(gap time.Duration, budget int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.gap, g.budget = gap, budget
}

// budgetLow is the share of an hour's budget kept for the requests that matter: once only this much is left, background requests are refused.
const budgetLow = 0.2

// budgetError is a request our own budget for the upstream would not allow: nothing was asked. retry is when a call leaves the hour.
type budgetError struct {
	label string
	left  int
	retry time.Duration
}

func (e *budgetError) Error() string {
	if e.left > 0 {
		return fmt.Sprintf("%s: only %d calls are left of this hour's budget, kept for the graphics on air and the next races; background requests wait", e.label, e.left)
	}
	return fmt.Sprintf("%s: this hour's budget of calls is spent", e.label)
}

// spend takes one call from the hour's budget for a request of priority p, or says why not: none left, or so few that only requests that are not
// background may have them. With no budget it always allows.
func (g *Engine) spend(p Priority) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.budget <= 0 {
		return nil
	}
	now := time.Now()
	g.pruneSpent(now)
	left := g.budget - len(g.spent)
	if left <= 0 || (p == PriorityBackground && float64(left) <= budgetLow*float64(g.budget)) {
		g.stats.overBudget.Add(1)
		retry := time.Second
		if len(g.spent) > 0 {
			retry = max(g.spent[0].Add(time.Hour).Sub(now), time.Second)
		}
		return &budgetError{label: g.up.Label(), left: max(left, 0), retry: retry}
	}
	g.spent = append(g.spent, now)
	return nil
}

// pruneSpent forgets the calls older than an hour. Caller holds g.mu.
func (g *Engine) pruneSpent(now time.Time) {
	i := 0
	for i < len(g.spent) && now.Sub(g.spent[i]) >= time.Hour {
		i++
	}
	g.spent = g.spent[i:]
}

// pace is the limiter class of u ("" for the ordinary one) and the gap after each of its requests.
func (g *Engine) pace(u string) (class string, gap time.Duration) {
	gap = time.Second / time.Duration(max(g.up.RPS(), 1))
	if iv, ok := g.up.(interface{ Interval() time.Duration }); ok && iv.Interval() > 0 {
		gap = iv.Interval() // an upstream that allows fewer than one request a second says so as a gap
	}
	g.mu.Lock()
	if g.gap > 0 {
		gap = g.gap // the settings' rate or gap (<NAME>_RPS, <NAME>_INTERVAL_MS)
	}
	g.mu.Unlock()
	if pc, ok := g.up.(Pacer); ok {
		if c, pg := pc.Pace(u); c != "" && pg > 0 {
			return c, pg
		}
	}
	return "", gap
}

// limiter is the limiter of a class, made when first needed. Caller holds g.mu.
func (g *Engine) limiter(class string) *limiter {
	l := g.lims[class]
	if l == nil {
		l = newLimiter()
		g.lims[class] = l
	}
	return l
}

// queueChanged tells every limiter's waiters to look again (a call's priority was raised). Caller holds g.mu.
func (g *Engine) queueChanged() {
	for _, l := range g.lims {
		l.signal()
	}
}

// wait blocks until the limiter lets this request go out: when it is first in the queue (the highest priority, then the longest waiting) and
// the gap since the last request has passed. A request that gives up leaves the queue.
func (g *Engine) wait(ctx context.Context, u string, prio *atomic.Int32) error {
	class, gap := g.pace(u)
	g.mu.Lock()
	l := g.limiter(class)
	w := &waiter{prio: prio, seq: g.seq}
	g.seq++
	l.waiting = append(l.waiting, w)
	for {
		now := time.Now()
		var turn <-chan time.Time
		var timer *time.Timer
		if l.first() == w {
			if !now.Before(l.next) {
				l.next = now.Add(gap)
				l.remove(w)
				g.mu.Unlock()
				return nil
			}
			timer = time.NewTimer(l.next.Sub(now))
			turn = timer.C
		}
		changed := l.changed
		g.mu.Unlock()
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			g.mu.Lock()
			l.remove(w)
			g.mu.Unlock()
			return ctx.Err()
		case <-changed:
		case <-turn:
		}
		if timer != nil {
			timer.Stop()
		}
		g.mu.Lock()
	}
}

// Authorizer is an upstream that needs a credential on each request (ras.go: a bearer token). Authorize adds it to the request; the credential goes in
// a header, never the URL, so it is in no cache key, log line or error. After a 401, Unauthorized is told, and it says whether asking once more is
// worth it (a token it has just dropped, so the next Authorize fetches a new one).
type Authorizer interface {
	Authorize(ctx context.Context, req *http.Request) error
	Unauthorized() bool
}

// TokenExpiry is an Authorizer whose API says a token has expired with an answer other than a 401 (betmakers.go: a 403 "Token is expired").
// TokenExpired says whether this answer is that one; if so it is treated like a 401 (Unauthorized is told, and asking once more may follow).
type TokenExpiry interface {
	TokenExpired(code int, body []byte) bool
}

// SetRecorder makes the engine record every request it sends to the upstream (record.go).
func (g *Engine) SetRecorder(r *Recorder) { g.rec = r }

func (g *Engine) getOnce(ctx context.Context, u string) (body []byte, retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, false, err
	}
	sent := time.Now()
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	auth, _ := g.up.(Authorizer)
	if auth != nil {
		if err := auth.Authorize(ctx, req); err != nil {
			return nil, false, err // no credential (the sign-in server refused or could not be reached): counts towards the breaker like any failure
		}
	}
	resp, err := g.client.Do(req)
	if err != nil {
		g.rec.Record(g.up.Name(), u, sent, 0, "", nil, err)
		// A request that timed out would only time out again, so fall back to
		// the cache now rather than spending two more timeouts.
		var ne net.Error
		return nil, !errors.As(err, &ne) || !ne.Timeout(), err
	}
	defer resp.Body.Close()
	body, err = io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	g.rec.Record(g.up.Name(), u, sent, resp.StatusCode, resp.Header.Get("Content-Type"), body, err)
	if err != nil {
		return nil, true, err
	}
	if resp.StatusCode != http.StatusOK {
		msg := fmt.Sprintf("GET %s: %s: %s", shortURL(u), resp.Status, describeErrorBody(body))
		se := &statusError{code: resp.StatusCode, msg: msg}
		if s, perr := strconv.Atoi(resp.Header.Get("Retry-After")); perr == nil && s > 0 {
			se.retryAfter = time.Duration(s) * time.Second
		}
		expired := resp.StatusCode == http.StatusUnauthorized
		if te, ok := g.up.(TokenExpiry); ok && te.TokenExpired(resp.StatusCode, body) {
			expired = true
		}
		if expired && auth != nil && auth.Unauthorized() {
			return nil, true, se // the token had expired or been revoked: ask once more with a new one
		}
		return nil, resp.StatusCode >= 500, se
	}
	return body, false, nil
}

// shortURL is u as an error message names it: a query of more than shortQuery characters (a GraphQL document, ras.go) is cut, with the operation's
// name kept when it has one, so the message says which question failed without a kilobyte of query text.
func shortURL(u string) string {
	const shortQuery = 160
	p, err := url.Parse(u)
	if err != nil || len(p.RawQuery) <= shortQuery {
		return u
	}
	op := ""
	if name := p.Query().Get("operationName"); name != "" {
		op = " (" + name + ")"
	}
	p.RawQuery = p.RawQuery[:shortQuery] + "..."
	return p.String() + op
}

// EngineStatus is what /gateway/status reports.
type EngineStatus struct {
	Upstream int64          `json:"upstreamRequests"`
	Fresh    int64          `json:"servedFresh"`
	Stale    int64          `json:"servedStale"`
	Shared   int64          `json:"sharedRequests"`
	Refused  int64          `json:"refusedByBreaker"`
	Errors   int64          `json:"errors"`
	Cached   int            `json:"cachedEntries"`
	Paused   bool           `json:"paused"`
	PausedTo string         `json:"pausedUntil,omitempty"`
	Reason   string         `json:"pauseReason,omitempty"`
	Queued   map[string]int `json:"queued,omitempty"` // requests waiting for a turn now, by priority
	Busy     int64          `json:"refusedBusy"`      // readers sent away because the queue was long (readBacklogMax)
	Budget   int            `json:"budgetPerHour,omitempty"`
	Left     *int           `json:"budgetLeft,omitempty"` // calls left of the last hour's budget, when there is one
	Over     int64          `json:"refusedOverBudget"`    // requests our own budget refused
}

func (g *Engine) Status() EngineStatus {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := EngineStatus{
		Upstream: g.stats.upstream.Load(), Fresh: g.stats.fresh.Load(), Stale: g.stats.stale.Load(),
		Shared: g.stats.shared.Load(), Refused: g.stats.refused.Load(), Errors: g.stats.errors.Load(),
		Cached: len(g.mem), Busy: g.stats.busy.Load(), Over: g.stats.overBudget.Load(),
	}
	if g.budget > 0 {
		g.pruneSpent(time.Now())
		left := max(g.budget-len(g.spent), 0)
		s.Budget, s.Left = g.budget, &left
	}
	for _, l := range g.lims {
		for _, w := range l.waiting {
			if s.Queued == nil {
				s.Queued = map[string]int{}
			}
			s.Queued[Priority(w.prio.Load()).String()]++
		}
	}
	if time.Now().Before(g.br.until) {
		s.Paused, s.PausedTo, s.Reason = true, g.br.until.Format(time.RFC3339), g.br.reason
	}
	return s
}
