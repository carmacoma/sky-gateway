// gateway is the one place the system calls outside APIs from. Everything that wants an API's data (the graphics server, the Tips Portal)
// asks the gateway, which caches, shares, rate limits and backs off, so how often the API is called depends on its budget and the data,
// never on how often anything asks. See README.md.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func main() {
	setupLogging()
	cfg, err := loadConfig()
	if err != nil {
		fatal("config", "err", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	hub := NewHub(cfg.Clients, cfg.PublicBase, cfg.CacheOnly)
	rec, err := NewRecorder(cfg.RecordDir, cfg.RecordUpstreams, cfg.RecordDays, cfg.RecordMax, newS3Store(cfg.S3Endpoint, cfg.S3Bucket, cfg.S3Region, cfg.S3AccessKey, cfg.S3SecretKey), cfg.RecordEvery)
	if err != nil {
		fatal("recording", "dir", cfg.RecordDir, "err", err)
	}
	hub.rec = rec
	go rec.Run(ctx)
	if weak := weakClients(cfg.Clients); len(weak) > 0 {
		slog.Warn("weak client key: a key is one that is written in the repository or a placeholder, so anyone who has read the documentation can use it on this gateway: make real ones, e.g. `openssl rand -hex 16`; scripts/dev-stack.sh and the live scripts do it for you", "clients", strings.Join(weak, ", "), "addr", cfg.Addr)
	}

	// An upstream is added here with its own folder in the cache, its engine (with its rate and budget from its settings, settings.go) and a
	// sweep of its files (see upstream.go): TAB, the third-party tips feed when TIPS_FEED_URL is set, the Data-DigiAPI when DIGIAPI_URL is, Racing
	// and Sports when RAS_URL is, and BetMakers when BETMAKERS_URL is.
	add := func(up Upstream, set upstreamSettings) {
		store := &fileStore{dir: filepath.Join(cfg.DataDir, up.Name())}
		eng := NewEngine(up, store)
		eng.SetRecorder(rec)
		if set.Prefix != "" {
			eng.SetLimits(set.gap(), set.Budget)
		}
		hub.Add(up, eng)
		go eng.Run(ctx)
		go func() {
			for {
				store.Sweep(time.Now(), time.Duration(cfg.CacheDays)*24*time.Hour, int64(cfg.CacheMaxMB)<<20)
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Hour):
				}
			}
		}()
	}
	tab := newTabUpstream(cfg.Tab.URL, cfg.TabJur, cfg.Tab.RPS, cfg.Tab.TTL)
	add(tab, cfg.Tab)
	feed := ""
	if f := newFeedUpstream(cfg.Feed.URL, cfg.Feed.TTL, cfg.Feed.RPS); f != nil {
		add(f, cfg.Feed)
		feed = fmt.Sprintf(", %s=%s%s (every %s at most%s)", f.Name(), f.target.Host, f.path, cfg.Feed.TTL, limitsNote(cfg.Feed))
	}

	if d := newDigiUpstream(cfg.Digi.URL, cfg.Digi.TTL, cfg.Digi.gap()); d != nil {
		d.resultGap = cfg.DigiResult
		add(d, cfg.Digi)
		feed += fmt.Sprintf(", %s=%s (one call every %s at most%s%s)", d.Name(), d.base.Host, cfg.Digi.gap(), resultNote(cfg.DigiResult), limitsNote(cfg.Digi))
	}

	if st := newSkyTracksUpstream(cfg.SkyTracks.URL, cfg.SkyTracks.TTL); st != nil {
		add(st, cfg.SkyTracks)
		feed += fmt.Sprintf(", %s=%s%s (kept %s%s)", st.Name(), st.target.Host, st.target.Path, cfg.SkyTracks.TTL, limitsNote(cfg.SkyTracks))
	}

	if s := newSilksUpstream(cfg.Silks.URL, cfg.Silks.TTL, cfg.Silks.RPS); s != nil {
		add(s, cfg.Silks)
		feed += fmt.Sprintf(", %s=%s (a picture is fetched once, then kept%s)", s.Name(), s.base.Host, limitsNote(cfg.Silks))
	}

	if cfg.Ras.URL != "" {
		if r := newRasUpstream(cfg.Ras.URL, cfg.Ras.TTL, cfg.Ras.RPS, cfg.rasAuth()); r != nil {
			add(r, cfg.Ras)
			feed += fmt.Sprintf(", %s=%s (one call every %s at most, %s%s)", r.Name(), r.endpoint.Host, cfg.Ras.gap(), r.auth.mode(), limitsNote(cfg.Ras))
		}
	}

	if cfg.Bm.URL != "" {
		if b := newBmUpstream(cfg.Bm.URL, cfg.Bm.TTL, cfg.Bm.RPS, cfg.bmAuth()); b != nil {
			add(b, cfg.Bm)
			feed += fmt.Sprintf(", %s=%s (one call every %s at most, %s%s)", b.Name(), b.endpoint.Host, cfg.Bm.gap(), b.auth.mode(), limitsNote(cfg.Bm))
		}
	}

	if ts := newTabSilksUpstream(tab.base(), 7*24*time.Hour, 3); ts != nil { // TAB's own silks, for the runners Sky has none for (/silks/tab/<name>, no key)
		add(ts, upstreamSettings{})
	}
	if old := cfg.oldNames(); len(old) > 0 {
		slog.Info("old setting names: they still work, but have new names now (gateway/README.md, Settings)", "names", strings.Join(old, ", "))
	}

	mode := "live"
	if cfg.CacheOnly {
		mode = "cache only"
	}
	slog.Info("config", "mode", mode, "clients", len(cfg.Clients), "upstream", tab.Name(), "root", cfg.Tab.URL, "gap", cfg.Tab.gap(), "others", strings.TrimPrefix(feed, ", "), "cache", cfg.DataDir)
	hub.Serve(ctx, cfg.Addr)
}

// limitsNote says in the start-up line what budget an upstream has, if any.
func limitsNote(s upstreamSettings) string {
	if s.Budget <= 0 {
		return ""
	}
	return fmt.Sprintf("; %d calls an hour", s.Budget)
}

// resultNote says in the start-up line what DIGIAPI_RESULT_MS does, if it is set.
func resultNote(gap time.Duration) string {
	if gap <= 0 {
		return ""
	}
	return fmt.Sprintf("; a race's result is asked for every %s once it has closed", gap)
}
