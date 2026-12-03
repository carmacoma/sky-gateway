package main

import (
	"fmt"
	"hash/fnv"
	"sort"
	"strconv"
	"strings"
	"time"
)

// What the real Data-DigiAPI does that the first fake did not (docs/DIGIAPI.md, from the crawls of 2026-10-26).

// toteID is the controlling tote id on server a; server b has its own (16).
const toteID = "18"

func hash(parts ...string) uint32 {
	h := fnv.New32a()
	h.Write([]byte(strings.Join(parts, "|")))
	return h.Sum32()
}

// twoLetter is how servers c and d write an overseas TrackState (the country): two letters where a and b have three (GBR, UK). Australian states and USA are the same.
var twoLetter = map[string]string{"GBR": "UK", "IRL": "IR", "FRA": "FR", "CAN": "CA", "TUR": "TR", "NZL": "NZ", "BRA": "BR", "URY": "UY", "JPN": "JP", "DEU": "DE"} // only the codes seen in the real answers

// serverVariant makes an answer the way server b, c or d gives it. All three give the same content as a with their own database record numbers (MeetingID,
// RaceID, RaceTabID, the runner Id, PoolId and divId never agree between the servers), their own controlling tote id (b 16, c 17, d the same 18 as a), and a DVT on the pools where
// a has none. c and d, the other site's pair, also fill in VenueName on the meetings and write an overseas TrackState as two letters; and c's channel schedule is
// empty for overseas meetings and otherwise wrong: every race has a neighbouring race's local start time (the real one, 2026-10-26: Newcastle R1 at 13:10 where the others say 13:50).
func serverVariant(srv, path string, rows []map[string]any) {
	ids := map[string]bool{"MeetingID": true, "RaceID": true, "RaceTabID": true, "Id": true, "PoolId": true, "divId": true}
	for _, row := range rows {
		for k, v := range row {
			switch {
			case ids[k]:
				row[k] = stableID(srv, fmt.Sprint(v))
			case strings.Contains(k, "ControllingToteId"):
				row[k] = map[string]string{"b": "16", "c": "17", "d": toteID}[srv]
			}
		}
		if path == "/racepools" {
			letter := map[string]string{"R": "R", "G": "G", "T": "H"}[fmt.Sprint(row["RacingType"])]
			row["DVT"] = "1S" + letter
		}
		if (srv == "c" || srv == "d") && path == "/meetings" {
			row["VenueName"] = strings.ToUpper(fmt.Sprint(row["TrackName"]))
			if two, ok := twoLetter[fmt.Sprint(row["TrackState"])]; ok {
				row["TrackState"] = two
			}
		}
	}
	if srv == "c" && path == "/races-schedule-by-channel" && len(rows) > 1 {
		shiftSchedule(rows)
	}
}

// shiftSchedule puts every race of a meeting's schedule on a neighbour's local start time, one way or the other by meeting: later (each race takes the next race's
// time, the last race is missing) or earlier (each takes the previous race's time, the first an invented time 40 minutes before its own).
func shiftSchedule(rows []map[string]any) {
	local := func(r map[string]any) string { return fmt.Sprint(r["ScheduleRaceStart"]) }
	times := make([]string, len(rows))
	for i, r := range rows {
		times[i] = local(r)
	}
	later := hash(fmt.Sprint(rows[0]["TrackCode"]), "shift")%2 == 0
	set := func(r map[string]any, t string) { r["ScheduleRaceStart"], r["LocalRaceTabStart"] = t, t }
	if later {
		for i := 0; i+1 < len(rows); i++ {
			set(rows[i], times[i+1])
		}
		rows[len(rows)-1] = nil // the last race is not listed
		return
	}
	for i := len(rows) - 1; i > 0; i-- {
		set(rows[i], times[i-1])
	}
	if t, err := time.Parse("2006-01-02T15:04:05.000Z", times[0]); err == nil {
		set(rows[0], t.Add(-40*time.Minute).Format("2006-01-02T15:04:05.000Z"))
	}
}

// startOf is a race's start as the real API writes it: UTC with a Z for some meetings, and Sydney local time with its +11:00 offset for others, in the same answer.
func startOf(m *digiMeeting, r tabRace) string {
	t, err := time.Parse(time.RFC3339, r.Start)
	if err != nil {
		return r.Start
	}
	if hash(m.Venue)%3 == 0 {
		return t.In(sydney).Format("2006-01-02T15:04:05-07:00")
	}
	return t.UTC().Format("2006-01-02T15:04:05Z")
}

// scratchedByEvent says whether a runner was scratched by a scripted event of the simulator (a scratching that came after the recording): the real API calls
// those `L` (late scratched), and the ones already in the recording `S`.
func (s *tabAPI) scratchedByEvent(m digiMeeting, race, runner int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.scratch[fmt.Sprintf("%s/%s/%d", m.Type, m.Venue, race)][runner]
	return ok
}

// places is how many places pay: three with eight or more starters, else two.
func places(det tabDetail) int {
	starters := 0
	for _, ru := range det.Runners {
		if !strings.Contains(ru.Fixed.Status, "Scratched") {
			starters++
		}
	}
	if starters >= 8 {
		return 3
	}
	return 2
}

// results are /raceresults: one row per place dividend (the win dividend on the first), not per finishing position (the finishing order is
// FinishingPosition on /racerunners). A race that has not run answers one row of nulls.
func (d *digiAPI) results(m digiMeeting, race tabRace, det tabDetail) []map[string]any {
	base := func() map[string]any {
		return map[string]any{"RaceID": stableID(m.Date, m.Venue, strconv.Itoa(race.Number)), "TrackID": stableID(m.Venue, "track"), "MeetingID": stableID(m.Date, m.Venue),
			"Date": isoDay(m.Date), "LocationCode": m.Sky, "RacingType": m.Racing, "TabState": "NSW", "DVT": dvt(m), "RaceNumber": race.Number}
	}
	if status(race.Status) != "Finished" {
		row := base()
		row["divline"], row["pos"], row["Runner"], row["Win"], row["Place"], row["Description"] = nil, nil, nil, nil, nil, ""
		return []map[string]any{row}
	}
	byNumber := map[int]tabRunner{}
	for _, ru := range det.Runners {
		byNumber[ru.Number] = ru
	}
	var rows []map[string]any
	for i, place := range det.Results {
		if i >= places(det) {
			break
		}
		for _, num := range place {
			ru := byNumber[num]
			row := base()
			row["divline"], row["pos"], row["Runner"], row["Win"], row["Place"], row["Description"] = len(rows)+1, i+1, num, cond(i == 0, ru.Fixed.Win, nil), ru.Fixed.Place, ""
			rows = append(rows, row)
		}
	}
	return rows
}

// exotics are /exoticresults: one row per dividend (win, the place dividends, quinella, exacta, trifecta, first four), Interim while the race is Interim and Final
// once it is Paying. An exotic nobody had the winning ticket for pays 0. Nothing before the race has run.
func (d *digiAPI) exotics(m digiMeeting, race tabRace, det tabDetail) []map[string]any {
	if status(race.Status) != "Finished" {
		return nil
	}
	byNumber := map[int]tabRunner{}
	for _, ru := range det.Runners {
		byNumber[ru.Number] = ru
	}
	var order []int // the finishing order, dead heats in the order given
	for _, place := range det.Results {
		order = append(order, place...)
	}
	var rows []map[string]any
	add := func(id, product, selection string, amount float64) {
		rows = append(rows, d.exoticRow(m, race, id, product, len(rows)+1, selection, amount))
	}
	if len(order) > 0 {
		add("2", "Win", strconv.Itoa(order[0]), byNumber[order[0]].Fixed.Win)
	}
	for i, place := range det.Results {
		if i >= places(det) {
			break
		}
		for _, num := range place {
			add("3", "Place", strconv.Itoa(num), byNumber[num].Fixed.Place)
		}
	}
	amount := func(product string) float64 {
		h := hash(m.Date, m.Venue, strconv.Itoa(race.Number), product)
		if h%11 == 0 {
			return 0 // no winning ticket
		}
		return float64(h%19000)/100 + 5
	}
	join := func(n int) string {
		var parts []string
		for _, num := range order[:n] {
			parts = append(parts, strconv.Itoa(num))
		}
		return strings.Join(parts, "-")
	}
	for _, e := range []struct {
		id, product string
		n           int
	}{{"4", "Quinella", 2}, {"5", "Exacta", 2}, {"6", "Trifecta", 3}, {"7", "FirstFour", 4}} {
		if len(order) >= e.n {
			add(e.id, e.product, join(e.n), amount(e.product))
		}
	}
	return rows
}

// skyHas says whether the channel schedule has a meeting: every Australian one, and about two in three of the others.
func skyHas(m digiMeeting) bool { return domestic[m.Location] || hash(m.Venue, "sky")%3 != 0 }

// schedule is /races-schedule-by-channel: one row per race of the meeting named by trackcode (it answers nothing without one, though the API's page calls it
// optional). Two of the three times are Sydney local time labelled with a Z; TabRaceStartTime is the real UTC start.
func (d *digiAPI) schedule(meetings []digiMeeting, q interface{ Get(string) string }) []map[string]any {
	code := q.Get("trackcode")
	if code == "" {
		return nil
	}
	var rows []map[string]any
	for _, m := range meetings {
		if !strings.EqualFold(m.Sky, code) || !skyHas(m) {
			continue
		}
		if strings.EqualFold(q.Get("server"), "c") && !domestic[m.Location] {
			continue // c's channel schedule is empty for overseas meetings (26 of 28 on 2026-10-26)
		}
		device := 1 + int(hash(m.Venue, "device")%12)
		frame := fmt.Sprintf("FS%d", device)
		if device < 10 {
			frame = fmt.Sprintf("FS %d", device)
		}
		for _, r := range m.Races {
			t, err := time.Parse(time.RFC3339, r.Start)
			if err != nil {
				continue
			}
			local := t.In(sydney).Format("2006-01-02T15:04:05.000") + "Z" // local time, labelled as UTC
			rows = append(rows, map[string]any{
				"RaceId": fmt.Sprintf("%s|%s|%s|%s|%d|%d|%s", m.Date, strings.ToUpper(q.Get("tabState")), m.Sky, m.Racing, r.Number, device, m.Bravo), "ChannelName": "SKY",
				"TrackName": titleCase(m.Name), "RaceNumber": r.Number, "ScheduleRaceStart": local, "TabRaceStartTime": t.UTC().Format("2006-01-02T15:04:05Z"), "LocalRaceTabStart": local,
				"RaceStatus": status(r.Status), "IsDivsOfficial": nil, "MarkedOfficial": nil, "PTP": nil, "Framestore": frame, "DeviceId": device, "HDDeviceId": device + 100,
				"JupiterID": 63, "RacingType": m.Racing, "State": strings.ToUpper(q.Get("tabState")), "TrackCode": m.Sky, "BravoCode": m.Bravo, "Tabonly": 0, "NoChannel": 0,
				"DVT": dvt(m), "ChannelId": 1, "TrackId": stableID(m.Venue, "track"), "DataSource": "WIFT",
			})
		}
	}
	return rows
}

// rundown is /rundown: every race, on any card, that starts within `before` and `after` minutes (20 and 20 unless asked) of now, finished ones included, in
// start order (seen 2026-10-26, asked at 17:19 with tabState VIC; answers empty for every card but VIC: Wangaratta, Queanbeyan, Newcastle and overseas rows together; TabState on each row is the card
// asked for). Its clock times follow the other DigiAPI answers: `RaceTabStart` and `updated` are Sydney local time labelled Z; `ReceivedStartTime` is the real UTC
// clock time, labelled Z for Australian and Japanese meetings and +11:00 (wrongly) for the rest, which also have no `SourceEventStatus`.
func (d *digiAPI) rundown(meetings []digiMeeting, q interface{ Get(string) string }) []map[string]any {
	window := func(name string) time.Duration {
		if n, err := strconv.Atoi(q.Get(name)); err == nil && n >= 0 {
			return time.Duration(n) * time.Minute
		}
		return 20 * time.Minute
	}
	before, after := window("before"), window("after")
	if !strings.EqualFold(q.Get("tabState"), "VIC") {
		return nil // the real one answered empty for NSW, QLD, SA, WA and TAS at 18:0x on 2026-10-26, and only VIC listed (every card's) races
	}
	now := d.tab.now()
	const local = "2006-01-02T15:04:05.000Z"
	type entry struct {
		at  time.Time
		row map[string]any
	}
	var found []entry
	for _, m := range meetings {
		oversea := !domestic[m.Location] && m.Location != "JPN"
		for _, r := range m.Races {
			t, err := time.Parse(time.RFC3339, r.Start)
			if err != nil || t.Before(now.Add(-before)) || t.After(now.Add(after)) {
				continue
			}
			received, source := t.UTC().Format("2006-01-02T15:04:05Z"), any(r.Status)
			if oversea {
				received, source = t.UTC().Format("2006-01-02T15:04:05")+"+11:00", nil
			}
			track, _ := strconv.Atoi(stableID(m.Venue, "track"))
			found = append(found, entry{t, map[string]any{
				"TrackID": track, "TrackName": titleCase(m.Name), "RacingType": m.Racing, "TrackState": m.Location, "LocationCode": m.Sky, "BravoCode": m.Bravo,
				"MeetingID": stableID(m.Date, m.Venue), "Date": isoDay(m.Date), "Auto": "", "LateTipster": "", "RaceID": stableID(m.Date, m.Venue, strconv.Itoa(r.Number)),
				"RaceNumber": r.Number, "ReceivedStartTime": received, "LateMail": 0, "NameAAP": strings.ToUpper(r.Name), "MeetingTabID": "", "TabState": strings.ToUpper(q.Get("tabState")),
				"DVT": dvt(m), "TrackConditions": m.Track, "Weather": m.Weather, "Events": "", "RaceTabName": strings.ToUpper(r.Name), "Distance": r.Distance,
				"RaceTabStart": t.In(sydney).Format(local), "EventStatus": status(r.Status), "SourceEventStatus": source, "updated": now.In(sydney).Format(local),
			}})
		}
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].at.Before(found[j].at) })
	rows := make([]map[string]any, len(found))
	for i, e := range found {
		rows[i] = e.row
	}
	return rows
}
