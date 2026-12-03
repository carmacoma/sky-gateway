package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestTabProcessShiftsTimesStatusAndLinks(t *testing.T) {
	s := &tabAPI{now: time.Now, base: "http://fakeapi:8090", origins: map[string]bool{realHost: true, "http://127.0.0.1:8099": true}, shift: time.Hour, status: map[string]string{"R/RKE/2": "Closed"}}
	body := []byte(`{"meetings":[{"raceType":"R","venueMnemonic":"RKE","_links":{"races":"https://api.beta.tab.com.au/v1/x","self":"http://127.0.0.1:8099/y"},"races":[
		{"raceNumber":1,"raceStatus":"Normal","raceStartTime":"2026-10-07T03:20:00.000Z"},
		{"raceNumber":2,"raceStatus":"Normal","raceStartTime":"2026-10-07T03:50:00Z"}]}],"meetingDate":"2026-10-07","big":12345678901234567890}`)
	out, err := s.process(body, "/v1/x/dates/2026-10-07/meetings")
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	for _, want := range []string{
		`"raceStartTime":"2026-10-07T04:20:00.000Z"`, // shifted, keeps the .000 style
		`"raceStartTime":"2026-10-07T04:50:00Z"`,
		`"meetingDate":"2026-10-07"`, // a plain date is not a timestamp
		`http://fakeapi:8090/v1/x`,   // link rewritten
		`12345678901234567890`,       // numbers untouched
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
	if strings.Contains(got, "api.beta.tab.com.au") || strings.Contains(got, "8099") {
		t.Error("a recorded host was left in a link")
	}
	var v struct {
		Meetings []struct {
			Races []struct {
				Status string `json:"raceStatus"`
			} `json:"races"`
		} `json:"meetings"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		t.Fatal(err)
	}
	if v.Meetings[0].Races[0].Status != "Normal" || v.Meetings[0].Races[1].Status != "Closed" {
		t.Errorf("status changes wrong: %+v", v)
	}
}

func TestTabRaceDetailStatusAndMadeUpRace(t *testing.T) {
	s := &tabAPI{now: time.Now, base: "http://x", status: map[string]string{"R/RKE/3": "Interim"}, template: []byte(`{"raceNumber":1,"raceName":"Real","results":[[1]],"runners":[{"runnerNumber":1,"runnerName":"REAL"}]}`)}
	out, err := s.process([]byte(`{"raceStatus":"Normal"}`), "/v1/x/dates/2026-10-07/meetings/R/RKE/races/3")
	if err != nil || !strings.Contains(string(out), `"raceStatus":"Interim"`) {
		t.Fatalf("race detail status: %s %v", out, err)
	}
	b, ok := s.made("/v1/x/dates/2026-10-07/meetings/R/Navan/races/4")
	if !ok || !strings.Contains(string(b), `"runnerName":"NAVAN R4 #1"`) || !strings.Contains(string(b), `"raceNumber":4`) || strings.Contains(string(b), `[[1]]`) {
		t.Fatalf("made-up race: %s", b)
	}
	b, ok = s.made("/v1/x/dates/2026-10-07/meetings/R/Navan%20(Irl)/races/NAVAN%20R04%2007%2F10")
	if !ok || !strings.Contains(string(b), `"raceNumber":4`) || !strings.Contains(string(b), `"runnerName":"NAVAN (IRL) R4 #1"`) {
		t.Fatalf("overseas race name with an escaped slash: %s", b)
	}
	if _, ok := s.made("/v1/x/not-a-race"); ok {
		t.Error("only race detail paths should be made up")
	}
}

func TestTabComputeShiftOnlyWhenRacesArePast(t *testing.T) {
	past := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)
	future := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	mk := func(start string) *tabAPI {
		return &tabAPI{now: time.Now, byPath: map[string][]byte{"/v1/x/dates/2026-10-07/meetings": []byte(`{"meetings":[{"races":[{"raceStartTime":"` + start + `","raceStatus":"Normal"}]}]}`)}}
	}
	if d := mk(past).computeShift(); d < 47*time.Hour {
		t.Errorf("past recording should shift by about 48h, got %s", d)
	}
	if d := mk(future).computeShift(); d != 0 {
		t.Errorf("a recording with races ahead keeps its times, got %s", d)
	}
}
