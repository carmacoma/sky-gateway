package main

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// digiAPI stands in for Sky's Data-DigiAPI (meetings, races, race details, runners, tips, results, pools). Its answers are made from the TAB fake's
// day (the same answers the gateway would get, with the replay, the clock and the scratchings in them), so a race that is open, closed or paying
// in TAB is the same here, and a runner scratched in TAB is scratched here and missing from the tips.
//
// The field names, the wrapper keys (Meetings, Races, Tips, Runners, Resultdivs, Exoticdivs, Racepools, Racedetails) and the codes come from a probe of
// the real API on 2026-10-24 (docs/data-sources.md): LocationCode is Sky's track code (what the API takes as locationCode; KEG for Kembla Grange),
// BravoCode is TAB's venue code (KGR). What the probe did not show is guessed, and marked as such below. Rundown, race schedule and TAB odds market
// order answered empty in the probe and answer empty here.
//
// What it does not copy: the probe saw one race of one meeting, so the dividends, pools and ratings are made up from the TAB data (a runner's fixed
// win price becomes its win dividend), not real. A Special pick is one row with Special 1, not two rows as in the tips feed (the probe had none).
type digiAPI struct{ tab *tabAPI }

func newDigiAPI(tab *tabAPI) *digiAPI { return &digiAPI{tab: tab} }

var digiPaths = map[string]string{
	"/meetings": "Meetings", "/races": "Races", "/racedetails": "Racedetails", "/racerunners": "Runners", "/racetips": "Tips",
	"/raceresults": "Resultdivs", "/exoticresults": "Exoticdivs", "/racepools": "Racepools",
	"/rundown": "Rundown", "/getliverundown": "LiveRundown", "/races-schedule-by-channel": "RaceSchedule", "/tab-odd-runners-market-order": "TABOddRunnersMarketOrder",
}

func (d *digiAPI) Name() string { return "digiapi" }
func (d *digiAPI) Match(p string) bool {
	_, ok := digiPaths[p]
	return ok || silkFile.MatchString(p) // Sky's silks host stands on the same port, at its own paths (silks.go)
}
func (d *digiAPI) Handler() http.Handler { return http.HandlerFunc(d.serve) }
func (d *digiAPI) Empty() string         { return `{}` }
func (d *digiAPI) Reset()                {}
func (d *digiAPI) Apply(e Event) error   { return &unsupported{api: "digiapi", kind: e.Kind} }
func (d *digiAPI) Info() map[string]any {
	c := d.tab.card()
	return map[string]any{"built": true, "day": c.Date, "meetings": len(c.Meetings)}
}

// What the TAB fake's answers hold that this needs.
type tabMeeting struct {
	Name     string    `json:"meetingName"`
	Location string    `json:"location"`
	Type     string    `json:"raceType"`
	Venue    string    `json:"venueMnemonic"`
	Date     string    `json:"meetingDate"`
	Weather  string    `json:"weatherCondition"`
	Track    string    `json:"trackCondition"`
	Races    []tabRace `json:"races"`
}
type tabRace struct {
	Number   int     `json:"raceNumber"`
	Name     string  `json:"raceName"`
	Start    string  `json:"raceStartTime"`
	Status   string  `json:"raceStatus"`
	Distance int     `json:"raceDistance"`
	Class    string  `json:"raceClassConditions"`
	Channel  string  `json:"broadcastChannel"`
	Results  [][]int `json:"results"`
}
type tabRunner struct {
	Number  int     `json:"runnerNumber"`
	Name    string  `json:"runnerName"`
	Barrier int     `json:"barrierNumber"`
	Rider   string  `json:"riderDriverName"`
	Trainer string  `json:"trainerName"`
	Weight  float64 `json:"handicapWeight"`
	Last5   string  `json:"last5Starts"`
	Early   int     `json:"earlySpeedRating"`
	Fixed   struct {
		Win    float64 `json:"returnWin"`
		Place  float64 `json:"returnPlace"`
		Status string  `json:"bettingStatus"`
	} `json:"fixedOdds"`
}
type tabDetail struct {
	tabRace
	Runners []tabRunner `json:"runners"`
	Fake    bool        `json:"_fake"` // a race the simulator made up because the recording lacks it: the real API has no race details or pools for such a race
}

// view is one meeting with the codes the DigiAPI gives it.
type digiMeeting struct {
	tabMeeting
	Sky, Bravo, Racing, Date string
}

func (d *digiAPI) meetings() (date string, out []digiMeeting) {
	c := d.tab.card()
	if c.Date == "" {
		return "", nil
	}
	body, code := d.tab.respond("/v1/tab-info-service/racing/dates/"+c.Date+"/meetings", "jurisdiction=NSW")
	if code != http.StatusOK {
		return c.Date, nil
	}
	var list struct {
		Meetings []tabMeeting `json:"meetings"`
	}
	if json.Unmarshal(body, &list) != nil {
		return c.Date, nil
	}
	for _, m := range list.Meetings {
		if m.Venue == "" || m.Type == "" {
			continue
		}
		dm := digiMeeting{tabMeeting: m, Bravo: m.Venue, Sky: m.Venue, Racing: m.Type, Date: c.Date}
		if a := skyCodes[m.Venue]; a != "" {
			dm.Sky = a
		}
		if m.Type == "H" {
			dm.Racing = "T" // the same type letter as the tips feed
		}
		out = append(out, dm)
	}
	return c.Date, out
}

func (d *digiAPI) detail(m digiMeeting, race int) (tabDetail, bool) {
	body, code := d.tab.respond(fmt.Sprintf("/v1/tab-info-service/racing/dates/%s/meetings/%s/%s/races/%d", m.Date, m.Type, m.Venue, race), "jurisdiction=NSW")
	var det tabDetail
	if code != http.StatusOK || json.Unmarshal(body, &det) != nil {
		return det, false
	}
	return det, true
}

func stableID(parts ...string) string {
	h := fnv.New32a()
	h.Write([]byte(strings.Join(parts, "|")))
	return strconv.Itoa(100000 + int(h.Sum32()%900000))
}

func isoDay(date string) string { return date + "T00:00:00.000Z" }

// start is a race's start time the way the DigiAPI writes it (no milliseconds).
func start(s string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return s
	}
	return t.UTC().Format("2006-01-02T15:04:05Z")
}

// status is Sky's word for a TAB race status: NotRun, Running (betting closed, the race on), Finished (the result is in, its dividends interim or final).
func status(s string) string {
	switch s {
	case "Normal":
		return "NotRun"
	case "Closed":
		return "Running"
	case "Interim", "Paying":
		return "Finished"
	}
	return s
}

// bettingCode is a meeting's DisplayBettingCode: a letter of its own and the racing type (R, G, or H for harness), as the real API has it (2026-10-26: "HG", "OH").
func bettingCode(m digiMeeting) string {
	suffix := map[string]string{"G": "G", "H": "H"}[m.Type]
	if suffix == "" {
		suffix = "R"
	}
	return string(rune('A'+hash(m.Venue, "dvt")%26)) + suffix
}

// dvt is the DVT on a meeting and every row under it: "1" and the betting code, and null for an overseas greyhound meeting.
func dvt(m digiMeeting) any {
	if m.Racing == "G" && !domestic[m.Location] {
		return nil
	}
	return "1" + bettingCode(m)
}

// meetingStatus is Open until every race has finished, then Closed; an overseas greyhound meeting has none.
func meetingStatus(m digiMeeting) any {
	if m.Racing == "G" && !domestic[m.Location] {
		return nil
	}
	for _, r := range m.Races {
		if status(r.Status) != "Finished" {
			return "Open"
		}
	}
	return "Closed"
}

// sportCode is the real SportCodeId by racing type (R, G, T): 10, 21 and 20.
func sportCode(racing string) string {
	return map[string]string{"R": "10", "G": "21", "T": "20"}[racing]
}

// required are the query parameters each endpoint needs, as the real API's Swagger page lists them (and a missing one is a 400 that names it). The real
// API is case-sensitive about nothing we ask: `server` is a database server (a and b at one site, c and d at the other; here a and b answer, with the
// same content and their own record numbers), `tabState` whose card it is, `trackState` the track's own state.
var required = map[string][]string{
	"/meetings":                     {"date", "tabState", "server"},
	"/races":                        {"date", "tabState", "locationCode", "server"},
	"/racedetails":                  {"date", "tabState", "trackState", "locationCode", "racingType", "raceNumber", "server"},
	"/racepools":                    {"date", "tabState", "trackState", "locationCode", "racingType", "raceNumber", "server"},
	"/racerunners":                  {"date", "tabState", "locationCode", "racingType", "raceNumber", "server"},
	"/racetips":                     {"date", "tabState", "locationCode", "raceNumber", "server"},
	"/raceresults":                  {"date", "tabState", "locationCode", "raceNumber", "server"},
	"/exoticresults":                {"date", "tabState", "locationCode", "raceNumber", "server"},
	"/rundown":                      {"date", "tabState", "server"},
	"/races-schedule-by-channel":    {"date", "channelName", "tabState", "jupiterId", "server"},
	"/getliverundown":               {"date", "jupiterId"},
	"/tab-odd-runners-market-order": {"date", "locationCode", "raceType", "raceNumber", "tabState"},
}

func (d *digiAPI) serve(w http.ResponseWriter, r *http.Request) {
	if silkFile.MatchString(r.URL.Path) {
		serveSilk(w, r)
		return
	}
	key := digiPaths[r.URL.Path]
	q := r.URL.Query()
	srv := strings.ToLower(q.Get("server"))
	wrap := func(rows []map[string]any) {
		if rows == nil {
			rows = []map[string]any{}
		}
		if srv == "b" || srv == "c" || srv == "d" {
			serverVariant(srv, r.URL.Path, rows)
			if srv == "c" && r.URL.Path == "/races-schedule-by-channel" && len(rows) > 0 && rows[len(rows)-1] == nil {
				rows = rows[:len(rows)-1] // shiftSchedule marked the race it dropped
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{key: rows})
	}
	for _, n := range required[r.URL.Path] {
		if q.Get(n) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid " + n + ". It must be a non-empty string."})
			return
		}
	}
	if srv != "" && (len(srv) != 1 || srv[0] < 'a' || srv[0] > 'd') {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid server. Allowed values: a, b, c, d."})
		return
	}
	date, meetings := d.meetings()
	if r.URL.Path == "/getliverundown" { // a bare list, and empty in every real answer so far
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	if q.Get("date") != date {
		wrap(nil) // no racing that day
		return
	}
	now := d.tab.now().UTC().Format("2006-01-02T15:04:05.000Z")
	switch r.URL.Path {
	case "/meetings":
		var rows []map[string]any
		for _, m := range meetings {
			rows = append(rows, d.meetingRow(m, now))
		}
		wrap(rows)
		return
	case "/rundown":
		wrap(d.rundown(meetings, q))
		return
	case "/races-schedule-by-channel":
		wrap(d.schedule(meetings, q))
		return
	case "/tab-odd-runners-market-order":
		wrap(nil) // not seen to answer with anything
		return
	}
	var m *digiMeeting
	for i := range meetings {
		if strings.EqualFold(meetings[i].Sky, q.Get("locationCode")) {
			m = &meetings[i]
			break
		}
	}
	if m == nil {
		wrap(nil)
		return
	}
	if r.URL.Path == "/races" {
		var rows []map[string]any
		for _, race := range m.Races {
			rows = append(rows, d.raceRow(*m, race, now))
		}
		wrap(rows)
		return
	}
	n, err := strconv.Atoi(q.Get("raceNumber"))
	det, ok := d.detail(*m, n)
	if err != nil || !ok {
		wrap(nil)
		return
	}
	var race tabRace
	for _, r := range m.Races {
		if r.Number == n {
			race = r
		}
	}
	if race.Number == 0 {
		race = det.tabRace
	}
	race.Status, race.Results = det.Status, det.Results // the detail is as fresh as the list
	finished := status(race.Status) == "Finished"
	switch r.URL.Path {
	case "/racedetails":
		if det.Fake {
			wrap(nil) // the real API has details and pools only for the races TAB carries (all the Australian ones, a few overseas)
			return
		}
		row := d.raceRow(*m, race, now)
		delete(row, "ClassConditions") // the real race details do not have these two, the race list does
		delete(row, "RaceStatus")
		for k, v := range toteFlags() {
			row[k] = v
		}
		// In the details the official-dividend fields are numbers and a time, not the status word: the dividends are interim until the race is Paying.
		row["IsDivsOfficial"], row["MarkedOfficial"], row["PTP"] = 0, nil, 0
		if finished {
			row["MarkedOfficial"], row["PTP"] = row["resultedTime"], 1
			if race.Status == "Paying" {
				row["IsDivsOfficial"] = 1
			}
		}
		wrap([]map[string]any{row})
	case "/racepools":
		if det.Fake {
			wrap(nil)
			return
		}
		pool := func(seed string) float64 {
			h, _ := strconv.Atoi(stableID(m.Venue, strconv.Itoa(n), seed))
			return float64(h%90000) + 5000.25
		}
		var resulted any
		if finished {
			resulted = d.raceRow(*m, race, now)["resultedTime"]
		}
		row := map[string]any{
			"TabState": "NSW", "TrackId": stableID(m.Venue, "track"), "TrackName": titleCase(m.Name), "RacingType": m.Racing, "TrackState": m.Location, "LocationCode": m.Sky,
			"BravoCode": m.Bravo, "MeetingID": stableID(m.Date, m.Venue), "Date": isoDay(m.Date), "Auto": "", "LateTipster": "", "RaceID": stableID(m.Date, m.Venue, strconv.Itoa(n)),
			"RaceNumber": n, "Start": startOf(m, race), "LateMail": 0, "NameAAP": strings.ToUpper(race.Name), "updated": now, "UniqueEventId": stableID(m.Venue, strconv.Itoa(n), "evt"),
			"RaceStatus": status(race.Status), "Distance": race.Distance, "resultedTime": resulted, "DVT": nil,
		}
		closed := map[bool]string{true: "Open", false: "Closed"}[status(race.Status) == "NotRun"]
		for _, j := range []string{"Nsw", "Vic", "Qld"} { // the three totes, as in the probe; Quaddie only for NSW
			row["WinPool"+j], row["WinPoolStatus"+j] = pool("w"+j), closed
			row["PlacePool"+j], row["Quinella"+j], row["Trifecta"+j], row["Exacta"+j] = pool("p"+j), pool("q"+j), pool("t"+j), pool("e"+j)
			for _, p := range []string{"Win", "Place", "Quinella", "Trifecta", "Exacta", "Quaddie"} {
				row[p+"NationalPool"+j], row[p+"ControllingToteId"+j] = "True", toteID
			}
		}
		row["QuaddieNsw"] = nil
		wrap([]map[string]any{row})
	case "/racerunners":
		var rows []map[string]any
		pos := map[int]int{}
		for i, place := range det.Results {
			for _, r := range place {
				pos[r] = i + 1
			}
		}
		for _, ru := range det.Runners {
			var finishing any // null before the race, 0 for a runner that did not finish, the position for one that did
			if finished {
				finishing = pos[ru.Number]
			}
			rows = append(rows, d.runnerRow(*m, race, ru, finishing, d.tab.scratchedByEvent(*m, n, ru.Number)))
		}
		wrap(rows)
	case "/racetips":
		// The real /racetips holds only the form experts' tips, and only for Australian greyhound and thoroughbred races (no harness, nothing overseas).
		if m.Racing == "T" || !domestic[m.Location] {
			wrap(nil)
			return
		}
		byNumber := map[int]tabRunner{}
		for _, ru := range det.Runners {
			byNumber[ru.Number] = ru
		}
		scratched := map[int]bool{}
		for _, ru := range det.Runners {
			if strings.Contains(ru.Fixed.Status, "Scratched") {
				scratched[ru.Number] = true
			}
		}
		for _, s := range race.scratchedOf(d.tab, *m) {
			scratched[s] = true
		}
		cr := cardRace{Number: n, Scratched: scratched}
		for _, ru := range det.Runners {
			cr.Runners = append(cr.Runners, ru.Number)
		}
		var rows []map[string]any
		for _, p := range picks(date, cardMeeting{Type: m.Type, Venue: m.Venue}, cr) {
			if p.Tipster.Kind != "Form Expert" {
				continue
			}
			ru := byNumber[p.Runner]
			rows = append(rows, map[string]any{
				"SRCStatus": "R", "TabState": "NSW", "FOWin": ru.Fixed.Win, "TrackID": stableID(m.Venue, "track"), "TrackName": titleCase(m.Name),
				"RacingType": m.Racing, "LocationCode": m.Sky, "Date": isoDay(date), "MeetingID": stableID(date, m.Venue), "RaceID": stableID(date, m.Venue, strconv.Itoa(n)),
				"RaceNumber": n, "Place": p.Place, "RunnerNumber": p.Runner, "Special": map[bool]int{true: 1, false: 0}[p.Special], "Late": 0,
				"TipsterID": strconv.Itoa(100 + simTipsterIndex(p.Tipster.Name)), "Tipster": p.Tipster.Name, "Source": "", "updated": "",
				"TabName": ru.Name, "TipsterType": p.Tipster.Kind, "BravoCode": m.Bravo,
			})
		}
		wrap(rows)
	case "/raceresults":
		wrap(d.results(*m, race, det))
	case "/exoticresults":
		wrap(d.exotics(*m, race, det))
	}
}

func cond(c bool, a, b any) any {
	if c {
		return a
	}
	return b
}

func simTipsterIndex(name string) int {
	for i, t := range simTipsters {
		if t.Name == name {
			return i
		}
	}
	return 0
}

// scratchedOf are the runners the meetings list scratches in this race (the detail may not be flagged yet).
func (r tabRace) scratchedOf(tab *tabAPI, m digiMeeting) []int {
	for _, cm := range tab.card().Meetings {
		if cm.Venue == m.Venue && cm.Type == m.Type {
			for _, cr := range cm.Races {
				if cr.Number == r.Number {
					var out []int
					for n := range cr.Scratched {
						out = append(out, n)
					}
					return out
				}
			}
		}
	}
	return nil
}

func (d *digiAPI) meetingRow(m digiMeeting, now string) map[string]any {
	return map[string]any{
		"VenueName": nil, "TrackName": titleCase(m.Name), "RacingType": m.Racing, "TrackState": m.Location, "SkyTrackCode": m.Sky, "Abbrev": titleCase(m.Name),
		"MeetingID": stableID(m.Date, m.Venue), "TrackID": stableID(m.Venue, "track"), "Date": isoDay(m.Date), "StatCode": "", "Weather": m.Weather, "TrackConditions": m.Track,
		"Auto": "", "LateTipster": "", "rail": "", "MeetingTabId": "", "TabState": "NSW", "DVT": dvt(m), "TabName": strings.ToUpper(m.Name),
		"TabTrackConditions": nil, "TabWeather": nil, "Events": "", "LocationCode": m.Sky, "DisplayBettingCode": bettingCode(m), "MeetingStatus": meetingStatus(m), "updated": now,
		"UniqueMeetingId": stableID(m.Date, m.Venue, "uid"), "BravoCode": m.Bravo, "MeetingCategory": "Professional", "SportCodeId": sportCode(m.Racing), "VenueMnemonic": m.Venue,
	}
}

func (d *digiAPI) raceRow(m digiMeeting, r tabRace, now string) map[string]any {
	st := status(r.Status)
	var resulted any
	if st == "Finished" {
		if t, err := time.Parse(time.RFC3339, r.Start); err == nil {
			resulted = t.Add(4 * time.Minute).UTC().Format("2006-01-02T15:04:05Z")
		}
	}
	return map[string]any{
		"TrackID": stableID(m.Venue, "track"), "TrackName": titleCase(m.Name), "RacingType": m.Racing, "TrackState": m.Location, "LocationCode": m.Sky, "BravoCode": m.Bravo,
		"MeetingID": stableID(m.Date, m.Venue), "Date": isoDay(m.Date), "Auto": "", "LateTipster": "", "RaceID": stableID(m.Date, m.Venue, strconv.Itoa(r.Number)),
		"RaceNumber": r.Number, "LateMail": 0, "NameAAP": strings.ToUpper(r.Name), "MeetingTabID": "", "TabState": "NSW", "DVT": dvt(m), "TrackConditions": m.Track,
		"Weather": m.Weather, "Events": "", "RaceTabID": stableID(m.Date, m.Venue, strconv.Itoa(r.Number)), "RaceTabName": strings.ToUpper(r.Name), "Distance": r.Distance,
		"Start": startOf(&m, r), "RaceTabStart": startOf(&m, r), "IsDivsOfficial": st, "MarkedOfficial": st, "PTP": st, "CloseSell": st, "EventStatus": st, "updated": now,
		"resultedTime": resulted, "DeviceId": 1, "HDDeviceId": 101, "JupiterID": 63, "FrameStore": "FS 1HD", "RaceStatus": st, "ClassConditions": r.Class,
	}
}

func (d *digiAPI) runnerRow(m digiMeeting, r tabRace, ru tabRunner, finishing any, lateScratched bool) map[string]any {
	srcStatus := "R" // R running, S scratched (what the recording already had), L late scratched (a scratching that came after it)
	if strings.Contains(ru.Fixed.Status, "Scratched") {
		srcStatus = "S"
	}
	if lateScratched {
		srcStatus = "L"
	}
	row := map[string]any{
		"TrackName": titleCase(m.Name), "RacingType": m.Racing, "TrackState": m.Location, "LocationCode": m.Sky, "Date": isoDay(m.Date), "RaceNumber": r.Number,
		"NameAAP": strings.ToUpper(r.Name), "Distance": r.Distance, "DVT": dvt(m), "Id": stableID(m.Date, m.Venue, strconv.Itoa(r.Number), strconv.Itoa(ru.Number)),
		"FinishingPosition": finishing, "HorseNumber": ru.Number, "TabName": ru.Name, "Rating": 100, "TabState": "NSW", "Rider": strings.ToUpper(ru.Rider),
		"Weight": strconv.FormatFloat(ru.Weight, 'f', -1, 64), "SRCStatus": srcStatus, "Barrier": ru.Barrier, "Rating2": 100, "Color": "", "Last5Start": nil, "SilkColor": silkColor(m, r, ru),
		"TrainerName": strings.ToUpper(ru.Trainer), "FOWin": ru.Fixed.Win, "FOPlace": ru.Fixed.Place, "VICWin": ru.Fixed.Win, "VICPlace": ru.Fixed.Place, "NSWWin": ru.Fixed.Win,
		"NSWPlace": ru.Fixed.Place, "QLDWin": ru.Fixed.Win, "QLDPlace": ru.Fixed.Place, "Fluctuations": "", "HasFixedOdds": 1, "FO": "S-TAB", "DFSRating": 100, "SKYRating": 100,
		"Last20Starts": ru.Last5, "Last5Starts": ru.Last5, "EarlySpeedRating": ru.Early, "EarlySpeed": "F", "WetPredictor": 100,
	}
	for k, v := range toteFlags() {
		row[k] = v
	}
	if srcStatus != "R" { // a scratched runner keeps its rating and its fixed prices (stale) but has no tote price
		for _, k := range []string{"NSWWin", "NSWPlace", "VICWin", "VICPlace", "QLDWin", "QLDPlace"} {
			row[k] = 0
		}
	}
	return row
}

// toteFlags are the national tote fields race details and runners carry for each state's tote.
func toteFlags() map[string]any {
	out := map[string]any{}
	for _, j := range []string{"VIC", "NSW", "QLD"} {
		out["NationalToteRace"+j], out["ControllingToteId"+j] = "True", toteID
	}
	return out
}

func (d *digiAPI) exoticRow(m digiMeeting, r tabRace, productID, product string, line int, selection string, amount float64) map[string]any {
	return map[string]any{
		"TrackID": stableID(m.Venue, "track"), "MeetingID": stableID(m.Date, m.Venue), "Date": isoDay(m.Date), "LocationCode": m.Sky, "RacingType": m.Racing, "TabState": "NSW",
		"DVT": dvt(m), "RaceNumber": r.Number, "WageringProductCodeId": productID, "WageringProduct": product,
		"divId": stableID(m.Date, m.Venue, strconv.Itoa(r.Number), product, selection), "PoolId": stableID(m.Date, m.Venue, strconv.Itoa(r.Number), product),
		"DividendNumber": line, "DividendStatus": map[bool]string{true: "Interim", false: "Final"}[r.Status == "Interim"], "SelectionsString": selection, "Amount": amount,
	}
}
