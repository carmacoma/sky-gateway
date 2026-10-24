package main

import (
	"hash/fnv"
	"math/rand"
	"net/http"
	"strings"
)

// tipsFeedAPI stands in for Sky's tips feed (/ott-tips). The real one is a list of messages whose bodies are rows: one row per tipster, race and
// place, with the runner number; a pick that has been scratched is dropped, which leaves a gap in the places. Its racing type is R, T (harness; TAB says H) or G. This one makes its tips from the
// day's racing in the TAB fake (tabAPI.card), so a runner scratched in TAB (a scratch event, or one the recording already has) goes missing from
// the tips that picked it, as it does in the real feed. The tips are the same every time for the same racing: they are drawn from the tipster,
// the day, the venue and the race.
//
// What it copies from the real feed, as seen on 2026-10-23 and 24: the field names and types; BravoCode is TAB's venue code and SkyTrackCode can
// be another (KGR and KEG); Date is a day at midnight UTC; Late is always 0; a Special pick comes as two rows (Special 0 and Special 1) for the
// same place and runner; a single-name tipster is a brand, not a person. The tipsters here are made up.
type tipsterDef struct{ Name, Kind string }

var simTipsters = []tipsterDef{
	{"Sim Calla", "RaceCallers"},
	{"Sim Callb", "RaceCallers"},
	{"Sim Forma", "Form Expert"},
	{"Sim Formb", "Form Expert"},
	{"Sim Brand", "Form Expert"},
}

// skyCodes are venues whose Sky track code is not TAB's, as in the real feed.
var skyCodes = map[string]string{"KGR": "KEG", "BAL": "BAR"}

var domestic = map[string]bool{"NSW": true, "VIC": true, "QLD": true, "SA": true, "WA": true, "TAS": true, "ACT": true, "NT": true}

type tipRow struct {
	TrackName    string `json:"TrackName"`
	RacingType   string `json:"RacingType"`
	SkyTrackCode string `json:"SkyTrackCode"`
	BravoCode    string `json:"BravoCode"`
	Date         string `json:"Date"`
	RaceNumber   int    `json:"RaceNumber"`
	Place        int    `json:"Place"`
	RunnerNumber int    `json:"RunnerNumber"`
	Special      int    `json:"Special"`
	Late         int    `json:"Late"`
	Tipster      string `json:"Tipster"`
	TipsType     string `json:"TipsType"`
}

type tipMessage struct {
	Action string   `json:"Action"`
	Type   string   `json:"Type"`
	Body   []tipRow `json:"Body"`
}

type tipsFeedAPI struct {
	tab         *tabAPI
	maxMeetings int // how many domestic meetings have tips (0: all)
}

func newTipsFeed(tab *tabAPI, maxMeetings int) *tipsFeedAPI {
	return &tipsFeedAPI{tab: tab, maxMeetings: maxMeetings}
}

func (f *tipsFeedAPI) Name() string          { return "tipsfeed" }
func (f *tipsFeedAPI) Match(p string) bool   { return p == "/ott-tips" }
func (f *tipsFeedAPI) Handler() http.Handler { return http.HandlerFunc(f.serve) }
func (f *tipsFeedAPI) Empty() string         { return `[{"Action":"Insert","Type":"Tips","Body":[]}]` }
func (f *tipsFeedAPI) Reset()                {}
func (f *tipsFeedAPI) Apply(e Event) error   { return &unsupported{api: "tipsfeed", kind: e.Kind} }
func (f *tipsFeedAPI) Info() map[string]any {
	c := f.tab.card()
	rows := 0
	for _, m := range f.rows(c) {
		rows += len(m)
	}
	return map[string]any{"built": true, "day": c.Date, "tipsters": len(simTipsters), "rows": rows}
}

func (f *tipsFeedAPI) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET"})
		return
	}
	c := f.tab.card()
	if c.Date == "" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(f.Empty()))
		return
	}
	var body []tipRow
	for _, rows := range f.rows(c) {
		body = append(body, rows...)
	}
	writeJSON(w, http.StatusOK, []tipMessage{{Action: "Insert", Type: "Tips", Body: body}})
}

// rows makes the day's tip rows, one list per tipster and race.
func (f *tipsFeedAPI) rows(c card) [][]tipRow {
	var out [][]tipRow
	used := 0
	for _, m := range c.Meetings {
		if !domestic[m.Location] {
			continue
		}
		if f.maxMeetings > 0 && used >= f.maxMeetings {
			break
		}
		used++
		racing := m.Type
		if racing == "H" {
			racing = "T" // TAB calls harness H; the feed calls it T
		}
		sky := skyCodes[m.Venue]
		if sky == "" {
			sky = m.Venue
		}
		for _, race := range m.Races {
			for _, t := range simTipsters {
				var rows []tipRow
				h := fnv.New64a()
				h.Write([]byte(t.Name + "|" + c.Date + "|" + m.Venue + "|" + string(rune('0'+race.Number%10)) + string(rune('0'+race.Number/10))))
				rng := rand.New(rand.NewSource(int64(h.Sum64())))
				n := len(race.Runners)
				if n > 4 {
					n = 4
				}
				for place, idx := range rng.Perm(len(race.Runners))[:n] {
					runner := race.Runners[idx]
					special := rng.Intn(12) == 0
					if race.Scratched[runner] {
						continue // the feed drops a scratched pick and leaves the gap
					}
					row := tipRow{TrackName: titleCase(m.Name), RacingType: racing, SkyTrackCode: sky, BravoCode: m.Venue, Date: c.Date + "T00:00:00.000Z", RaceNumber: race.Number, Place: place + 1, RunnerNumber: runner, Tipster: t.Name, TipsType: t.Kind}
					rows = append(rows, row)
					if special {
						row.Special = 1
						rows = append(rows, row)
					}
				}
				if len(rows) > 0 {
					out = append(out, rows)
				}
			}
		}
	}
	return out
}

func titleCase(s string) string {
	words := strings.Fields(strings.ToLower(s))
	for i, w := range words {
		words[i] = strings.ToUpper(w[:1]) + w[1:]
	}
	return strings.Join(words, " ")
}
