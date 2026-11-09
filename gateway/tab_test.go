package main

import (
	"strings"
	"testing"
	"time"
)

func TestTabResolve(t *testing.T) {
	up := newTabUpstream("https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/", "NSW", 4, 0)
	now := time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)
	const bp = "/v1/tab-info-service/racing"
	cases := []struct {
		name      string
		path      string
		query     string
		scope     Scope
		want      string
		cacheOnly bool
		ok        bool
	}{
		{"dates", bp + "/dates", "", ScopeRead, "https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/?jurisdiction=NSW", false, true},
		{"dates with a slash", bp + "/dates/", "", ScopeRead, "https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/?jurisdiction=NSW", false, true},
		{"meetings", bp + "/dates/2026-10-17/meetings", "", ScopeRead, "https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/2026-10-17/meetings?jurisdiction=NSW", false, true},
		{"race", bp + "/dates/2026-10-17/meetings/R/RKE/races/3", "", ScopeRead, "https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/2026-10-17/meetings/R/RKE/races/3?jurisdiction=NSW", false, true},
		{"a reader's own query is ignored", bp + "/dates/2026-10-17/meetings", "jurisdiction=VIC&x=1", ScopeRead, "https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/2026-10-17/meetings?jurisdiction=NSW", false, true},
		{"a far date is cache only for a reader", bp + "/dates/2026-12-25/meetings", "", ScopeRead, "https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/2026-12-25/meetings?jurisdiction=NSW", true, true},
		{"a form is not for a reader", bp + "/dates/2026-10-17/meetings/R/RKE/races/3/form", "", ScopeRead, "", false, false},
		{"a form for a full caller", bp + "/dates/2026-10-17/meetings/R/RKE/races/3/form", "", ScopeFull, "https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/2026-10-17/meetings/R/RKE/races/3/form?jurisdiction=NSW", false, true},
		{"a full caller's jurisdiction", bp + "/dates/2026-10-17/meetings/R/RKE/races/3", "jurisdiction=VIC", ScopeFull, "https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/2026-10-17/meetings/R/RKE/races/3?jurisdiction=VIC", false, true},
		{"a far date is open to a full caller", bp + "/dates/2026-12-25/meetings", "", ScopeFull, "https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/2026-12-25/meetings?jurisdiction=NSW", false, true},
		{"another service", "/v1/other-service/x", "", ScopeFull, "", false, false},
		{"a futures market, with parentheses", bp + "/dates/2026-10-31/meetings/R/Racing%20Futures/races/Golden%20Eagle%20(All%20In)", "fixedOdds=true", ScopeFull, "https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/2026-10-31/meetings/R/Racing%20Futures/races/Golden%20Eagle%20(All%20In)?fixedOdds=true&jurisdiction=NSW", false, true},
		{"an overseas venue named with its country", bp + "/dates/2026-10-26/meetings/G/Central%20Park%20(GBR)/races/CENTRAL%20PK%20R02%2026%2F10%20PLC%201-2", "", ScopeFull, "https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/2026-10-26/meetings/G/Central%20Park%20(GBR)/races/CENTRAL%20PK%20R02%2026%2F10%20PLC%201-2?jurisdiction=NSW", false, true},
		{"parentheses are not for a reader's own paths", bp + "/dates/2026-10-31/meetings/R/Racing%20Futures/races/Golden%20Eagle%20(All%20In)", "", ScopeRead, "", false, false},
		{"climbing out", bp + "/dates/../x", "", ScopeFull, "", false, false},
		{"an empty segment", bp + "/dates/a//b", "", ScopeFull, "", false, false},
		{"not under dates", bp + "/meetings", "", ScopeFull, "", false, false},
		{"next to go", bp + "/next-to-go/races", "", ScopeFull, "https://api.beta.tab.com.au/v1/tab-info-service/racing/next-to-go/races?jurisdiction=NSW", false, true},
		{"next to go for a reader, its query ignored", bp + "/next-to-go/races/", "maxRaces=99", ScopeRead, "https://api.beta.tab.com.au/v1/tab-info-service/racing/next-to-go/races?jurisdiction=NSW", false, true},
		{"next to go with a full caller's query", bp + "/next-to-go/races", "maxRaces=5", ScopeFull, "https://api.beta.tab.com.au/v1/tab-info-service/racing/next-to-go/races?jurisdiction=NSW&maxRaces=5", false, true},
		{"nothing else under next to go", bp + "/next-to-go/meetings", "", ScopeFull, "", false, false},
	}
	for _, c := range cases {
		got, cacheOnly, ok := up.Resolve(c.path, c.query, c.scope, now)
		if ok != c.ok || got != c.want || cacheOnly != c.cacheOnly {
			t.Errorf("%s: got (%q, cacheOnly %v, ok %v), want (%q, %v, %v)", c.name, got, cacheOnly, ok, c.want, c.cacheOnly, c.ok)
		}
	}
}

// The next-to-go list changes as races close, so a copy is good for 10 seconds.
func TestNextToGoTTL(t *testing.T) {
	up := newTabUpstream("https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/", "NSW", 4, 0)
	if got := up.TTL("https://api.beta.tab.com.au/v1/tab-info-service/racing/next-to-go/races?jurisdiction=NSW", []byte(`{"races":[]}`), time.Now()); got != gwNextToGoTTL || got != 10*time.Second {
		t.Errorf("next to go TTL %s", got)
	}
}

func TestTabRewriteLinks(t *testing.T) {
	up := newTabUpstream("https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/", "NSW", 4, 0)
	in := `{"a":"https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/x","b":"https://api.tab.com.au/v1/tab-info-service/racing/dates/y"}`
	out := string(up.RewriteLinks([]byte(in), "https://gw.example/tab"))
	if strings.Contains(out, "tab.com.au") || strings.Count(out, "https://gw.example/tab/v1/tab-info-service/racing/dates/") != 2 {
		t.Fatalf("links: %s", out)
	}
}
