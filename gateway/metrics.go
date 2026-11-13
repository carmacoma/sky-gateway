package main

import (
	"fmt"
	"net/http"
	"runtime"
	"sort"
	"strings"
	"time"
)

// GET /metrics: what each upstream's engine has done, and the process, in the Prometheus text format (docs/MONITORING.md), so Grafana can scrape the gateway and the
// monitoring page can read it. It needs a key like /gateway/status (a scraper sends it as the x-gateway-key header); every client's scope may read it.

var processStarted = time.Now()

func (h *Hub) serveMetrics(w http.ResponseWriter, _ *http.Request, _ Client) {
	names := make([]string, 0, len(h.ups))
	for n := range h.ups {
		names = append(names, n)
	}
	sort.Strings(names)
	status := make(map[string]EngineStatus, len(names))
	for _, n := range names {
		status[n] = h.ups[n].eng.Status()
	}
	var b strings.Builder
	family := func(name, kind, help string, value func(EngineStatus) float64) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
		for _, n := range names {
			fmt.Fprintf(&b, "%s{upstream=%q} %g\n", name, n, value(status[n]))
		}
	}
	family("gfx_gateway_upstream_requests_total", "counter", "Requests the gateway has made to the outside API, by upstream.", func(s EngineStatus) float64 { return float64(s.Upstream) })
	family("gfx_gateway_served_fresh_total", "counter", "Answers served from a cached copy that was still fresh.", func(s EngineStatus) float64 { return float64(s.Fresh) })
	family("gfx_gateway_served_stale_total", "counter", "Answers served from an older copy because the API could not be asked.", func(s EngineStatus) float64 { return float64(s.Stale) })
	family("gfx_gateway_shared_requests_total", "counter", "Requests that waited on another request already going to the API.", func(s EngineStatus) float64 { return float64(s.Shared) })
	family("gfx_gateway_refused_by_breaker_total", "counter", "Requests the circuit breaker refused to send to the API.", func(s EngineStatus) float64 { return float64(s.Refused) })
	family("gfx_gateway_errors_total", "counter", "Requests to the API that failed.", func(s EngineStatus) float64 { return float64(s.Errors) })
	family("gfx_gateway_cached_entries", "gauge", "Responses the gateway holds in memory.", func(s EngineStatus) float64 { return float64(s.Cached) })
	family("gfx_gateway_paused", "gauge", "1 while the circuit breaker has the upstream paused.", func(s EngineStatus) float64 {
		if s.Paused {
			return 1
		}
		return 0
	})
	if h.rec != nil {
		counts, failed := h.rec.Recorded()
		fmt.Fprintf(&b, "# HELP gfx_gateway_recorded_total Requests to the outside API written to the recording (GATEWAY_RECORD), by upstream.\n# TYPE gfx_gateway_recorded_total counter\n")
		for _, n := range names {
			fmt.Fprintf(&b, "gfx_gateway_recorded_total{upstream=%q} %d\n", n, counts[n])
		}
		fmt.Fprintf(&b, "# HELP gfx_gateway_record_failures_total Writes to the recording that failed.\n# TYPE gfx_gateway_record_failures_total counter\ngfx_gateway_record_failures_total %d\n", failed)
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	gauge := func(name, kind, help string, v float64) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n%s %g\n", name, help, name, kind, name, v)
	}
	gauge("gfx_gateway_uptime_seconds", "gauge", "Seconds since the gateway started.", time.Since(processStarted).Seconds())
	gauge("gfx_gateway_goroutines", "gauge", "Goroutines now.", float64(runtime.NumGoroutine()))
	gauge("gfx_gateway_memory_heap_bytes", "gauge", "Go heap in use.", float64(ms.HeapAlloc))
	gauge("gfx_gateway_gc_pause_seconds_total", "counter", "Total time the garbage collector has paused the gateway.", float64(ms.PauseTotalNs)/1e9)
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = w.Write([]byte(b.String()))
}
