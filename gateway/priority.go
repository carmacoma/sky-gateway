package main

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// Priority is how much a request matters when an upstream's turns are short (docs/EGRESS-GATEWAY.md, "Priorities and budgets"). Each limiter
// lets out the waiting request of the highest priority first, and of those the one that has waited longest.
type Priority int32

const (
	PriorityBackground Priority = iota // the venue registry, crawls, the read-now button, every reader: goes last
	PriorityWarm                       // the next races, kept loaded so selecting one is instant: a full key that names no priority
	PriorityOnAir                      // what a graphic on air is showing: goes first
)

var priorityNames = map[Priority]string{PriorityBackground: "background", PriorityWarm: "warm", PriorityOnAir: "on-air"}

func (p Priority) String() string { return priorityNames[p] }

// requestPriority is the priority a request asks for in x-gateway-priority (on-air, warm or background). A full key that names none, or one
// not known, is warm, as every request was before priorities. A reader (the Tips Portal) is always background, whatever it asks: the upstreams'
// turns are the graphics system's first.
func requestPriority(r *http.Request, scope Scope) Priority {
	if scope != ScopeFull {
		return PriorityBackground
	}
	want := strings.ToLower(strings.TrimSpace(r.Header.Get("x-gateway-priority")))
	for p, name := range priorityNames {
		if want == name {
			return p
		}
	}
	return PriorityWarm
}

type priorityKey struct{}

// withPriority carries a request's priority to the engine, down to the limiter its call waits in.
func withPriority(ctx context.Context, p Priority) context.Context {
	return context.WithValue(ctx, priorityKey{}, p)
}

// priorityOf is the priority withPriority put on ctx, or warm.
func priorityOf(ctx context.Context) Priority {
	if p, ok := ctx.Value(priorityKey{}).(Priority); ok {
		return p
	}
	return PriorityWarm
}

// raise lifts a shared call's priority to p if p is higher: a caller on air that joins a warm call already waiting moves it up the queue.
func raise(prio *atomic.Int32, p Priority) bool {
	for {
		cur := prio.Load()
		if int32(p) <= cur {
			return false
		}
		if prio.CompareAndSwap(cur, int32(p)) {
			return true
		}
	}
}

// limiter spaces one class of an upstream's requests (Engine.wait): next is when the next may go out, waiting the requests that want a turn.
// changed is closed and replaced whenever the queue changes (one leaves, or one's priority is raised), so each waiter looks again at whether
// it is now first.
type limiter struct {
	next    time.Time
	waiting []*waiter
	changed chan struct{}
}

type waiter struct {
	prio *atomic.Int32 // the call's, so raising it moves the waiter
	seq  uint64        // arrival order, among waiters of one priority
}

func newLimiter() *limiter { return &limiter{changed: make(chan struct{})} }

// first is the waiter that goes next: the highest priority, then the earliest.
func (l *limiter) first() *waiter {
	var best *waiter
	for _, w := range l.waiting {
		if best == nil || w.prio.Load() > best.prio.Load() || (w.prio.Load() == best.prio.Load() && w.seq < best.seq) {
			best = w
		}
	}
	return best
}

func (l *limiter) remove(w *waiter) {
	for i, x := range l.waiting {
		if x == w {
			l.waiting = append(l.waiting[:i], l.waiting[i+1:]...)
			break
		}
	}
	l.signal()
}

func (l *limiter) signal() {
	close(l.changed)
	l.changed = make(chan struct{})
}

// ahead counts the waiters a new request of priority p would wait behind.
func (l *limiter) ahead(p Priority) int {
	n := 0
	for _, w := range l.waiting {
		if w.prio.Load() >= int32(p) {
			n++
		}
	}
	return n
}
