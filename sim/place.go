package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Place and exotic prices have no history at all, not even the four prices the win tote keeps: a crawl holds one price per runner (returnPlace,
// returnExact2) or per combination (a pool's approximates) as it was when the crawl asked. Several crawls of one day (SIM_DATA takes a list, see
// tote.go) are several snapshots, and replay puts the world's now between two of them: the price is worked out in a straight line from one
// snapshot to the next in time, so it drifts as a real price does. A price that is nothing (0, no pool or no runner) in either snapshot does not
// drift: the earlier one stands. Before the first snapshot its price stands, after the last the last.

// lerp is the price at now between two snapshots (a at ta, b at tb).
func lerp(a, b float64, ta, tb, now time.Time) float64 {
	if a <= 0 || b <= 0 || !tb.After(ta) || !now.After(ta) {
		return a
	}
	if !now.Before(tb) {
		return b
	}
	f := float64(now.Sub(ta)) / float64(tb.Sub(ta))
	v := a + (b-a)*f
	return float64(int(v*10+0.5)) / 10 // the API gives prices to one decimal place
}

// at returns the two snapshots to work between for a time: the last at or before now and the next one (the same one when there is no next, or
// when now is before the first).
func around[T any](snaps []T, now time.Time, when func(T) time.Time, shift time.Duration) (T, T, time.Time, time.Time) {
	i := sort.Search(len(snaps), func(i int) bool { return when(snaps[i]).Add(shift).After(now) }) // the first one after now
	prev, next := i-1, i
	if prev < 0 {
		prev = 0
	}
	if next >= len(snaps) {
		next = len(snaps) - 1
	}
	return snaps[prev], snaps[next], when(snaps[prev]).Add(shift), when(snaps[next]).Add(shift)
}

type placeSnap struct {
	at                time.Time
	pariPlace, exact2 float64
	fixedPlace        float64
}

// addPlace keeps what one saved race detail says of each runner's place prices.
func (s *tabAPI) addPlace(path string, body []byte, savedAt time.Time) {
	var d struct {
		Runners []struct {
			Number int `json:"runnerNumber"`
			Pari   struct {
				Place  float64 `json:"returnPlace"`
				Exact2 float64 `json:"returnExact2"`
				Status string  `json:"bettingStatus"`
			} `json:"parimutuel"`
			Fixed struct {
				Place float64 `json:"returnPlace"`
			} `json:"fixedOdds"`
		} `json:"runners"`
	}
	if savedAt.IsZero() || json.Unmarshal(body, &d) != nil {
		return
	}
	if s.place == nil {
		s.place = map[string]map[int][]placeSnap{}
	}
	if s.place[path] == nil {
		s.place[path] = map[int][]placeSnap{}
	}
	for _, r := range d.Runners {
		if strings.Contains(r.Pari.Status, "Scratched") {
			continue
		}
		list := s.place[path][r.Number]
		if n := len(list); n > 0 && list[n-1].at.Equal(savedAt) {
			continue
		}
		s.place[path][r.Number] = append(list, placeSnap{savedAt, r.Pari.Place, r.Pari.Exact2, r.Fixed.Place})
	}
}

// replayPlace sets each runner's place prices (tote place and exacta-in-the-detail, fixed place) to what they were at now.
func replayPlace(race map[string]any, now time.Time, snaps map[int][]placeSnap, shift time.Duration) {
	runners, _ := race["runners"].([]any)
	for _, x := range runners {
		r, _ := x.(map[string]any)
		n := 0
		_, _ = fmt.Sscan(fmt.Sprint(r["runnerNumber"]), &n) // a number that does not parse stays 0: no runner
		list := snaps[n]
		if len(list) == 0 {
			continue
		}
		a, b, ta, tb := around(list, now, func(p placeSnap) time.Time { return p.at }, shift)
		if p, _ := r["parimutuel"].(map[string]any); p != nil && !strings.Contains(fmt.Sprint(p["bettingStatus"]), "Scratched") {
			set(p, "returnPlace", a.pariPlace, b.pariPlace, ta, tb, now)
			set(p, "returnExact2", a.exact2, b.exact2, ta, tb, now)
		}
		if f, _ := r["fixedOdds"].(map[string]any); f != nil && !strings.Contains(fmt.Sprint(f["bettingStatus"]), "Scratched") {
			set(f, "returnPlace", a.fixedPlace, b.fixedPlace, ta, tb, now)
		}
	}
}

// set writes a price into a map only where the field already exists (the API leaves some out for a market), so replay adds no fields.
func set(m map[string]any, field string, a, b float64, ta, tb, now time.Time) {
	if _, ok := m[field]; ok {
		m[field] = lerp(a, b, ta, tb, now)
	}
}

type approxSnap struct {
	at     time.Time
	prices map[string]float64 // "1-2" -> the pool's approximate return for that combination
}

func comboKey(sel []int) string {
	parts := make([]string, len(sel))
	for i, n := range sel {
		parts[i] = fmt.Sprint(n)
	}
	return strings.Join(parts, "-")
}

// addApprox keeps one saved pool approximates answer ({"approximates":[{"selections":[1,2],"return":49.9},...]}).
func (s *tabAPI) addApprox(path string, body []byte, savedAt time.Time) {
	var d struct {
		Approximates []struct {
			Selections []int   `json:"selections"`
			Return     float64 `json:"return"`
		} `json:"approximates"`
	}
	if savedAt.IsZero() || json.Unmarshal(body, &d) != nil || len(d.Approximates) == 0 {
		return
	}
	snap := approxSnap{at: savedAt, prices: make(map[string]float64, len(d.Approximates))}
	for _, a := range d.Approximates {
		snap.prices[comboKey(a.Selections)] = a.Return
	}
	if s.approx == nil {
		s.approx = map[string][]approxSnap{}
	}
	if n := len(s.approx[path]); n > 0 && s.approx[path][n-1].at.Equal(savedAt) {
		return
	}
	s.approx[path] = append(s.approx[path], snap)
}

// replayApprox sets each combination's return in a pool's approximates to what it was at now.
func replayApprox(v map[string]any, now time.Time, snaps []approxSnap, shift time.Duration) {
	list, _ := v["approximates"].([]any)
	if len(list) == 0 || len(snaps) == 0 {
		return
	}
	a, b, ta, tb := around(snaps, now, func(p approxSnap) time.Time { return p.at }, shift)
	for _, x := range list {
		e, _ := x.(map[string]any)
		sel, _ := e["selections"].([]any)
		if e == nil || len(sel) == 0 {
			continue
		}
		ints := make([]int, len(sel))
		for i, n := range sel {
			_, _ = fmt.Sscan(fmt.Sprint(n), &ints[i])
		}
		k := comboKey(ints)
		pa, okA := a.prices[k]
		pb, okB := b.prices[k]
		if okA && okB {
			e["return"] = lerp(pa, pb, ta, tb, now)
		}
	}
}
