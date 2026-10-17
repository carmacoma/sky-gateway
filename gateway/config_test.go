package main

import "testing"

func TestParseClients(t *testing.T) {
	const k1, k2 = "0123456789abcdef", "fedcba9876543210"
	got, err := parseClients("portal:"+k1+", graphics:"+k2+":full", "")
	if err != nil || len(got) != 2 || got[0].Scope != ScopeRead || got[1].Scope != ScopeFull || got[1].Name != "graphics" {
		t.Fatalf("got %+v, %v", got, err)
	}
	got, err = parseClients("", k1)
	if err != nil || len(got) != 1 || got[0].Name != "default" || got[0].Scope != ScopeRead {
		t.Fatalf("legacy key: %+v, %v", got, err)
	}
	for name, list := range map[string]string{
		"none":          "",
		"short key":     "portal:short",
		"bad scope":     "portal:" + k1 + ":admin",
		"no key":        "portal",
		"duplicate key": "a:" + k1 + ",b:" + k1,
		"empty name":    ":" + k1,
	} {
		if _, err := parseClients(list, ""); err == nil {
			t.Errorf("%s: accepted %q", name, list)
		}
	}
}
