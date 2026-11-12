package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// queueOf starts a goroutine for each priority, in this order, that waits for a turn in g's ordinary limiter; it waits until all are queued and
// returns a function that gives the order they went out in, once all have.
func queueOf(t *testing.T, g *Engine, prios ...Priority) (order func() []Priority, calls []*atomic.Int32) {
	t.Helper()
	var mu sync.Mutex
	var out []Priority
	var wg sync.WaitGroup
	for i, p := range prios {
		c := new(atomic.Int32)
		c.Store(int32(p))
		calls = append(calls, c)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := g.wait(context.Background(), "", c); err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			out = append(out, Priority(c.Load()))
			mu.Unlock()
		}()
		waitFor(t, func() bool { g.mu.Lock(); defer g.mu.Unlock(); return len(g.limiter("").waiting) == i+1 }) // in this arrival order
	}
	return func() []Priority {
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("not every waiting request got a turn")
		}
		mu.Lock()
		defer mu.Unlock()
		return out
	}, calls
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); {
		if time.Now().After(end) {
			t.Fatal("timed out")
		}
		time.Sleep(time.Millisecond)
	}
}

// busy makes g's next turn come in d, as a request just sent does.
func busy(g *Engine, d time.Duration) {
	g.mu.Lock()
	g.limiter("").next = time.Now().Add(d)
	g.mu.Unlock()
}

// When the turns are short, the request on air goes first, then the warm one, then the background one, whatever order they came in; among one
// priority the one that has waited longest goes first.
func TestTheQueueServesTheHighestPriorityFirst(t *testing.T) {
	g := testGateway(t, newFakeTAB(t))
	tabOf(g).rps = 50 // a turn every 20 ms
	busy(g, 100*time.Millisecond)
	order, _ := queueOf(t, g, PriorityBackground, PriorityWarm, PriorityBackground, PriorityOnAir, PriorityWarm)
	got := order()
	want := []Priority{PriorityOnAir, PriorityWarm, PriorityWarm, PriorityBackground, PriorityBackground}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("went out as %v, want %v", got, want)
		}
	}
}

// The turns are still spaced by the upstream's rate: priorities change the order, not the pace.
func TestTheQueueKeepsTheRate(t *testing.T) {
	g := testGateway(t, newFakeTAB(t))
	tabOf(g).rps = 20 // a turn every 50 ms
	busy(g, 50*time.Millisecond)
	start := time.Now()
	order, _ := queueOf(t, g, PriorityWarm, PriorityOnAir, PriorityBackground, PriorityOnAir)
	order()
	if took := time.Since(start); took < 190*time.Millisecond {
		t.Errorf("four turns after a busy one took %v, want at least 200 ms", took)
	}
}

// A caller on air that joins a background call already waiting moves it up: it goes before a warm request that was waiting longer.
func TestRaisingAWaitingCallMovesItUp(t *testing.T) {
	g := testGateway(t, newFakeTAB(t))
	tabOf(g).rps = 50
	busy(g, 150*time.Millisecond)
	order, calls := queueOf(t, g, PriorityWarm, PriorityBackground)
	g.mu.Lock()
	if raise(calls[1], PriorityOnAir) {
		g.queueChanged()
	}
	g.mu.Unlock()
	if raise(calls[1], PriorityWarm) {
		t.Error("a lower priority lowered it")
	}
	if got := order(); got[0] != PriorityOnAir || got[1] != PriorityWarm {
		t.Errorf("went out as %v, want the raised call first", got)
	}
}

// A request that gives up leaves the queue, and the others still get their turns.
func TestARequestThatGivesUpLeavesTheQueue(t *testing.T) {
	g := testGateway(t, newFakeTAB(t))
	tabOf(g).rps = 50
	busy(g, 200*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	gaveUp := make(chan error, 1)
	c := new(atomic.Int32)
	c.Store(int32(PriorityOnAir))
	go func() { gaveUp <- g.wait(ctx, "", c) }()
	waitFor(t, func() bool { g.mu.Lock(); defer g.mu.Unlock(); return len(g.limiter("").waiting) == 1 })
	order, _ := queueOf(t, g, PriorityWarm)
	cancel()
	if err := <-gaveUp; err == nil {
		t.Fatal("it should have given up")
	}
	if got := order(); len(got) != 1 {
		t.Errorf("the one left waiting went out as %v", got)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if n := len(g.limiter("").waiting); n != 0 {
		t.Errorf("%d still queued", n)
	}
}

// Backlog is the wait a new request would have: until the next turn, and a turn for each waiting request that goes before it. /gateway/status
// shows who is waiting.
func TestBacklogCountsOnlyTheRequestsAhead(t *testing.T) {
	g := testGateway(t, newFakeTAB(t))
	tabOf(g).rps = 1 // a turn every second
	busy(g, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, p := range []Priority{PriorityOnAir, PriorityBackground, PriorityBackground} {
		c := new(atomic.Int32)
		c.Store(int32(p))
		go func() { _ = g.wait(ctx, "", c) }()
	}
	waitFor(t, func() bool { g.mu.Lock(); defer g.mu.Unlock(); return len(g.limiter("").waiting) == 3 })
	near := func(got, want time.Duration) bool { return got > want-time.Second && got <= want }
	if b := g.Backlog("", PriorityOnAir); !near(b, time.Hour+time.Second) {
		t.Errorf("on air waits behind one: %v", b)
	}
	if b := g.Backlog("", PriorityWarm); !near(b, time.Hour+time.Second) {
		t.Errorf("warm waits behind the one on air only: %v", b)
	}
	if b := g.Backlog("", PriorityBackground); !near(b, time.Hour+3*time.Second) {
		t.Errorf("background waits behind all three: %v", b)
	}
	q := g.Status().Queued
	if q["on-air"] != 1 || q["background"] != 2 || q["warm"] != 0 {
		t.Errorf("status queued %v", q)
	}
}

// A full key chooses its priority (none, or one not known, is warm); a reader is always background.
func TestRequestPriority(t *testing.T) {
	for _, c := range []struct {
		scope  Scope
		header string
		want   Priority
	}{
		{ScopeFull, "", PriorityWarm},
		{ScopeFull, "on-air", PriorityOnAir},
		{ScopeFull, " On-Air ", PriorityOnAir},
		{ScopeFull, "warm", PriorityWarm},
		{ScopeFull, "background", PriorityBackground},
		{ScopeFull, "urgent", PriorityWarm},
		{ScopeRead, "", PriorityBackground},
		{ScopeRead, "on-air", PriorityBackground},
	} {
		r := httptest.NewRequest("GET", "/x", nil)
		if c.header != "" {
			r.Header.Set("x-gateway-priority", c.header)
		}
		if got := requestPriority(r, c.scope); got != c.want {
			t.Errorf("scope %v, %q: %v, want %v", c.scope, c.header, got, c.want)
		}
	}
}

// A caller on air that asks for what a background caller's request is already waiting for raises that request, so it is not stuck behind the
// warm ones: the call is shared, and it waits at the priority of the most important caller sharing it.
func TestJoiningASharedCallRaisesIt(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	tabOf(g).rps = 1
	busy(g, time.Hour)
	u := tabOf(g).root + today() + "/meetings"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _, _ = g.Get(withPriority(ctx, PriorityBackground), u, 0, false) }()
	waitFor(t, func() bool { g.mu.Lock(); defer g.mu.Unlock(); return len(g.limiter("").waiting) == 1 })
	go func() { _, _ = g.Get(withPriority(ctx, PriorityOnAir), u, 0, false) }()
	waitFor(t, func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		call := g.inflight[cacheKey(u)]
		return call != nil && Priority(call.prio.Load()) == PriorityOnAir
	})
	if f.hits.Load() != 0 {
		t.Error("the upstream was asked before its turn")
	}
}

// Every answer says which upstream it came from and when the data was received; a copy served from the cache keeps the time it was received, while
// its age grows.
func TestAnswersSayWhichUpstreamAndWhen(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	srv := httptest.NewServer(testHub(g).Handler())
	defer srv.Close()
	p := gwPrefix + "/dates/" + today() + "/meetings"
	before := time.Now()
	first := request(t, srv, p, "full", nil)
	at, err := time.Parse(time.RFC3339Nano, first.Header.Get("x-data-at"))
	if first.StatusCode != 200 || err != nil || at.Before(before.Add(-time.Second)) || at.After(time.Now()) {
		t.Fatalf("first answer: %d, x-data-at %q (%v)", first.StatusCode, first.Header.Get("x-data-at"), err)
	}
	if up := first.Header.Get("x-data-upstream"); up != "tab" {
		t.Errorf("x-data-upstream %q, want tab", up)
	}
	time.Sleep(20 * time.Millisecond)
	again := request(t, srv, p, "k", nil) // a reader, from the cache
	if again.Header.Get("x-data-at") != first.Header.Get("x-data-at") || again.Header.Get("x-data-fetched") == "1" {
		t.Errorf("a cached copy: x-data-at %q, first %q", again.Header.Get("x-data-at"), first.Header.Get("x-data-at"))
	}
	if again.Header.Get("x-data-upstream") != "tab" {
		t.Errorf("a cached copy: x-data-upstream %q", again.Header.Get("x-data-upstream"))
	}
}

// The rule that a reader does not join a long queue holds for every upstream now, not only the DigiAPI, and /gateway/status counts the readers
// sent away. A full key's background request waits instead.
func TestReaderIsSentAwayFromAnyLongQueue(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	tabOf(g).rps = 1
	srv := httptest.NewServer(testHub(g).Handler())
	defer srv.Close()
	busy(g, time.Minute)
	r := request(t, srv, gwPrefix+"/dates/"+today()+"/meetings", "k", nil)
	if r.StatusCode != http.StatusServiceUnavailable || r.Header.Get("Retry-After") == "" || f.hits.Load() != 0 {
		t.Fatalf("a reader and a minute's queue: %d, %d calls", r.StatusCode, f.hits.Load())
	}
	if n := g.Status().Busy; n != 1 {
		t.Errorf("status refusedBusy %d, want 1", n)
	}
	busy(g, 50*time.Millisecond)
	r = request(t, srv, gwPrefix+"/dates/"+today()+"/meetings?x=1", "full", map[string]string{"x-gateway-priority": "background"})
	if r.StatusCode != 200 {
		t.Errorf("a full key's background request: %d, want it to wait and be served", r.StatusCode)
	}
}
