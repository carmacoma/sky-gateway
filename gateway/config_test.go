package main

import (
	"strings"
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
	if err != nil || c.Feed.URL == "" || c.Feed.TTL != 30*time.Second {
		t.Errorf("%+v %v", c, err)
	}
}

func TestWeakClientsAreTheOnesWrittenInTheRepository(t *testing.T) {
	clients, err := parseClients("portal:dev-portal-key-00000,graphics:xK3p9Qw2Zr7tLm4Vb8Nc1Yh6Ja5Df0Gs:full,extra:change-me-whatever-1234,other:Abcdef-DEV-key-000000", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(weakClients(clients), ","); got != "portal,extra" {
		t.Errorf("weak clients %q, want portal,extra (a random key is fine, and so is one that only contains dev later on)", got)
	}
	random, _ := parseClients("a:"+strings.Repeat("x", 32), "")
	if len(weakClients(random)) != 0 {
		t.Error("a long key that is not one of the known ones is not weak")
	}
	legacy, _ := parseClients("", "change-me-portal-key-0000")
	if len(weakClients(legacy)) != 1 {
		t.Error("the placeholder of .env.example is weak, whichever way it is given")
	}
}

// GATEWAY_RECORD is a folder, or just true: then the gateway's own data folder holds it (/data/record in Docker), and false (or 0, off, no) is off.
func TestRecordSettingIsAFolderOrAYesNo(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{"", ""},
		{"false", ""},
		{"0", ""},
		{"Off", ""},
		{"no", ""},
		{"true", "/data/record"},
		{"TRUE", "/data/record"},
		{"1", "/data/record"},
		{"on", "/data/record"},
		{"yes", "/data/record"},
		{"/var/rec", "/var/rec"},
		{"rec", "rec"},
	} {
		if got := recordDir(tc.value, "/data"); got != tc.want {
			t.Errorf("GATEWAY_RECORD=%q: folder %q, want %q", tc.value, got, tc.want)
		}
	}
	t.Setenv("GATEWAY_DATA_DIR", "/d")
	t.Setenv("GATEWAY_RECORD", "true")
	t.Setenv("GATEWAY_CLIENTS", "portal:0123456789abcdef,graphics:fedcba9876543210:full")
	c, err := loadConfig()
	if err != nil || c.RecordDir != "/d/record" {
		t.Fatalf("RecordDir %q, err %v: want /d/record", c.RecordDir, err)
	}
}
