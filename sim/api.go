package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// API is one fake: a stand-in for a real API that answers at that API's own paths.
type API interface {
	// Name is how the control endpoints and the timeline refer to it: tab, tipsfeed or digiapi.
	Name() string
	// Match says whether a request path belongs to this API (the paths of the real APIs do not collide, so one port serves all of them).
	Match(path string) bool
	// Handler answers a request that matched.
	Handler() http.Handler
	// Empty is the body of an "empty" answer: what the real API sends when it has nothing.
	Empty() string
	// Apply makes a scripted event happen (each API documents its kinds).
	Apply(e Event) error
	// Reset undoes the changes Apply made.
	Reset()
	// Info is what /__sim/info shows about it.
	Info() map[string]any
}

// router sends a request to the API whose paths it is for, through that API's failure switch.
type router struct {
	world *World
	apis  []API
}

func (rt *router) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/__sim/") {
		control(rt.world).ServeHTTP(w, r)
		return
	}
	for _, a := range rt.apis {
		if !a.Match(r.URL.Path) {
			continue
		}
		if f, ok := rt.world.failureFor(a.Name()); ok {
			switch f.Mode {
			case "down":
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "sim: " + a.Name() + " is down"})
				return
			case "error":
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "sim: " + a.Name() + " error"})
				return
			case "empty":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(a.Empty()))
				return
			case "delay":
				time.Sleep(f.Delay)
			}
		}
		a.Handler().ServeHTTP(w, r)
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "sim: no fake API serves " + r.URL.Path})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// stub is an API that is routed but not built yet: it answers 501, so a caller sees the gap plainly.
type stub struct {
	name  string
	paths []string
	empty string
}

func (s *stub) Name() string { return s.name }
func (s *stub) Match(path string) bool {
	for _, p := range s.paths {
		if path == p {
			return true
		}
	}
	return false
}
func (s *stub) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "sim: the " + s.name + " fake is not built yet"})
	})
}
func (s *stub) Empty() string        { return s.empty }
func (s *stub) Apply(e Event) error  { return &unsupported{api: s.name, kind: e.Kind} }
func (s *stub) Reset()               {}
func (s *stub) Info() map[string]any { return map[string]any{"built": false} }

type unsupported struct{ api, kind string }

func (u *unsupported) Error() string {
	return "the " + u.api + " fake does not support the event " + u.kind
}
