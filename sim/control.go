package main

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"
)

// control is the /__sim/ surface: it is kept apart from the real paths so nothing can mistake it for API traffic.
//
//	GET  /__sim/info                                   the world: time, every API and its switch, the timeline
//	POST /__sim/clock?offset=+90m | ?set=<RFC 3339>    move the clock (offset 0 puts it back)
//	POST /__sim/fail?api=tab&mode=down|error|empty|delay[&seconds=30][&delay=2s]
//	POST /__sim/event        {"api":"tab","kind":"race-status","params":{...}}      make an event happen now
//	POST /__sim/timeline     [{"at":"+2m","api":"tab","kind":"race-status","params":{...}}]
//	GET  /__sim/timeline     what is scripted and what has happened
//	POST /__sim/reset        clock, switches, timeline and each API's own changes
func control(w *World) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		bad := func(msg string) { writeJSON(rw, http.StatusBadRequest, map[string]string{"error": msg}) }
		ok := func() { writeJSON(rw, http.StatusOK, map[string]bool{"ok": true}) }
		post := func() bool {
			if r.Method != http.MethodPost {
				writeJSON(rw, http.StatusMethodNotAllowed, map[string]string{"error": "POST"})
				return false
			}
			return true
		}
		switch r.URL.Path {
		case "/__sim/info":
			apis := map[string]any{}
			w.mu.Lock()
			list := w.apis
			w.mu.Unlock()
			for _, a := range list {
				info := a.Info()
				if f, on := w.failureFor(a.Name()); on {
					info["failure"] = f
				}
				apis[a.Name()] = info
			}
			writeJSON(rw, http.StatusOK, map[string]any{"now": w.Now(), "started": w.started, "apis": apis, "timeline": w.Timeline()})
		case "/__sim/clock":
			if !post() {
				return
			}
			if s := q.Get("set"); s != "" {
				t, err := time.Parse(time.RFC3339, s)
				if err != nil {
					bad("set must be an RFC 3339 time")
					return
				}
				w.SetClock(0, t)
			} else {
				d, err := time.ParseDuration(trimPlus(q.Get("offset")))
				if err != nil {
					bad("offset must be a duration such as +90m or -2h")
					return
				}
				w.SetClock(d, time.Time{})
			}
			writeJSON(rw, http.StatusOK, map[string]any{"now": w.Now()})
		case "/__sim/fail":
			if !post() {
				return
			}
			secs, _ := strconv.Atoi(q.Get("seconds"))
			var delay time.Duration
			if s := q.Get("delay"); s != "" {
				d, err := time.ParseDuration(s)
				if err != nil {
					bad("delay must be a duration such as 2s")
					return
				}
				delay = d
			}
			if err := w.Fail(q.Get("api"), q.Get("mode"), secs, delay); err != nil {
				bad(err.Error())
				return
			}
			ok()
		case "/__sim/event":
			if !post() {
				return
			}
			var e Event
			if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
				bad("body must be one event as JSON")
				return
			}
			if err := w.Apply(e); err != nil {
				bad(err.Error())
				return
			}
			ok()
		case "/__sim/timeline":
			if r.Method == http.MethodGet {
				writeJSON(rw, http.StatusOK, w.Timeline())
				return
			}
			if !post() {
				return
			}
			var events []Event
			if err := json.NewDecoder(r.Body).Decode(&events); err != nil {
				bad("body must be a JSON list of events")
				return
			}
			if err := w.Schedule(events); err != nil {
				bad(err.Error())
				return
			}
			ok()
		case "/__sim/reset":
			if !post() {
				return
			}
			w.Reset()
			ok()
		default:
			writeJSON(rw, http.StatusNotFound, map[string]string{"error": "sim: no such control " + r.URL.Path})
		}
	})
}

func trimPlus(s string) string {
	if len(s) > 0 && s[0] == '+' {
		return s[1:]
	}
	return s
}
