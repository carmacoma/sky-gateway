package main

import (
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
)

// World is what every fake API shares: one clock, the failure switches and a scripted timeline of changes. Each API renders the world in its
// own real shape, so a change in the world (a race closes, a runner is scratched) shows up in every API that would show it.

// Event is one scripted change. At is a time after the world started ("+90s", "+2m") or an absolute RFC 3339 time. API says which fake it is
// for, Kind what happens and Params the details; each API documents its own kinds (see Apply).
type Event struct {
	At     string            `json:"at"`
	API    string            `json:"api"`
	Kind   string            `json:"kind"`
	Params map[string]string `json:"params,omitempty"`

	due  time.Time
	done bool
	err  string
}

type failure struct {
	Mode  string        `json:"mode"` // down (503), error (500), empty (200, nothing in it) or delay (answers late)
	Until time.Time     `json:"until,omitempty"`
	Delay time.Duration `json:"delay,omitempty"`
}

type World struct {
	mu       sync.Mutex
	started  time.Time
	offset   time.Duration
	failures map[string]failure
	timeline []*Event
	apis     []API
}

func NewWorld() *World {
	w := &World{failures: map[string]failure{}}
	w.started = w.Now()
	return w
}

// Now is the world's time: the real time plus whatever the clock was moved by.
func (w *World) Now() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return time.Now().Add(w.offset)
}

func (w *World) nowLocked() time.Time { return time.Now().Add(w.offset) }

// SetClock moves the clock: offset is added to the real time, or set is an absolute time to be at now.
func (w *World) SetClock(offset time.Duration, set time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !set.IsZero() {
		offset = time.Until(set)
	}
	w.offset = offset
}

// parseAt turns "+2m" (after the world started) or an RFC 3339 time into a time.
func (w *World) parseAt(at string) (time.Time, error) {
	if strings.HasPrefix(at, "+") {
		d, err := time.ParseDuration(at[1:])
		if err != nil {
			return time.Time{}, fmt.Errorf("at %q: %w", at, err)
		}
		return w.started.Add(d), nil
	}
	t, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return time.Time{}, fmt.Errorf("at %q is neither +duration nor an RFC 3339 time", at)
	}
	return t, nil
}

// Schedule adds events to the timeline.
func (w *World) Schedule(events []Event) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, e := range events {
		if w.find(e.API) == nil {
			return fmt.Errorf("no API called %q", e.API)
		}
		due, err := w.parseAt(e.At)
		if err != nil {
			return err
		}
		ev := e
		ev.due = due
		w.timeline = append(w.timeline, &ev)
	}
	sort.SliceStable(w.timeline, func(i, j int) bool { return w.timeline[i].due.Before(w.timeline[j].due) })
	return nil
}

func (w *World) find(name string) API {
	for _, a := range w.apis {
		if a.Name() == name {
			return a
		}
	}
	return nil
}

// Apply makes one event happen now.
func (w *World) Apply(e Event) error {
	w.mu.Lock()
	a := w.find(e.API)
	w.mu.Unlock()
	if a == nil {
		return fmt.Errorf("no API called %q", e.API)
	}
	slog.Info("event", "api", e.API, "kind", e.Kind, "params", e.Params)
	return a.Apply(e)
}

// Tick makes every event that is due happen. It is called twice a second by Run, and by the tests.
func (w *World) Tick() {
	w.mu.Lock()
	now := w.nowLocked()
	var due []*Event
	for _, e := range w.timeline {
		if !e.done && !e.due.After(now) {
			e.done = true
			due = append(due, e)
		}
	}
	w.mu.Unlock()
	for _, e := range due {
		if err := w.Apply(*e); err != nil {
			w.mu.Lock()
			e.err = err.Error()
			w.mu.Unlock()
			slog.Warn("event failed", "err", err)
		}
	}
}

func (w *World) Run() {
	for range time.Tick(500 * time.Millisecond) {
		w.Tick()
	}
}

// Fail turns a failure switch on for an API; seconds 0 means until reset.
func (w *World) Fail(api, mode string, seconds int, delay time.Duration) error {
	switch mode {
	case "down", "error", "empty", "delay":
	default:
		return fmt.Errorf("mode %q is not down, error, empty or delay", mode)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.find(api) == nil {
		return fmt.Errorf("no API called %q", api)
	}
	f := failure{Mode: mode, Delay: delay}
	if seconds > 0 {
		f.Until = w.nowLocked().Add(time.Duration(seconds) * time.Second)
	}
	w.failures[api] = f
	return nil
}

// failureFor is the switch that is on for an API, if any.
func (w *World) failureFor(api string) (failure, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f, ok := w.failures[api]
	if ok && !f.Until.IsZero() && w.nowLocked().After(f.Until) {
		delete(w.failures, api)
		return failure{}, false
	}
	return f, ok
}

// Reset puts everything back: the clock, the switches, the timeline, and each API's own changes.
func (w *World) Reset() {
	w.mu.Lock()
	w.offset = 0
	w.started = w.nowLocked()
	w.failures = map[string]failure{}
	w.timeline = nil
	apis := w.apis
	w.mu.Unlock()
	for _, a := range apis {
		a.Reset()
	}
}

type timelineView struct {
	At     string            `json:"at"`
	Due    time.Time         `json:"due"`
	API    string            `json:"api"`
	Kind   string            `json:"kind"`
	Params map[string]string `json:"params,omitempty"`
	Done   bool              `json:"done"`
	Error  string            `json:"error,omitempty"`
}

func (w *World) Timeline() []timelineView {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]timelineView, 0, len(w.timeline))
	for _, e := range w.timeline {
		out = append(out, timelineView{At: e.At, Due: e.due, API: e.API, Kind: e.Kind, Params: e.Params, Done: e.done, Error: e.err})
	}
	return out
}
