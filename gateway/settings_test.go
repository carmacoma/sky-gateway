package main

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// With nothing set, every upstream has the settings it had before the shared shape.
func TestSettingsDefaultsAreTheOldOnes(t *testing.T) {
	tab, digi, sky, silks, ras, bm, feed := readUpstream(specTab), readUpstream(specDigi), readUpstream(specSkyTracks), readUpstream(specSilks), readUpstream(specRas), readUpstream(specBm), readUpstream(specFeed)
	if tab.URL != "https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/" || tab.TTL != 20*time.Second || tab.gap() != 250*time.Millisecond {
		t.Errorf("TAB %+v", tab)
	}
	if digi.URL != "" || digi.TTL != 30*time.Second || digi.gap() != 5*time.Second {
		t.Errorf("DigiAPI %+v", digi)
	}
	if sky.TTL != 168*time.Hour || silks.TTL != 7*24*time.Hour || silks.RPS != 5 || feed.TTL != 30*time.Second || feed.gap() != time.Second {
		t.Errorf("sky %+v silks %+v feed %+v", sky, silks, feed)
	}
	if ras.TTL != 30*time.Second || ras.RPS != 2 || !strings.HasPrefix(ras.TokenURL, "https://sso.dev.racingandsports.com/") || bm.TTL != 15*time.Second || bm.RPS != 4 || bm.TokenURL != "https://issuer.coreapi.gcpintau.tbm.sh/oauth2/token" {
		t.Errorf("ras %+v bm %+v", ras, bm)
	}
	for _, s := range []upstreamSettings{tab, digi, sky, silks, ras, bm, feed} {
		if s.Budget != 0 || len(s.OldNames) != 0 {
			t.Errorf("%s: budget %d, old names %v", s.Prefix, s.Budget, s.OldNames)
		}
	}
}

// Every upstream reads the same names with its own prefix.
func TestSettingsReadTheSharedNames(t *testing.T) {
	t.Setenv("TAB_URL", "http://stand-in:8090/v1/tab-info-service/racing/dates/")
	t.Setenv("TAB_RPS", "10")
	t.Setenv("TAB_SECONDS", "45")
	t.Setenv("RAS_BUDGET", "600")
	t.Setenv("RAS_TOKEN", "DEMO")
	t.Setenv("SILKS_HOST_INTERVAL_MS", "750")
	t.Setenv("DIGIAPI_RPS", "5")
	tab, ras, silks, digi := readUpstream(specTab), readUpstream(specRas), readUpstream(specSilks), readUpstream(specDigi)
	if tab.URL != "http://stand-in:8090/v1/tab-info-service/racing/dates/" || tab.gap() != 100*time.Millisecond || tab.TTL != 45*time.Second {
		t.Errorf("TAB %+v", tab)
	}
	if ras.Budget != 600 || ras.Token != "DEMO" {
		t.Errorf("RAS %+v", ras)
	}
	if silks.gap() != 750*time.Millisecond {
		t.Errorf("a gap: %v", silks.gap())
	}
	if digi.gap() != 200*time.Millisecond {
		t.Errorf("a rate that is set replaces the DigiAPI's default gap: %v", digi.gap())
	}
	t.Setenv("DIGIAPI_INTERVAL_MS", "1000")
	if g := readUpstream(specDigi).gap(); g != time.Second {
		t.Errorf("the gap wins over the rate when both are set: %v", g)
	}
	t.Setenv("TAB_RPS", "nonsense")
	if g := readUpstream(specTab).gap(); g != 250*time.Millisecond {
		t.Errorf("a setting that is not a positive number keeps the default: %v", g)
	}
}

// The names from before the shape still work, in their own units, and are noted so the start-up log can say to rename them; a new name that is set
// wins over its old one.
func TestOldSettingNamesStillWork(t *testing.T) {
	t.Setenv("TAB_API_ROOT", "http://old:8090/v1/tab-info-service/racing/dates/")
	t.Setenv("GATEWAY_RPS", "8")
	t.Setenv("GATEWAY_LISTING_SECONDS", "40")
	t.Setenv("SKY_TRACKS_HOURS", "2")
	t.Setenv("SILKS_HOST_URL", "https://silks.example")
	t.Setenv("SILKS_URL", "http://this-host:8081/silks") // the graphics server's setting, not the gateway's
	tab, sky, silks := readUpstream(specTab), readUpstream(specSkyTracks), readUpstream(specSilks)
	if tab.URL != "http://old:8090/v1/tab-info-service/racing/dates/" || tab.RPS != 8 || tab.TTL != 40*time.Second || len(tab.OldNames) != 3 {
		t.Errorf("TAB from old names: %+v", tab)
	}
	if sky.TTL != 2*time.Hour || silks.URL != "https://silks.example" {
		t.Errorf("SKY_TRACKS_HOURS is hours, SILKS_HOST_URL the URL (and SILKS_URL is left alone): %v %q", sky.TTL, silks.URL)
	}
	t.Setenv("TAB_URL", "http://new:8090/v1/tab-info-service/racing/dates/")
	if tab := readUpstream(specTab); tab.URL != "http://new:8090/v1/tab-info-service/racing/dates/" || strings.Contains(strings.Join(tab.OldNames, ","), "TAB_API_ROOT") {
		t.Errorf("the new name wins: %q, old names %v", tab.URL, tab.OldNames)
	}
	t.Setenv("GATEWAY_KEY", "0123456789abcdef")
	c, err := loadConfig()
	if err != nil || !strings.Contains(strings.Join(c.oldNames(), ","), "SKY_TRACKS_HOURS") {
		t.Errorf("the config lists the old names in use: %v %v", c.oldNames(), err)
	}
}

// Only an upstream that signs in reads the token settings.
func TestSettingNames(t *testing.T) {
	names := "," + strings.Join(settingNames(), ",") + ","
	for _, want := range []string{"TAB_URL", "TAB_BUDGET", "DIGIAPI_INTERVAL_MS", "SKY_TRACKS_SECONDS", "SILKS_HOST_RPS", "TIPS_FEED_URL", "RAS_CLIENT_SECRET", "BETMAKERS_TOKEN_URL"} {
		if !strings.Contains(names, ","+want+",") {
			t.Errorf("%s is not read", want)
		}
	}
	for _, not := range []string{"TAB_TOKEN", "DIGIAPI_CLIENT_ID", "TAB_API_ROOT", "SILKS_URL"} {
		if strings.Contains(names, ","+not+",") {
			t.Errorf("%s should not be a name of the shape", not)
		}
	}
}

// gateway/docker-compose.yml passes every name of the shape into the container (or the gateway never sees it), and the old names too, as they are, so
// a .env written with them keeps working (the gateway reads an old name in its own unit: compose could not turn SKY_TRACKS_HOURS into seconds).
func TestComposeFileListsEverySetting(t *testing.T) {
	f, err := os.Open("docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	env := map[string]string{}
	line := regexp.MustCompile(`^      ([A-Z][A-Z0-9_]+): (.*)$`) // the gateway service's environment entries
	inGateway := false
	for sc := bufio.NewScanner(f); sc.Scan(); {
		l := sc.Text()
		switch {
		case l == "  gateway:":
			inGateway = true
		case strings.HasPrefix(l, "  ") && !strings.HasPrefix(l, "   ") && !strings.HasPrefix(l, "  #"):
			inGateway = false
		}
		if m := line.FindStringSubmatch(l); inGateway && m != nil {
			env[m[1]] = m[2]
		}
	}
	for _, n := range settingNames() {
		if _, ok := env[n]; !ok {
			t.Errorf("%s is not passed to the gateway in docker-compose.yml", n)
		}
	}
	for _, sp := range upstreamSpecs {
		for _, o := range sp.old {
			if v, ok := env[o.name]; !ok || v != "${"+o.name+":-}" {
				t.Errorf("the old name %s is not passed as it is: %q", o.name, v)
			}
		}
	}
}

// The gateway and the graphics server often share one .env (the NUC's), so no setting of the gateway's shape may be a name the server reads too: the
// gateway would take the server's value for its own (SILKS_URL, where the displays reach the gateway's /silks, is the server's).
func TestNoSettingIsAlsoTheServers(t *testing.T) {
	files, err := filepath.Glob("../server/*.go")
	if err != nil || len(files) == 0 {
		t.Skip("the server's code is not beside the gateway's")
	}
	read := regexp.MustCompile(`\benv[A-Za-z]*\("([A-Z][A-Z0-9_]+)"`)
	server := map[string]bool{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range read.FindAllStringSubmatch(string(b), -1) {
			server[m[1]] = true
		}
	}
	if !server["SILKS_URL"] {
		t.Fatal("the search found none of the server's settings")
	}
	for _, n := range settingNames() {
		if server[n] {
			t.Errorf("%s is read by the graphics server too", n)
		}
	}
}

// The rate from the settings replaces the upstream's own.
func TestSetLimitsSetsTheGap(t *testing.T) {
	g := testGateway(t, newFakeTAB(t)) // TAB at 1000 a second
	g.SetLimits(80*time.Millisecond, 0)
	c := new(atomic.Int32)
	start := time.Now()
	for i := 0; i < 3; i++ {
		if err := g.wait(context.Background(), "", c); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(start); took < 150*time.Millisecond {
		t.Errorf("three requests 80 ms apart took %v", took)
	}
}

// A budget of calls an hour: background requests stop first, when a fifth of it is left; the rest go on until it is spent. Nothing refused counts
// against the upstream, and /gateway/status says what is left.
func TestBudgetStopsBackgroundFirst(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	g.SetLimits(0, 5)
	ask := func(i int, p Priority) error {
		_, err := g.Get(withPriority(context.Background(), p), tabOf(g).root+today()+"/meetings/R/V"+string(rune('A'+i))+"/races/1", 0, false)
		return err
	}
	for i := 0; i < 4; i++ {
		if err := ask(i, PriorityBackground); err != nil {
			t.Fatalf("background call %d of 5: %v", i+1, err)
		}
	}
	if err := ask(4, PriorityBackground); err == nil {
		t.Fatal("with a fifth of the budget left, a background request is refused")
	}
	if err := ask(5, PriorityWarm); err != nil {
		t.Fatalf("a warm request still has the last call: %v", err)
	}
	if err := ask(6, PriorityOnAir); err == nil {
		t.Fatal("with the budget spent, even on air is refused")
	}
	st := g.Status()
	if f.hits.Load() != 5 || st.Paused || st.Budget != 5 || st.Left == nil || *st.Left != 0 || st.Over != 2 {
		t.Errorf("calls %d, status %+v", f.hits.Load(), st)
	}
}

// A request the budget refuses, with nothing held, is a 503 that says when to ask again; with a copy held, the copy comes back marked stale.
func TestBudgetRefusalOverHTTP(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	g.SetLimits(0, 1)
	srv := httptest.NewServer(testHub(g).Handler())
	defer srv.Close()
	p := gwPrefix + "/dates/" + today() + "/meetings"
	if r := request(t, srv, p, "full", nil); r.StatusCode != 200 {
		t.Fatalf("the one call: %d", r.StatusCode)
	}
	r := request(t, srv, p+"?x=1", "full", nil)
	if r.StatusCode != http.StatusServiceUnavailable || r.Header.Get("Retry-After") == "" || !strings.Contains(r.body, "budget") {
		t.Errorf("nothing held: %d %q %s", r.StatusCode, r.Header.Get("Retry-After"), r.body)
	}
	old := gwMinRefetch
	gwMinRefetch = time.Millisecond // so a forced refresh may ask again at once
	t.Cleanup(func() { gwMinRefetch = old })
	time.Sleep(5 * time.Millisecond)
	r = request(t, srv, p, "full", map[string]string{"x-gateway-force": "1"})
	if r.StatusCode != 200 || r.Header.Get("x-data-stale") != "1" || !strings.Contains(r.Header.Get("x-data-error"), "budget") {
		t.Errorf("a copy held: %d stale %q error %q", r.StatusCode, r.Header.Get("x-data-stale"), r.Header.Get("x-data-error"))
	}
}
