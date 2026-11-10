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
	if weak := weakClients(cfg.Clients); len(weak) > 0 {
		slog.Warn("weak client key: a key is one that is written in the repository or a placeholder, so anyone who has read the documentation can use it on this gateway: make real ones, e.g. `openssl rand -hex 16`; scripts/dev-stack.sh and the live scripts do it for you", "clients", strings.Join(weak, ", "), "addr", cfg.Addr)
	}

	// An upstream is added here with its own folder in the cache, its engine and a sweep of its files (see upstream.go): TAB, the
	// third-party tips feed when TIPS_FEED_URL is set, the Data-DigiAPI when DIGIAPI_URL is, Racing and Sports when RAS_URL is, and BetMakers when
	// BETMAKERS_URL is.
	add := func(up Upstream) {
		store := &fileStore{dir: filepath.Join(cfg.DataDir, up.Name())}
		eng := NewEngine(up, store)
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
	tab := newTabUpstream(cfg.TabRoot, cfg.TabJur, cfg.TabRPS, cfg.ListingTTL)
	add(tab)
	feed := ""
	if f := newFeedUpstream(cfg.FeedURL, cfg.FeedTTL, 1); f != nil {
		add(f)
		feed = fmt.Sprintf(", %s=%s%s (every %s at most)", f.Name(), f.target.Host, f.path, cfg.FeedTTL)
	}

	if d := newDigiUpstream(cfg.DigiURL, cfg.DigiTTL, cfg.DigiGap); d != nil {
		d.resultGap = cfg.DigiResult
		add(d)
		feed += fmt.Sprintf(", %s=%s (one call every %s at most%s)", d.Name(), d.base.Host, cfg.DigiGap, resultNote(cfg.DigiResult))
	}

	if st := newSkyTracksUpstream(cfg.SkyTracksURL, cfg.SkyTracksTTL); st != nil {
		add(st)
		feed += fmt.Sprintf(", %s=%s%s (kept %s)", st.Name(), st.target.Host, st.target.Path, cfg.SkyTracksTTL)
	}

	if s := newSilksUpstream(cfg.SilksURL, 7*24*time.Hour, 5); s != nil {
		add(s)
		feed += fmt.Sprintf(", %s=%s (a picture is fetched once, then kept)", s.Name(), s.base.Host)
	}

	if cfg.RasURL != "" {
		if r := newRasUpstream(cfg.RasURL, cfg.RasTTL, cfg.RasRPS, cfg.rasAuth()); r != nil {
			add(r)
			feed += fmt.Sprintf(", %s=%s (%d a second at most, %s)", r.Name(), r.endpoint.Host, cfg.RasRPS, r.auth.mode())
		}
	}

	if cfg.BmURL != "" {
		if b := newBmUpstream(cfg.BmURL, cfg.BmTTL, cfg.BmRPS, cfg.bmAuth()); b != nil {
			add(b)
			feed += fmt.Sprintf(", %s=%s (%d a second at most, %s)", b.Name(), b.endpoint.Host, cfg.BmRPS, b.auth.mode())
		}
	}

	if ts := newTabSilksUpstream(tab.base(), 7*24*time.Hour, 3); ts != nil { // TAB's own silks, for the runners Sky has none for (/silks/tab/<name>, no key)
		add(ts)
	}

	mode := "live"
	if cfg.CacheOnly {
		mode = "cache only"
	}
	slog.Info("config", "mode", mode, "clients", len(cfg.Clients), "upstream", tab.Name(), "root", cfg.TabRoot, "rps", cfg.TabRPS, "others", strings.TrimPrefix(feed, ", "), "cache", cfg.DataDir)
	hub.Serve(ctx, cfg.Addr)
}

// resultNote says in the start-up line what DIGIAPI_RESULT_MS does, if it is set.
func resultNote(gap time.Duration) string {
	if gap <= 0 {
		return ""
	}
	return fmt.Sprintf("; a race's result is asked for every %s once it has closed", gap)
}
