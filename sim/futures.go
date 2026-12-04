package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// TAB's futures markets (the server's futures feed, server/futures.go in the graphics repository; the shapes are in that repository's docs/FUTURES.md and
// in carmacoma/apiCollection apis/tab/NOTES.md): the dates list has an entry named "futures" (fixtures/dates.json already has it), whose meetings are
// three pseudo-meetings, Racing Futures (R), Harness Futures (H) and Greyhound Futures (G). Each of their "races" is one market: raceNumber 0, a name, a date
// and a link to the market's page, which has the runners (names and fixed odds only: no number, no pool).
//
// The recording, if it holds the real list or a real market, wins (the lookup in respond comes first). Otherwise, with SIM_GENERATE on, these are made up:
// a few markets in each category with fields of 10 to 24 horses, dogs or pacers, shortest price first, whose prices drift a little with the world's clock
// (percentageChange is the last move, returnWinOpen the price the market opened at), so the futures controller and its graphic have something to show that
// changes. Guessed, because no real answer is in the notes: the link a market's page has (.../dates/futures/meetings/<type>/<category>/races/<market>),
// the markets' names and dates, the field, and the prices. Not the shape, which is the real one.
type futuresMarket struct {
	typ, category, name string
	days                int // the market's race is this many days from today
	allIn               bool
	field               int
}

var futuresMarkets = []futuresMarket{
	{"R", "Racing Futures", "Melbourne Cup (Pre Noms)", 33, false, 24},
	{"R", "Racing Futures", "Golden Eagle (All In)", 20, true, 14},
	{"R", "Racing Futures", "Caulfield Cup", 15, false, 20},
	{"R", "Racing Futures", "The Everest (All In)", 40, true, 12},
	{"H", "Harness Futures", "Inter Dominion Final", 60, false, 16},
	{"H", "Harness Futures", "Miracle Mile (Pre Noms)", 45, false, 12},
	{"G", "Greyhound Futures", "Melbourne Cup (Greyhounds)", 25, false, 8},
}

var futuresPath = regexp.MustCompile(`^/v1/tab-info-service/racing/dates/futures/meetings(?:/([A-Za-z])/([^/]+)/races/([^/]+))?/?$`)

// A pool of names, drawn from by market and place in the field, so a market's field is the same whenever it is asked.
var futuresNames = []string{
	"Ocean Pearl", "Silver Comet", "Northern Star", "Red Harvest", "Blue Lagoon", "Quick Draw", "Gold Standard", "Midnight Run", "Storm Chaser", "Lucky Strike",
	"Iron Duke", "Desert Rose", "Winter Wind", "Copper Crown", "Velvet Hammer", "Sea Spirit", "Thunder Road", "Paper Moon", "Black Opal", "High Society",
	"Wild Orchid", "Bold Venture", "Crimson Tide", "Spring Fever", "Grand Design", "Lone Ranger", "Pocket Rocket", "Royal Decree", "Silent Partner", "Tall Poppy",
	"Aurora Sky", "Banjo Paterson", "Cool Change", "Dusty Trails", "Emerald Isle", "Flying Fox", "Green Light", "Hot Property", "Island Time", "Jolly Roger",
}

func (m futuresMarket) date(today time.Time) string {
	return today.AddDate(0, 0, m.days).Format("2006-01-02")
}

func (m futuresMarket) link(base string) string {
	return fmt.Sprintf("%s/v1/tab-info-service/racing/dates/futures/meetings/%s/%s/races/%s?fixedOdds=true&jurisdiction=NSW", base, m.typ,
		strings.ReplaceAll(url.PathEscape(m.category), "+", "%20"), strings.ReplaceAll(url.PathEscape(m.name), "+", "%20"))
}

// futures answers the futures list and a market's page, and false for any other path.
func (s *tabAPI) futures(escapedPath string, now time.Time) ([]byte, bool) {
	m := futuresPath.FindStringSubmatch(escapedPath)
	if m == nil {
		return nil, false
	}
	today := now.In(sydney)
	if m[1] == "" { // the list
		byCat := map[string][]any{}
		var cats []string
		kind := map[string]string{}
		for _, mk := range futuresMarkets {
			if _, ok := byCat[mk.category]; !ok {
				cats = append(cats, mk.category)
				kind[mk.category] = mk.typ
			}
			d := mk.date(today)
			byCat[mk.category] = append(byCat[mk.category], map[string]any{
				"raceName": mk.name, "raceNumber": 0, "raceStartTime": d + "T04:00:00.000Z", "meetingDate": d,
				"_links": map[string]any{"self": mk.link(s.base)},
			})
		}
		var meetings []any
		for _, c := range cats {
			meetings = append(meetings, map[string]any{"meetingName": c, "raceType": kind[c], "races": byCat[c]})
		}
		b, _ := json.Marshal(map[string]any{"meetings": meetings})
		return b, true
	}
	category, _ := url.PathUnescape(m[2])
	name, _ := url.PathUnescape(m[3])
	for _, mk := range futuresMarkets {
		if mk.typ == strings.ToUpper(m[1]) && mk.category == category && mk.name == name {
			b, _ := json.Marshal(mk.page(now))
			return b, true
		}
	}
	return nil, false
}

// page is a market's page: its field with the prices as the clock has them.
func (m futuresMarket) page(now time.Time) map[string]any {
	today := now.In(sydney)
	minute := now.Unix() / 60
	type horse struct {
		name        string
		win, opened float64
	}
	var field []horse
	for i := 0; i < m.field; i++ {
		name := futuresNames[(int(hash(m.name, "name", strconv.Itoa(i)))+i*7)%len(futuresNames)]
		// no two runners of a market share a name
		for dup := true; dup; {
			dup = false
			for _, h := range field {
				if h.name == name {
					name = name + " II"
					dup = true
				}
			}
		}
		opened := 3 + math.Pow(float64(i+1), 1.55)*1.4 + float64(hash(m.name, strconv.Itoa(i))%10)/10
		// a slow drift of a few percent, different for each runner, that the clock moves along
		drift := 1 + 0.04*math.Sin(float64(minute)/9+float64(hash(m.name, "drift", strconv.Itoa(i))%628)/100)
		field = append(field, horse{name: name, win: math.Round(opened*drift*10) / 10, opened: math.Round(opened*10) / 10})
	}
	sort.SliceStable(field, func(i, j int) bool { return field[i].win < field[j].win })
	runners := make([]any, 0, len(field)+1)
	for i, h := range field {
		prev := h.win
		if i%3 == 0 { // some have just moved
			prev = math.Round(h.win*1.03*10) / 10
		}
		change := 0.0
		if prev > 0 {
			change = math.Round((h.win-prev)/prev*1000) / 10
		}
		fo := map[string]any{"returnWin": h.win, "returnPlace": math.Round((1+(h.win-1)/4)*10) / 10, "returnWinOpen": h.opened, "isFavouriteWin": i == 0, "bettingStatus": "Open", "percentageChange": change}
		if i == len(field)-1 && m.allIn { // an All In market has a runner with no price
			fo = map[string]any{"returnWin": 0, "returnPlace": 0, "returnWinOpen": 0, "isFavouriteWin": false, "bettingStatus": "Open", "percentageChange": 0}
		}
		runners = append(runners, map[string]any{"runnerName": strings.ToUpper(h.name), "vacantBox": false, "fixedOdds": fo})
	}
	d := m.date(today)
	msg := ""
	if m.allIn {
		msg = "All in: stake refunded if the horse does not run."
	}
	return map[string]any{
		"raceName": m.name, "raceStatus": "Open", "meetingDate": d, "raceStartTime": d + "T04:00:00.000Z", "allIn": m.allIn, "message": msg,
		"numberOfFixedOddsPlaces": 4, "fixedOddsUpdateTime": now.UTC().Format("2006-01-02T15:04:05.000Z"), "runners": runners,
	}
}
