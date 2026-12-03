package main

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math/rand"
	"net/http"
	"regexp"
	"strings"
)

// The race form: the graphics server's mounting yard cards ask for a whole field's form at .../races/N/form (the race detail gives only the
// per-runner links, .../form/<runner number>; the server drops the number, see raceFormURL in server/form.go). The 2026-10-25 crawls recorded the
// real answers (521 races, every field with its runners): {"form":[{"runnerNumber","runnerName","last20Starts","handicapWeight","daysSinceLastRun",
// "formComment","runnerStarts":{"startSummaries":{"overall","track","distance","firstUp","secondUp","trackDistance",...}},...}]}, so a recorded race
// replays as it was. This builds the same shape, with the fields the displays and parseForm use, for a race the recording lacks (a made-up race), the
// same every time and marked _fake.

var raceFormPath = regexp.MustCompile(`^(.*/meetings/[A-Za-z]/[^/]+/races/[^/]+)/form$`)

type startSummary struct {
	Starts   int `json:"numberOfStarts"`
	Wins     int `json:"numberOfWins"`
	Placings int `json:"numberOfPlacings"`
}

// raceForm answers a whole field's form path from the race's detail, or says it is not one.
func (s *tabAPI) raceForm(path string) ([]byte, bool) {
	m := raceFormPath.FindStringSubmatch(path)
	if m == nil || !s.generate {
		return nil, false
	}
	detail, code := s.respond(m[1], "jurisdiction=NSW")
	if code != http.StatusOK {
		return nil, false
	}
	var d struct {
		Runners []struct {
			Number int `json:"runnerNumber"`
		} `json:"runners"`
	}
	if json.Unmarshal(detail, &d) != nil || len(d.Runners) == 0 {
		return nil, false
	}
	forms := make([]map[string]any, 0, len(d.Runners))
	for _, r := range d.Runners {
		forms = append(forms, fakeRunnerForm(m[1], r.Number))
	}
	b, err := json.Marshal(map[string]any{"form": forms, "_fake": true})
	return b, err == nil
}

// fakeRunnerForm is one runner's form, seeded by the race and the runner so it never changes.
func fakeRunnerForm(race string, runner int) map[string]any {
	h := fnv.New64a()
	fmt.Fprintf(h, "%s|%d", strings.TrimRight(race, "/"), runner)
	rng := rand.New(rand.NewSource(int64(h.Sum64())))
	// last20Starts reads newest first: a place, 0 for ten or worse, x for a spell, f for a fall.
	n := rng.Intn(9)
	last := make([]byte, n)
	for i := range last {
		last[i] = "123456789x0f"[rng.Intn(12)]
	}
	summary := func(starts int) startSummary {
		wins := rng.Intn(starts/3 + 1)
		return startSummary{starts, wins, wins + rng.Intn((starts-wins)/2+1)}
	}
	career := 1 + rng.Intn(30)
	sums := map[string]startSummary{"overall": summary(career)}
	for _, k := range []string{"distance", "track", "classSame", "firstUp", "secondUp", "trackDistance", "heavy"} {
		if rng.Intn(3) > 0 { // a runner often has no record at a distance, a track or on a heavy track
			sums[k] = summary(1 + rng.Intn(career))
		}
	}
	return map[string]any{
		"runnerNumber":     runner,
		"runnerName":       fmt.Sprintf("MADE-UP RUNNER %d", runner),
		"handicapWeight":   50 + float64(rng.Intn(100))/10,
		"last20Starts":     string(last),
		"daysSinceLastRun": 7 + rng.Intn(60),
		"runnerStarts":     map[string]any{"startSummaries": sums},
	}
}
