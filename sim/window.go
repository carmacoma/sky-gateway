package main

import "time"

// timeMap is how the recorded times become the world's: moved by shift (the day shift), then squeezed about pivot by scale (SIM_WINDOW). A zero
// value moves nothing.
type timeMap struct {
	shift time.Duration
	pivot time.Time
	scale float64
}

func (m timeMap) at(t time.Time) time.Time {
	t = t.Add(m.shift)
	if m.scale == 0 || m.scale == 1 {
		return t
	}
	return m.pivot.Add(time.Duration(float64(t.Sub(m.pivot)) * m.scale))
}

func (m timeMap) zero() bool { return m.shift == 0 && (m.scale == 0 || m.scale == 1) }

func (s *tabAPI) timeMap() timeMap { return timeMap{shift: s.shift, pivot: s.pivot, scale: s.scale} }

// setWindow is SIM_WINDOW, the one-hour scenario (docs/SKY-GATEWAY-STAGE2.md): the day's races are presented inside the window that starts five
// minutes from now, the first on the card at the start and the last at the end, so over an hour every race goes from Normal to Closed to Paying
// at a fifth to an eighth of its real spacing. The map is linear, so the order of races, tote moves and results is kept, and every fake that is
// made from TAB's day (the DigiAPI, RAS, BetMakers, the track list) follows without knowing. It only squeezes: a day shorter than the window keeps its
// own spacing. A window of 0 or less leaves the day as it is.
func (s *tabAPI) setWindow(window time.Duration) {
	if window <= 0 {
		return
	}
	var first, last time.Time
	for _, t := range s.startTimes() {
		if first.IsZero() || t.Before(first) {
			first = t
		}
		if t.After(last) {
			last = t
		}
	}
	if first.IsZero() {
		return
	}
	s.pivot = s.now().Add(5 * time.Minute)
	s.shift = s.pivot.Sub(first) // the first race starts at the pivot, whether or not the recording was in the past
	s.scale = 1
	if span := last.Sub(first); span > window {
		s.scale = float64(window) / float64(span)
	}
}
