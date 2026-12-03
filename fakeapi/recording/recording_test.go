package recording

import (
	"strings"
	"testing"
)

func TestCanonicalIgnoresHostAndQueryOrder(t *testing.T) {
	a := Canonical("https://api.beta.tab.com.au/v1/x/dates/2026-10-07/meetings/R/RKE/races/1?jurisdiction=NSW&fixedOdds=true")
	b := Canonical("http://fakeapi:8090/v1/x/dates/2026-10-07/meetings/R/RKE/races/1?fixedOdds=true&jurisdiction=NSW")
	if a != b {
		t.Fatalf("%q != %q", a, b)
	}
	if got := CanonicalParts("/v1/x/races/NAVAN%20R04%2007%2F10", "jurisdiction=NSW"); !strings.Contains(got, "NAVAN%20R04%2007%2F10") {
		t.Fatalf("escapes lost: %q", got)
	}
}

func TestSaveGetLatestMeetings(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	u := "https://api.beta.tab.com.au/v1/x/dates/2026-10-07/meetings?jurisdiction=NSW"
	if err := s.Save(u, []byte(`{"meetings":[]}`)); err != nil {
		t.Fatal(err)
	}
	if e, ok := s.Get("http://other-host/v1/x/dates/2026-10-07/meetings?jurisdiction=NSW"); !ok || e.URL != u {
		t.Fatalf("get by another host: %v %v", e, ok)
	}
	if e, ok := s.LatestMeetings(); !ok || string(e.Body) != `{"meetings":[]}` {
		t.Fatalf("latest: %v %v", e, ok)
	}
	if err := s.Save(u+"x", []byte("not json")); err == nil {
		t.Fatal("non-JSON should not save")
	}
	all, err := s.All()
	if err != nil || len(all) != 1 {
		t.Fatalf("all: %v %v", all, err)
	}
}
