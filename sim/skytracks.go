package main

import (
	"net/http"
	"strings"
)

// skyTracksAPI stands in for Sky's track list (the gateway's SKY_TRACKS_URL, the venue registry's source of Sky's codes for each track; apiCollection
// apis/skytracks/): every track Sky knows, as {"data": [...]} at /tracks/getskytracklist. Made from the TAB day like the DigiAPI fake, so a meeting in one has
// its Sky code (the DigiAPI's LocationCode) and Bravo code (TAB's venue mnemonic) in the other.
//
// The fields are the ones the registry reads (Id, Name, TrackCode, RacingType, SkyAlias, Status, BravoCode, IsTrack, State, CountryId). The real list has
// about 650 records with more fields, inactive tracks and records with BravoCode "0" or no code; a few of each are added so the registry's filters have
// something to do. Guessed: every value but the field names and meanings the registry's own notes record (BravoCode is a string, "0" for none; RacingType T
// is harness; Status 1 and IsTrack 1 make a live track).
type skyTracksAPI struct{ d *digiAPI }

func newSkyTracksAPI(d *digiAPI) *skyTracksAPI { return &skyTracksAPI{d: d} }

func (a *skyTracksAPI) Name() string          { return "skytracks" }
func (a *skyTracksAPI) Match(p string) bool   { return p == "/tracks/getskytracklist" }
func (a *skyTracksAPI) Handler() http.Handler { return http.HandlerFunc(a.serve) }
func (a *skyTracksAPI) Empty() string         { return `{"data":[]}` }
func (a *skyTracksAPI) Reset()                {}
func (a *skyTracksAPI) Apply(e Event) error   { return &unsupported{api: "skytracks", kind: e.Kind} }
func (a *skyTracksAPI) Info() map[string]any {
	_, ms := a.d.meetings()
	return map[string]any{"built": true, "tracks": len(ms)}
}

func (a *skyTracksAPI) serve(w http.ResponseWriter, r *http.Request) {
	_, ms := a.d.meetings()
	rows := []map[string]any{}
	id := 1000
	for _, m := range ms {
		id++
		country, state := 99, ""
		if domestic[m.Location] {
			country, state = 1, m.Location
		}
		rows = append(rows, map[string]any{
			"Id": id, "Name": bmTitle(m.Name), "TrackCode": m.Sky, "RacingType": m.Racing, "SkyAlias": "", "Status": 1, "BravoCode": m.Venue, "IsTrack": 1,
			"State": state, "CountryId": country,
		})
	}
	if len(ms) > 0 { // records the registry must leave out: an inactive track, a record that is not a track, and one with no Bravo code
		first := ms[0]
		rows = append(rows,
			map[string]any{"Id": 9001, "Name": strings.ToUpper(first.Name) + " (CLOSED)", "TrackCode": "ZZA", "RacingType": first.Racing, "SkyAlias": "", "Status": 0, "BravoCode": "0", "IsTrack": 1, "State": "", "CountryId": 1},
			map[string]any{"Id": 9002, "Name": "Sky Studio", "TrackCode": "ZZB", "RacingType": "R", "SkyAlias": "", "Status": 1, "BravoCode": "0", "IsTrack": 0, "State": "", "CountryId": 1},
		)
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": rows})
}
