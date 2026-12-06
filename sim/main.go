// Command sim is one small server that stands in for the outside APIs when they cannot be reached: TAB, Sky's tips feed and Sky's
// Data-DigiAPI. Each is served at its real paths, so a caller changes only the base address:
//
//	TAB racing          /v1/tab-info-service/racing/dates/...    the gateway's TAB_API_ROOT
//	Sky tips feed       /ott-tips                                the gateway's TIPS_FEED_URL            (made from TAB's day)
//	Sky Data-DigiAPI    /meetings /races /racetips ...           whatever reads the DigiAPI             (made from TAB's day)
//	Racing and Sports   /ras/query (GraphQL)                     the gateway's RAS_URL                  (made from TAB's day: ras.go)
//	BetMakers RaceOdds  /betmakers/query (GraphQL)               the gateway's BETMAKERS_URL            (made from TAB's day: betmakers.go)
//	Sky track list      /tracks/getskytracklist                  the gateway's SKY_TRACKS_URL           (made from TAB's day: skytracks.go)
//	TAB futures, silks  under the TAB root                       (the TAB fake: futures.go, and /silk/<name> in tab.go)
//
// The fakes share one world (world.go): a clock, failure switches and a scripted timeline, controlled under /__sim/ (control.go).
//
// Settings (environment): LISTEN (:8095), SIM_PUBLIC_BASE (http://localhost:8095: what links in answers point at), SIM_DATA (the TAB recording,
// ../fixtures/live; or the gateway's own recording (its folder of tab-*.jsonl.gz, or one day's file), or one crawl file, or several of one day separated by commas, which give the tote more prices to replay: tote.go), SIM_DATA_ROOT (a folder the relative names in SIM_DATA are in; docker compose sets it), SIM_DAY (a date: the day to present as today when the recording has two or more with races), SIM_FIXTURES (the checked-in TAB fixtures, ../fixtures), SIM_GENERATE, SIM_SHIFT and SIM_REPLAY (true: see tab.go),
// SIM_WINDOW (60m: squeeze the day into a window of that length from now, the one-hour scenario: window.go), SIM_TIPS_MEETINGS (how many Australian meetings have tips, 6; 0 for all).
package main

import (
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // Australia/Sydney, for a container with no zone files
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func newRouter(w *World, tab *tabAPI, tips *tipsFeedAPI) *router {
	digi := newDigiAPI(tab)
	apis := []API{
		tab,
		tips,
		digi,
		newRasAPI(digi, tab.base),
		newBmAPI(digi),
		newSkyTracksAPI(digi),
	}
	w.apis = apis
	return &router{world: w, apis: apis}
}

// resolveData is SIM_DATA with SIM_DATA_ROOT put in front of every name in it that is not an absolute path. SIM_DATA is a recording, a crawl file or several
// crawl files separated by commas; the root lets docker compose give just the names (SIM_DATA_NAME=a.jsonl.gz,b.jsonl.gz) for files mounted in one folder.
func resolveData(spec, root string) string {
	if root == "" {
		return spec
	}
	parts := strings.Split(spec, ",")
	for i, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" && !filepath.IsAbs(p) {
			p = filepath.Join(root, p)
		}
		parts[i] = p
	}
	return strings.Join(parts, ",")
}

func envInt(k string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return v
	}
	return def
}

func main() {
	setupLogging()
	listen := env("LISTEN", ":8095")
	w := NewWorld()
	presentDay = os.Getenv("SIM_DAY")
	tab := newTab(w.Now, env("SIM_PUBLIC_BASE", "http://localhost:8095"), resolveData(env("SIM_DATA", "../fixtures/live"), os.Getenv("SIM_DATA_ROOT")), env("SIM_FIXTURES", "../fixtures"),
		env("SIM_GENERATE", "true") != "false", env("SIM_SHIFT", "true") != "false", env("SIM_REPLAY", "true") != "false")
	if d, err := time.ParseDuration(env("SIM_WINDOW", "0")); err == nil {
		tab.setWindow(d)
	} else {
		fatal("SIM_WINDOW is not a duration (60m)", "err", err)
	}
	tips := newTipsFeed(tab, envInt("SIM_TIPS_MEETINGS", 6))
	rt := newRouter(w, tab, tips)
	go tab.card() // warm what the day's card needs (it parses a few hundred races), so the first request is not slow
	go w.Run()
	slog.Info("sim", "listen", listen, "tab_source", tab.source, "tab_responses", tab.count, "tab_shift", tab.shift, "control", "/__sim/")
	fatal("sim stopped", "err", http.ListenAndServe(listen, rt))
}
