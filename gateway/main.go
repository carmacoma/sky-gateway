// gateway is the one place the system calls outside APIs from. Everything that wants an API's data (the graphics server, the Tips Portal)
// asks the gateway, which caches, shares, rate limits and backs off, so how often the API is called depends on its budget and the data,
// never on how often anything asks. See README.md.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	hub := NewHub(cfg.Clients, cfg.PublicBase, cfg.CacheOnly)

	// One upstream, TAB. A second API is another Upstream (see upstream.go) added here with its own folder in the cache.
	tab := newTabUpstream(cfg.TabRoot, cfg.TabJur, cfg.TabRPS, cfg.ListingTTL)
	store := &fileStore{dir: filepath.Join(cfg.DataDir, tab.Name())}
	eng := NewEngine(tab, store)
	hub.Add(tab, eng)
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

	mode := "live"
	if cfg.CacheOnly {
		mode = "cache only"
	}
	log.Printf("config: %s, %d clients, %s=%s (%d requests/s), cache %s", mode, len(cfg.Clients), tab.Name(), cfg.TabRoot, cfg.TabRPS, cfg.DataDir)
	hub.Serve(ctx, cfg.Addr)
}
