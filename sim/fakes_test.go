package main

import (
	"bytes"
	"encoding/json"
	"image/png"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSkyTracksAreTheTabDaysMeetings(t *testing.T) {
	_, _, h := digiSim(t)
	rec := do(h, "GET", "/tracks/getskytracklist", "")
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var list struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	var kgr map[string]any
	live := 0
	for _, r := range list.Data {
		if r["BravoCode"] == "KGR" {
			kgr = r
		}
		if r["Status"].(float64) == 1 && r["IsTrack"].(float64) == 1 && r["BravoCode"] != "0" {
			live++
		}
		wantKeys(t, "track", r, "Id", "Name", "TrackCode", "RacingType", "SkyAlias", "Status", "BravoCode", "IsTrack", "State", "CountryId")
	}
	if kgr == nil || kgr["TrackCode"] != "KEG" || kgr["Name"] != "Kembla Grange" || kgr["State"] != "NSW" || kgr["RacingType"] != "R" {
		t.Errorf("Kembla Grange has Sky's code KEG beside TAB's KGR, as the DigiAPI has it: %v", kgr)
	}
	if live != 1 || len(list.Data) != 3 {
		t.Errorf("one live track, and the two records the registry must leave out: %d of %d", live, len(list.Data))
	}
	for _, r := range list.Data {
		switch r["Id"].(float64) {
		case 9001:
			if r["Status"].(float64) != 0 || r["IsTrack"].(float64) != 1 {
				t.Errorf("record 9001 is an inactive track: %v", r)
			}
		case 9002:
			if r["Status"].(float64) != 1 || r["IsTrack"].(float64) != 0 {
				t.Errorf("record 9002 is not a track: %v", r)
			}
		}
	}
}

func TestTabSilksArePNGs(t *testing.T) {
	_, _, h := digiSim(t)
	a := do(h, "GET", "/v1/tab-info-service/racing/silk/RED%2C%20WHITE%20CAP", "")
	if a.Code != 200 || a.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("%d %s", a.Code, a.Header().Get("Content-Type"))
	}
	if _, err := png.Decode(bytes.NewReader(a.Body.Bytes())); err != nil {
		t.Errorf("not a PNG: %v", err)
	}
	b := do(h, "GET", "/v1/tab-info-service/racing/silk/NAVY", "")
	if bytes.Equal(a.Body.Bytes(), b.Body.Bytes()) {
		t.Error("two silks should not be the same picture")
	}
	if !bytes.Equal(a.Body.Bytes(), do(h, "GET", "/v1/tab-info-service/racing/silk/RED%2C%20WHITE%20CAP", "").Body.Bytes()) {
		t.Error("the same silk should be the same picture every time")
	}
}

func futuresSim(t *testing.T, generate bool) (*World, http.Handler) {
	t.Helper()
	w := NewWorld()
	tab := newTab(w.Now, "http://sim:8095", t.TempDir(), t.TempDir(), generate, false, false)
	return w, newRouter(w, tab, newTipsFeed(tab, 0))
}

const futuresList = "/v1/tab-info-service/racing/dates/futures/meetings?jurisdiction=NSW"

func TestFuturesAreMadeUpOnlyWhenGenerating(t *testing.T) {
	_, h := futuresSim(t, false)
	if rec := do(h, "GET", futuresList, ""); rec.Code != 404 {
		t.Errorf("with SIM_GENERATE off there are no futures: %d", rec.Code)
	}
}

func TestFuturesListAndMarketsFollowTheRealShape(t *testing.T) {
	w, h := futuresSim(t, true)
	rec := do(h, "GET", futuresList, "")
	if rec.Code != 200 {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	var list struct {
		Meetings []struct {
			Name  string `json:"meetingName"`
			Type  string `json:"raceType"`
			Races []struct {
				Name   string `json:"raceName"`
				Number int    `json:"raceNumber"`
				Date   string `json:"meetingDate"`
				Links  struct {
					Self string `json:"self"`
				} `json:"_links"`
			} `json:"races"`
		} `json:"meetings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Meetings) != 3 || list.Meetings[0].Name != "Racing Futures" || list.Meetings[0].Type != "R" || list.Meetings[1].Type != "H" || list.Meetings[2].Type != "G" {
		t.Fatalf("three pseudo-meetings, Racing, Harness and Greyhound: %+v", list.Meetings)
	}
	markets := 0
	for _, m := range list.Meetings {
		for _, r := range m.Races {
			markets++
			if r.Number != 0 || r.Date == "" || !strings.Contains(r.Links.Self, "fixedOdds=true") || !strings.HasPrefix(r.Links.Self, "http://sim:8095/") {
				t.Errorf("market %q: %+v", r.Name, r)
			}
			// The link is followed as the server follows it: the path and query as given.
			page := do(h, "GET", strings.TrimPrefix(r.Links.Self, "http://sim:8095"), "")
			if page.Code != 200 {
				t.Fatalf("%s: %d (%s)", r.Name, page.Code, r.Links.Self)
			}
			var mk struct {
				Name    string `json:"raceName"`
				Status  string `json:"raceStatus"`
				Date    string `json:"meetingDate"`
				AllIn   bool   `json:"allIn"`
				Places  int    `json:"numberOfFixedOddsPlaces"`
				Updated string `json:"fixedOddsUpdateTime"`
				Runners []struct {
					Name   string         `json:"runnerName"`
					Vacant bool           `json:"vacantBox"`
					Raw    map[string]any `json:"fixedOdds"`
				} `json:"runners"`
			}
			if err := json.Unmarshal(page.Body.Bytes(), &mk); err != nil {
				t.Fatal(err)
			}
			if mk.Name != r.Name || mk.Date != r.Date || mk.Status != "Open" || mk.Places != 4 || len(mk.Runners) < 8 {
				t.Errorf("market %q: %+v", r.Name, mk)
			}
			for i, ru := range mk.Runners {
				wantKeys(t, "fixedOdds", ru.Raw, "returnWin", "returnPlace", "returnWinOpen", "isFavouriteWin", "bettingStatus", "percentageChange")
				if i > 0 && mk.Runners[i-1].Raw["returnWin"].(float64) > ru.Raw["returnWin"].(float64) && ru.Raw["returnWin"].(float64) > 0 {
					t.Errorf("%s: shortest price first, but %v follows %v", r.Name, ru.Raw["returnWin"], mk.Runners[i-1].Raw["returnWin"])
				}
			}
			if mk.Runners[0].Raw["isFavouriteWin"] != true {
				t.Errorf("%s: the shortest price is the favourite", r.Name)
			}
		}
	}
	if markets != len(futuresMarkets) {
		t.Errorf("markets: %d", markets)
	}
	// An unknown market is a 404, and the prices move with the clock.
	if rec := do(h, "GET", "/v1/tab-info-service/racing/dates/futures/meetings/R/Racing%20Futures/races/Nothing", ""); rec.Code != 404 {
		t.Errorf("unknown market: %d", rec.Code)
	}
	link := strings.TrimPrefix(list.Meetings[0].Races[0].Links.Self, "http://sim:8095")
	prices := func() string {
		var mk struct {
			Runners []struct {
				Odds struct {
					Win float64 `json:"returnWin"`
				} `json:"fixedOdds"`
			} `json:"runners"`
		}
		if err := json.Unmarshal(do(h, "GET", link, "").Body.Bytes(), &mk); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range mk.Runners {
			out = append(out, strconv.FormatFloat(r.Odds.Win, 'f', 1, 64))
		}
		return strings.Join(out, " ")
	}
	a := prices()
	if a != prices() {
		t.Error("the same clock gives the same prices")
	}
	w.SetClock(37*time.Minute, time.Time{})
	if b := prices(); a == b {
		t.Error("the prices should move when the clock does")
	}
}

// With the checked-in fixtures (which give a race template, so any race path can be made up) a futures market is still its own answer: the made-up race's pattern
// matches the futures paths too, and once answered every market with an ordinary race.
func TestFuturesMarketIsNotShadowedByAMadeUpRace(t *testing.T) {
	s := newTab(time.Now, "http://sim", "", "../fixtures", true, true, true)
	if s.template == nil {
		t.Skip("no race template in the fixtures")
	}
	body, code := s.respond("/v1/tab-info-service/racing/dates/futures/meetings/R/Racing%20Futures/races/Melbourne%20Cup%20%28Pre%20Noms%29", "fixedOdds=true&jurisdiction=NSW")
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, body)
	}
	var mk struct {
		RaceName string           `json:"raceName"`
		Runners  []map[string]any `json:"runners"`
	}
	if err := json.Unmarshal(body, &mk); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(mk.RaceName, "Melbourne Cup") || len(mk.Runners) == 0 || mk.Runners[0]["fixedOdds"] == nil {
		t.Errorf("not a futures market: %.200s", body)
	}
}
