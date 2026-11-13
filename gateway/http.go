package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The read endpoint. Every upstream is served under its own name, at the upstream's own paths (see tab.go):
//
//	GET /<upstream>/<the upstream's path>      the data
//	GET /gateway/status                         what each engine has done (counts, the breaker)
//	GET /metrics                                the same, and the process, in the Prometheus text format (with a key)
//	GET /healthz                                200, no key: for a health check
//
// Every other request needs a key as x-gateway-key; the key says who the caller is and what it may ask for (Scope).
//
// Reads are answered from the cache however old (x-data-age-ms says how old, and x-data-stale is 1 past its time to live), with a refresh
// started in the background, so any number of reads costs at most one upstream request per time to live. A caller that needs better says so:
//
//	x-max-age-ms: N      wait for a copy no older than N ms (never more often than every 2 s)
//	x-gateway-fresh: ttl wait for a copy within the data's own time to live
//	x-gateway-force: 1   refresh even if the copy is fresh (full callers only; still limited, shared and under the breaker)
//
// A response also says x-data-fetched: 1 when this request made an upstream call, and x-data-error with the reason when what it returns is an
// older copy served because the upstream could not be asked; and always x-data-upstream (which upstream) and x-data-at (when the data was received
// from it, RFC 3339). A request may say x-gateway-priority: on-air, warm or background (priority.go); a full key that says none is warm, and a
// reader is always background.

// Client is one caller of the gateway.
type Client struct {
	Name  string
	Key   string
	Scope Scope
}

// served is one upstream and its engine.
type served struct {
	up  Upstream
	eng *Engine
}

// Hub routes requests to the upstreams.
type Hub struct {
	ups        map[string]*served
	clients    []Client
	publicBase string // what links in served responses point at; default is taken from the request
	cacheOnly  bool   // never call an upstream (except for a full caller's forced refresh): serve what the cache holds
	silkMiss   silkMiss
	rec        *Recorder // the recording, for /metrics (nil: not recording)
}

func NewHub(clients []Client, publicBase string, cacheOnly bool) *Hub {
	return &Hub{ups: map[string]*served{}, clients: clients, publicBase: strings.TrimRight(publicBase, "/"), cacheOnly: cacheOnly}
}

// Add puts an upstream, with its engine, under its name.
func (h *Hub) Add(up Upstream, eng *Engine) { h.ups[up.Name()] = &served{up: up, eng: eng} }

func (h *Hub) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("/gateway/status", h.withClient(h.serveStatus))
	mux.HandleFunc("/metrics", h.withClient(h.serveMetrics))
	mux.HandleFunc("/silks/", h.serveSilk) // the one path with no key: the displays' browsers load runners' silks from it (silks.go)
	mux.HandleFunc("/", h.withClient(h.serve))
	return mux
}

// Serve runs the read endpoint until ctx ends.
func (h *Hub) Serve(ctx context.Context, addr string) {
	srv := newHTTPServer(addr, h.Handler())
	go func() {
		<-ctx.Done()
		sc, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(sc)
	}()
	var names []string
	for n := range h.ups {
		names = append(names, "/"+n)
	}
	slog.Info("gateway serving", "addr", addr, "paths", strings.Join(names, " "))
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fatal("gateway", "err", err)
	}
}

// The limits of the gateway's HTTP side. Every request is a GET with a few small headers, so a client that is slower than these is not a browser or the portal: the
// connection is closed rather than held (a slow client can otherwise hold a connection and its goroutine open for ever). The write timeout is the longest a request may
// take to answer, and a read waits for the upstream (up to 40 s for a fresh copy), so it is well beyond that.
const (
	httpReadHeaderTimeout = 5 * time.Second
	httpReadTimeout       = 15 * time.Second
	httpWriteTimeout      = 90 * time.Second
	httpIdleTimeout       = 2 * time.Minute
	httpMaxHeaderBytes    = 16 << 10
)

func newHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: httpReadHeaderTimeout,
		ReadTimeout:       httpReadTimeout,
		WriteTimeout:      httpWriteTimeout,
		IdleTimeout:       httpIdleTimeout,
		MaxHeaderBytes:    httpMaxHeaderBytes,
	}
}

func (h *Hub) withClient(next func(http.ResponseWriter, *http.Request, Client)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			jsonError(w, http.StatusMethodNotAllowed, "GET only")
			return
		}
		key := []byte(r.Header.Get("x-gateway-key"))
		var who *Client
		for i := range h.clients {
			// Every key is compared, so how long the answer takes does not say which one matched.
			if subtle.ConstantTimeCompare(key, []byte(h.clients[i].Key)) == 1 && who == nil {
				who = &h.clients[i]
			}
		}
		if who == nil {
			jsonError(w, http.StatusForbidden, "Forbidden")
			return
		}
		next(w, r, *who)
	}
}

func jsonError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	b, _ := json.Marshal(map[string]string{"error": msg})
	_, _ = w.Write(b)
}

func (h *Hub) serveStatus(w http.ResponseWriter, _ *http.Request, _ Client) {
	out := map[string]EngineStatus{}
	for n, s := range h.ups {
		out[n] = s.eng.Status()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// readBacklogMax is the longest wait for an upstream's turn a reader may join (see serve).
const readBacklogMax = 10 * time.Second

func (h *Hub) serve(w http.ResponseWriter, r *http.Request, who Client) {
	path := r.URL.EscapedPath()
	name, rest, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	s := h.ups[name]
	if s == nil {
		jsonError(w, http.StatusNotFound, "no such upstream")
		return
	}
	rest = "/" + rest
	now := time.Now()
	u, cacheOnly, ok := s.up.Resolve(rest, r.URL.RawQuery, who.Scope, now)
	if !ok {
		jsonError(w, http.StatusNotFound, "not a path served here")
		return
	}
	force := who.Scope == ScopeFull && r.Header.Get("x-gateway-force") == "1"
	if h.cacheOnly && !force {
		cacheOnly = true
	}
	fresh := r.Header.Get("x-gateway-fresh") == "ttl"
	maxAge := requestedMaxAge(r)
	eng := s.eng
	prio := requestPriority(r, who.Scope)
	r = r.WithContext(withPriority(r.Context(), prio)) // where its call, if it makes one, waits in the upstream's queue

	var res Result
	var failure error
	switch ent, have := eng.Peek(r.Context(), u); {
	case (force || fresh) && !cacheOnly:
		// The caller needs the data within its time to live (or refreshed): wait for that. Still shared, rate limited and under the breaker;
		// if the upstream can't answer, the last copy comes back marked stale.
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		res, failure = eng.Get(ctx, u, maxAge, force)
	case have:
		res = Result{Body: ent.body, At: ent.at, Age: now.Sub(ent.at)}
		switch {
		case cacheOnly:
		case maxAge > 0 && res.Age > maxAge:
			// The caller needs fresher data than this (e.g. before accepting a tip): wait for a refresh. If the upstream can't answer the old
			// copy comes back, with its age, and the caller decides what that is worth.
			ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
			defer cancel()
			if got, err := eng.Get(ctx, u, maxAge, false); err == nil {
				res = got
			}
		default:
			eng.Revalidate(u, ent, prio)
		}
	case cacheOnly:
		jsonError(w, http.StatusNotFound, "not collected")
		return
	default:
		// A reader (the Tips Portal) does not queue for a call the graphics system's own calls are waiting for: the upstream's turns are theirs first (a race's result is
		// worth more than a tipster's id). It is always background, so it waits behind every call of the graphics system's; with a wait longer than readBacklogMax it is
		// sent away at once, and asks again later. (The graphics server's own background calls, such as the venue registry's, wait at the back instead: they are made to
		// wait out a slow upstream's gaps.)
		if who.Scope == ScopeRead && eng.Backlog(u, prio) > readBacklogMax {
			eng.stats.busy.Add(1)
			w.Header().Set("Retry-After", "30")
			jsonError(w, http.StatusServiceUnavailable, s.up.Label()+" is busy with the graphics system's own calls; ask again in a little while")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		res, failure = eng.Get(ctx, u, 0, false)
	}
	if failure != nil {
		var se *statusError
		if errors.As(failure, &se) && se.code == http.StatusNotFound {
			jsonError(w, http.StatusNotFound, s.up.Label()+" has no such data")
			return
		}
		if errors.As(failure, &se) && isRejection(se.code) {
			// The upstream's definite answer for this URL (a malformed query, a page that needs a login): the caller sees the same code.
			jsonError(w, se.code, failure.Error())
			return
		}
		var be *budgetError
		if errors.As(failure, &be) {
			// Our own budget for the upstream would not allow the call, and nothing is held: ask again when a call leaves the hour.
			w.Header().Set("Retry-After", strconv.Itoa(int(be.retry.Seconds()+0.999)))
			jsonError(w, http.StatusServiceUnavailable, failure.Error())
			return
		}
		jsonError(w, http.StatusBadGateway, failure.Error())
		return
	}
	if o, err := url.Parse(u); err == nil {
		w.Header().Set("x-data-origin", o.Host) // which API answered, so a stand-in can be told from the real one
	}
	w.Header().Set("x-data-upstream", name) // which of the gateway's upstreams it is, beside the host
	if !res.At.IsZero() {
		// When the data was received from the API: unlike an age, a time stays true however long the answer is kept and passed on.
		w.Header().Set("x-data-at", res.At.UTC().Format(time.RFC3339Nano))
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("x-data-age-ms", strconv.FormatInt(res.Age.Milliseconds(), 10))
	if res.Stale || res.Age > s.up.TTL(u, res.Body, now) {
		w.Header().Set("x-data-stale", "1")
	}
	if res.Fetched {
		w.Header().Set("x-data-fetched", "1")
	}
	if res.Err != nil {
		w.Header().Set("x-data-error", oneLine(res.Err.Error(), 300))
	}
	_, _ = w.Write(s.up.RewriteLinks(res.Body, h.public(r)+"/"+name))
}

// public is where this gateway is reached from: GATEWAY_PUBLIC_BASE, or taken from the request.
func (h *Hub) public(r *http.Request) string {
	if h.publicBase != "" {
		return h.publicBase
	}
	scheme := "http"
	if p := r.Header.Get("X-Forwarded-Proto"); p != "" {
		scheme = p
	} else if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// oneLine makes s safe to put in a header: no line breaks, and no longer than n.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:n]
	}
	return s
}

// requestedMaxAge reads x-max-age-ms: the oldest copy the caller will accept.
// Never below gwMinRefetch, so a caller can't make every read an upstream request.
func requestedMaxAge(r *http.Request) time.Duration {
	ms, err := strconv.Atoi(r.Header.Get("x-max-age-ms"))
	if err != nil || ms <= 0 {
		return 0
	}
	return max(time.Duration(ms)*time.Millisecond, gwMinRefetch)
}
