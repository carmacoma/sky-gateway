package main

import (
	"fmt"
	"testing"
	"time"
)

func dayOf(starts ...time.Time) *tabAPI {
	races := ""
	for i, t := range starts {
		if i > 0 {
			races += ","
		}
		races += `{"raceStartTime":"` + t.UTC().Format(time.RFC3339) + `","raceStatus":"Normal"}`
	}
	return &tabAPI{now: time.Now, replay: true, byPath: map[string][]byte{"/v1/x/dates/2026-10-07/meetings": []byte(`{"meetings":[{"races":[` + races + `]}]}`)}}
}

func TestWindowSqueezesTheDayIntoTheHourFromNow(t *testing.T) {
	base := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	for _, tc := range []struct {
		name string
		base time.Time
	}{{"a recording from the past", base}, {"a day still ahead", time.Now().Add(3 * time.Hour).Truncate(time.Second)}} {
		t.Run(tc.name, func(t *testing.T) {
			s := dayOf(tc.base, tc.base.Add(4*time.Hour), tc.base.Add(8*time.Hour))
			s.setWindow(60 * time.Minute)
			tm, now := s.timeMap(), time.Now()
			near := func(got time.Time, want time.Duration, what string) {
				if d := got.Sub(now) - want; d < -2*time.Second || d > 2*time.Second {
					t.Errorf("%s: %s from now, want %s", what, got.Sub(now), want)
				}
			}
			near(tm.at(tc.base), 5*time.Minute, "the first race")
			near(tm.at(tc.base.Add(4*time.Hour)), 35*time.Minute, "the middle race")
			near(tm.at(tc.base.Add(8*time.Hour)), 65*time.Minute, "the last race")
			if tm.at(tc.base.Add(30*time.Minute)).Sub(tm.at(tc.base)) != 225*time.Second {
				t.Errorf("a recorded half hour is a squeezed %s, want 3m45s", tm.at(tc.base.Add(30*time.Minute)).Sub(tm.at(tc.base)))
			}
		})
	}
}

func TestWindowOnlySqueezesAndOffIsOff(t *testing.T) {
	base := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	s := dayOf(base, base.Add(20*time.Minute)) // shorter than the window: keeps its spacing
	s.setWindow(60 * time.Minute)
	if gap := s.timeMap().at(base.Add(20 * time.Minute)).Sub(s.timeMap().at(base)); gap != 20*time.Minute {
		t.Errorf("a short day was squeezed: %s", gap)
	}
	off := dayOf(base, base.Add(8*time.Hour))
	off.setWindow(0)
	if !off.timeMap().zero() || off.shift != 0 {
		t.Errorf("no window must leave the day alone: %+v", off.timeMap())
	}
	empty := dayOf()
	empty.setWindow(time.Hour)
	if !empty.timeMap().zero() {
		t.Error("a recording with no races has nothing to squeeze")
	}
}

func TestWindowShiftsEveryTimestampInAnAnswer(t *testing.T) {
	base := time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)
	tm := timeMap{shift: time.Hour, pivot: base.Add(time.Hour), scale: 0.5}
	got := shiftTimes(map[string]any{"a": []any{base.Add(3 * time.Hour).Format(time.RFC3339)}, "n": 5}, tm).(map[string]any)
	// 3h + the 1h shift is 4h, which is 3h after the pivot (1h); squeezed by a half that is 1h30 after it: 02:30
	if want := []any{"2026-10-07T02:30:00Z"}; fmt.Sprint(got["a"]) != fmt.Sprint(want) || got["n"] != 5 {
		t.Errorf("got %v, want %v and the number left alone", got, want)
	}
}
