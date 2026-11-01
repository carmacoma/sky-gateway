package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// The tote's win price (parimutuel.returnWin) has no history in a race detail, only marketMovers: the last four prices with their times. A
// crawl is one snapshot, so alone it replays a runner's tote at four moments. Several crawls of the same day (SIM_DATA takes a comma-separated
// list of files) give more: every crawl's marketMovers and the price it saw when it asked are each a point on the runner's line, and replay
// puts back the latest point at or before the world's now. (2026-10-25: four crawls gave a median of 7 points per runner, 17 at most.)

// toteLine is one runner's tote win prices by time, in the recording's own time (the day shift is added when it is used).
type toteLine map[time.Time]float64

// toteOf is what a recorded race detail adds to the tote lines: for each runner the price at the moment the detail was saved and its marketMovers.
func toteOf(body []byte, savedAt time.Time) map[int]toteLine {
	if !bytesContains(body, `"marketMovers"`) {
		return nil
	}
	var d struct {
		Runners []struct {
			Number int `json:"runnerNumber"`
			Tote   struct {
				Win    float64 `json:"returnWin"`
				Status string  `json:"bettingStatus"`
				Movers []struct {
					Win float64   `json:"returnWin"`
					At  time.Time `json:"returnWinTime"`
				} `json:"marketMovers"`
			} `json:"parimutuel"`
		} `json:"runners"`
	}
	if json.Unmarshal(body, &d) != nil {
		return nil
	}
	out := map[int]toteLine{}
	for _, r := range d.Runners {
		if strings.Contains(r.Tote.Status, "Scratched") {
			continue
		}
		line := toteLine{}
		for _, m := range r.Tote.Movers {
			if m.Win > 0 && !m.At.IsZero() {
				line[m.At] = m.Win
			}
		}
		if r.Tote.Win > 0 && !savedAt.IsZero() {
			line[savedAt] = r.Tote.Win
		}
		if len(line) > 0 {
			out[r.Number] = line
		}
	}
	return out
}

func bytesContains(b []byte, s string) bool { return strings.Contains(string(b), s) }

// addTote merges what one saved race detail knows into the lines of its path.
func (s *tabAPI) addTote(path string, body []byte, savedAt time.Time) {
	lines := toteOf(body, savedAt)
	if lines == nil {
		return
	}
	if s.tote == nil {
		s.tote = map[string]map[int]toteLine{}
	}
	have := s.tote[path]
	if have == nil {
		have = map[int]toteLine{}
		s.tote[path] = have
	}
	for n, line := range lines {
		if have[n] == nil {
			have[n] = toteLine{}
		}
		for at, v := range line {
			have[n][at] = v
		}
	}
}

// replayTote puts each runner's tote win price back to what it was at now: the latest point at or before it, with the four latest points as the
// marketMovers (newest first). Before a runner's first known price its first price stands (the earliest price is the best guess for earlier,
// where the recorded price is the closing one); a runner with no line keeps the recorded price. The place and exacta prices are not replayed.
func replayTote(race map[string]any, now time.Time, lines map[int]toteLine, shift time.Duration) {
	runners, _ := race["runners"].([]any)
	for _, x := range runners {
		r, _ := x.(map[string]any)
		p, _ := r["parimutuel"].(map[string]any)
		if p == nil || strings.Contains(fmt.Sprint(p["bettingStatus"]), "Scratched") {
			continue
		}
		n := 0
		_, _ = fmt.Sscan(fmt.Sprint(r["runnerNumber"]), &n) // a number that does not parse stays 0: no runner
		line := lines[n]
		if len(line) == 0 {
			continue
		}
		var times, all []time.Time
		for at := range line {
			all = append(all, at)
			if !at.Add(shift).After(now) {
				times = append(times, at)
			}
		}
		if len(times) == 0 {
			sort.Slice(all, func(i, j int) bool { return all[i].Before(all[j]) })
			times = all[:1]
		}
		sort.Slice(times, func(i, j int) bool { return times[i].After(times[j]) })
		movers := make([]any, 0, 4)
		for _, at := range times {
			if len(movers) == 4 {
				break
			}
			movers = append(movers, map[string]any{"returnWin": line[at], "returnWinTime": at.Add(shift).UTC().Format("2006-01-02T15:04:05.000Z"), "specialDisplayIndicator": false})
		}
		p["returnWin"] = line[times[0]]
		p["marketMovers"] = movers
	}
}
