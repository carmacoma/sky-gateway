// Command sim is one small server that stands in for the outside APIs when they cannot be reached: TAB, Sky's tips feed and Sky's
// Data-DigiAPI. Each is served at its real paths, so a caller changes only the base address:
//
//	TAB racing          /v1/tab-info-service/racing/dates/...    the gateway's TAB_API_ROOT
//	Sky tips feed       /ott-tips                                the gateway's TIPS_FEED_URL            (not built yet)
//	Sky Data-DigiAPI    /meetings /races /racetips ...           whatever reads the DigiAPI             (not built yet)
//
// The fakes share one world (world.go): a clock, failure switches and a scripted timeline, controlled under /__sim/ (control.go).
//
// Settings (environment): LISTEN (:8095), SIM_PUBLIC_BASE (http://localhost:8095: what links in answers point at), SIM_DATA (the TAB recording,
// ../server/fixtures/live), SIM_FIXTURES (the checked-in TAB fixtures, ../server/fixtures), SIM_GENERATE and SIM_SHIFT (true: see tab.go).
package main

import (
	"log"
	"net/http"
	"os"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func newRouter(w *World, tab *tabAPI) *router {
	apis := []API{
		tab,
		&stub{name: "tipsfeed", paths: []string{"/ott-tips"}, empty: `[]`},
		&stub{name: "digiapi", paths: []string{"/meetings", "/races", "/racetips", "/racedetails", "/racerunners", "/raceresults", "/exoticresults", "/racepools", "/rundown", "/races-schedule-by-channel", "/tab-odd-runners-market-order"}, empty: `{}`},
	}
	w.apis = apis
	return &router{world: w, apis: apis}
}

func main() {
	listen := env("LISTEN", ":8095")
	w := NewWorld()
	tab := newTab(w.Now, env("SIM_PUBLIC_BASE", "http://localhost:8095"), env("SIM_DATA", "../server/fixtures/live"), env("SIM_FIXTURES", "../server/fixtures"),
		env("SIM_GENERATE", "true") != "false", env("SIM_SHIFT", "true") != "false")
	rt := newRouter(w, tab)
	go w.Run()
	log.Printf("sim on %s: tab (%s, %d responses, time shift %s), tipsfeed and digiapi not built yet; control under /__sim/", listen, tab.source, tab.count, tab.shift)
	log.Fatal(http.ListenAndServe(listen, rt))
}
