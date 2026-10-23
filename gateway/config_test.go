package main

import (
	"testing"
	"time"
)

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

func TestFeedURLIsChecked(t *testing.T) {
	t.Setenv("GATEWAY_KEY", "0123456789abcdef")
	t.Setenv("TIPS_FEED_URL", "not a url")
	if _, err := loadConfig(); err == nil {
		t.Error("a bad TIPS_FEED_URL should be an error")
	}
	t.Setenv("TIPS_FEED_URL", "https://sra.example/ott-tips?server=c")
	c, err := loadConfig()
	if err != nil || c.FeedURL == "" || c.FeedTTL != 30*time.Second {
		t.Errorf("%+v %v", c, err)
	}
}
