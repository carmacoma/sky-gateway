// Command sim is one small server that stands in for the outside APIs when they cannot be reached: TAB, Sky's tips feed and Sky's
// Data-DigiAPI. Each is served at its real paths, so a caller changes only the base address:
//
//	TAB racing          /v1/tab-info-service/racing/dates/...    the gateway's TAB_API_ROOT
//	Sky tips feed       /ott-tips                                the gateway's TIPS_FEED_URL            (made from TAB's day)
//	Sky Data-DigiAPI    /meetings /races /racetips ...           whatever reads the DigiAPI             (not built yet)
//
// The fakes share one world (world.go): a clock, failure switches and a scripted timeline, controlled under /__sim/ (control.go).
//
// Settings (environment): LISTEN (:8095), SIM_PUBLIC_BASE (http://localhost:8095: what links in answers point at), SIM_DATA (the TAB recording,
// ../server/fixtures/live), SIM_FIXTURES (the checked-in TAB fixtures, ../server/fixtures), SIM_GENERATE, SIM_SHIFT and SIM_REPLAY (true: see tab.go),
// SIM_TIPS_MEETINGS (how many Australian meetings have tips, 6; 0 for all).
package main

import (
	"log"
	"net/http"
	"os"
	"strconv"
	_ "time/tzdata" // Australia/Sydney, for a container with no zone files
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func newRouter(w *World, tab *tabAPI, tips *tipsFeedAPI) *router {
	apis := []API{
		tab,
		tips,
		&stub{name: "digiapi", paths: []string{"/meetings", "/races", "/racetips", "/racedetails", "/racerunners", "/raceresults", "/exoticresults", "/racepools", "/rundown", "/races-schedule-by-channel", "/tab-odd-runners-market-order"}, empty: `{}`},
	}
	w.apis = apis
	return &router{world: w, apis: apis}
}

func envInt(k string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return v
	}
	return def
}

func main() {
	listen := env("LISTEN", ":8095")
	w := NewWorld()
	tab := newTab(w.Now, env("SIM_PUBLIC_BASE", "http://localhost:8095"), env("SIM_DATA", "../server/fixtures/live"), env("SIM_FIXTURES", "../server/fixtures"),
		env("SIM_GENERATE", "true") != "false", env("SIM_SHIFT", "true") != "false", env("SIM_REPLAY", "true") != "false")
	tips := newTipsFeed(tab, envInt("SIM_TIPS_MEETINGS", 6))
	rt := newRouter(w, tab, tips)
	go tab.card() // warm what the day's card needs (it parses a few hundred races), so the first request is not slow
	go w.Run()
	log.Printf("sim on %s: tab (%s, %d responses, time shift %s), digiapi not built yet; control under /__sim/", listen, tab.source, tab.count, tab.shift)
	log.Fatal(http.ListenAndServe(listen, rt))
}
