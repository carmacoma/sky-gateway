package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is read from the environment (names kept from when the gateway was part of the graphics server).
type Config struct {
	Addr         string        // GATEWAY_ADDR: where it listens
	DataDir      string        // GATEWAY_DATA_DIR: the cache, one folder per upstream
	Clients      []Client      // GATEWAY_CLIENTS, or the one client made from GATEWAY_KEY
	PublicBase   string        // GATEWAY_PUBLIC_BASE: what links in served responses point at
	CacheOnly    bool          // CACHE_ONLY: never call an upstream (a full caller's forced refresh excepted)
	CacheDays    int           // API_CACHE_DAYS: how long a cached response is kept without being rewritten
	CacheMaxMB   int           // API_CACHE_MAX_MB: the most the cache may hold (the oldest go first)
	TabRoot      string        // TAB_API_ROOT: the TAB racing dates endpoint
	TabJur       string        // TAB_JURISDICTION: appended as ?jurisdiction= to a request without one
	TabRPS       int           // GATEWAY_RPS: most TAB requests per second, across everything
	ListingTTL   time.Duration // GATEWAY_LISTING_SECONDS: how long the day's meetings listing is reused
	FeedURL      string        // TIPS_FEED_URL: the third-party tips feed (see tipsfeed.go); empty leaves it out
	FeedTTL      time.Duration // TIPS_FEED_SECONDS: how long a copy of it is reused
	DigiURL      string        // DIGIAPI_URL: Sky's Data-DigiAPI (see digiapi.go), e.g. https://sra-digiapi.skyracing.cloud; empty leaves it out
	DigiTTL      time.Duration // DIGIAPI_SECONDS: how long a copy of an answer is reused for a race that is near (a race far away is kept longer, a closed one shorter; see TTL in digiapi.go)
	DigiResult   time.Duration // DIGIAPI_RESULT_MS: while a race is closed and its result has not come, /raceresults is asked this often (0: no faster than the rest; 500 is twice a second)
	SkyTracksURL string        // SKY_TRACKS_URL: Sky's track list (see skytracks.go), e.g. https://dashboard.skyracing.cloud/tracks/getskytracklist; reachable only from Sky's network; empty leaves it out
	SkyTracksTTL time.Duration // SKY_TRACKS_HOURS: how long a copy is reused (168, a week: the list changes rarely)
	SilksURL     string        // SILKS_HOST_URL: Sky's silks host (see silks.go), e.g. https://silks.skyracing.com.au; empty leaves it out
	DigiGap      time.Duration // DIGIAPI_INTERVAL_MS: the least time between two calls to it (5000 until the API allowed more; 200 is five a second)
	RasURL       string        // RAS_URL: Racing and Sports' GraphQL endpoint (see ras.go), e.g. https://demogql.dev.racingandsports.com/query; empty leaves it out
	RasTTL       time.Duration // RAS_SECONDS: how long a copy of an answer is reused for a race that is near (see TTL in ras.go)
	RasRPS       int           // RAS_RPS: most requests a second to it
	// How the gateway gets RAS's bearer token: RAS_TOKEN, a fixed one (the public DEMO token), or the account's RAS_CLIENT_ID and RAS_CLIENT_SECRET,
	// exchanged at RAS_TOKEN_URL for a token that is renewed before it expires. Never logged.
	RasToken, RasTokenURL, RasClientID, RasSecret string
	BmURL                                         string        // BETMAKERS_URL: BetMakers' RaceOdds GraphQL endpoint (see betmakers.go), e.g. https://graphql.deltafusor.gcpintau.tbm.sh/query; empty leaves it out
	BmTTL                                         time.Duration // BETMAKERS_SECONDS: how long a copy of an answer is reused for a race that is near (see TTL in betmakers.go)
	BmRPS                                         int           // BETMAKERS_RPS: most requests a second to it (BetMakers throttles at 10)
	// How the gateway gets BetMakers' bearer token: BETMAKERS_TOKEN, a fixed one (DEMO-ALL on the integration environment), or the account's
	// BETMAKERS_CLIENT_ID and BETMAKERS_CLIENT_SECRET, exchanged at BETMAKERS_TOKEN_URL for a token that is renewed before it expires. Never logged.
	BmToken, BmTokenURL, BmClientID, BmSecret string
}

func loadConfig() (Config, error) {
	c := Config{
		Addr:         env("GATEWAY_ADDR", ":8081"),
		DataDir:      env("GATEWAY_DATA_DIR", "data"),
		PublicBase:   strings.TrimRight(env("GATEWAY_PUBLIC_BASE", ""), "/"),
		CacheOnly:    env("CACHE_ONLY", "false") == "true",
		CacheDays:    envInt("API_CACHE_DAYS", 7),
		CacheMaxMB:   envInt("API_CACHE_MAX_MB", 512),
		TabRoot:      env("TAB_API_ROOT", "https://api.beta.tab.com.au/v1/tab-info-service/racing/dates/"),
		TabJur:       env("TAB_JURISDICTION", "NSW"),
		TabRPS:       envInt("GATEWAY_RPS", 4),
		ListingTTL:   time.Duration(envInt("GATEWAY_LISTING_SECONDS", 20)) * time.Second,
		FeedURL:      env("TIPS_FEED_URL", ""),
		FeedTTL:      time.Duration(envInt("TIPS_FEED_SECONDS", 30)) * time.Second,
		DigiURL:      env("DIGIAPI_URL", ""),
		SilksURL:     env("SILKS_HOST_URL", ""),
		SkyTracksURL: env("SKY_TRACKS_URL", ""),
		SkyTracksTTL: time.Duration(envInt("SKY_TRACKS_HOURS", 168)) * time.Hour,
		DigiTTL:      time.Duration(envInt("DIGIAPI_SECONDS", 30)) * time.Second,
		DigiResult:   time.Duration(envInt("DIGIAPI_RESULT_MS", 0)) * time.Millisecond,
		DigiGap:      time.Duration(envInt("DIGIAPI_INTERVAL_MS", 5000)) * time.Millisecond,
		RasURL:       env("RAS_URL", ""),
		RasTTL:       time.Duration(envInt("RAS_SECONDS", 30)) * time.Second,
		RasRPS:       envInt("RAS_RPS", 2),
		RasToken:     env("RAS_TOKEN", ""),
		// The dev realm's sign-in server: the one the account in use was issued on (docs/RAS.md).
		RasTokenURL: env("RAS_TOKEN_URL", "https://sso.dev.racingandsports.com/realms/ras/protocol/openid-connect/token"),
		RasClientID: env("RAS_CLIENT_ID", ""),
		RasSecret:   env("RAS_CLIENT_SECRET", ""),
		BmURL:       env("BETMAKERS_URL", ""),
		BmTTL:       time.Duration(envInt("BETMAKERS_SECONDS", 15)) * time.Second,
		BmRPS:       envInt("BETMAKERS_RPS", 4),
		BmToken:     env("BETMAKERS_TOKEN", ""),
		// The integration environment's issuer (docs/betmakers); production has its own, given at go-live.
		BmTokenURL: env("BETMAKERS_TOKEN_URL", "https://issuer.coreapi.gcpintau.tbm.sh/oauth2/token"),
		BmClientID: env("BETMAKERS_CLIENT_ID", ""),
		BmSecret:   env("BETMAKERS_CLIENT_SECRET", ""),
	}
	if c.BmURL != "" {
		if c.bmAuth() == nil {
			return c, fmt.Errorf("BETMAKERS_URL is set but there is no way to get a token: set BETMAKERS_TOKEN, or BETMAKERS_CLIENT_ID and BETMAKERS_CLIENT_SECRET (with BETMAKERS_TOKEN_URL an http(s) address)")
		}
		if newBmUpstream(c.BmURL, c.BmTTL, c.BmRPS, c.bmAuth()) == nil {
			return c, fmt.Errorf("BETMAKERS_URL %q is not an http(s) address with a path", c.BmURL)
		}
	}
	if c.RasURL != "" {
		if c.rasAuth() == nil {
			return c, fmt.Errorf("RAS_URL is set but there is no way to get a token: set RAS_TOKEN, or RAS_CLIENT_ID and RAS_CLIENT_SECRET (with RAS_TOKEN_URL an http(s) address)")
		}
		if newRasUpstream(c.RasURL, c.RasTTL, c.RasRPS, c.rasAuth()) == nil {
			return c, fmt.Errorf("RAS_URL %q is not an http(s) address with a path", c.RasURL)
		}
	}
	if c.FeedURL != "" && newFeedUpstream(c.FeedURL, c.FeedTTL, 1) == nil {
		return c, fmt.Errorf("TIPS_FEED_URL %q is not an http(s) address with a path", c.FeedURL)
	}
	if c.DigiURL != "" && newDigiUpstream(c.DigiURL, c.DigiTTL, c.DigiGap) == nil {
		return c, fmt.Errorf("DIGIAPI_URL %q is not an http(s) address", c.DigiURL)
	}
	if c.SkyTracksURL != "" && newSkyTracksUpstream(c.SkyTracksURL, c.SkyTracksTTL) == nil {
		return c, fmt.Errorf("SKY_TRACKS_URL %q is not an http(s) address with a path", c.SkyTracksURL)
	}
	if c.SilksURL != "" && newSilksUpstream(c.SilksURL, time.Hour, 1) == nil {
		return c, fmt.Errorf("SILKS_HOST_URL %q is not an http(s) address", c.SilksURL)
	}
	clients, err := parseClients(env("GATEWAY_CLIENTS", ""), env("GATEWAY_KEY", ""))
	c.Clients = clients
	return c, err
}

// rasAuth is how the RAS token is got, from the settings: nil if there is no way.
func (c Config) rasAuth() *rasAuth {
	return newRasAuth(c.RasToken, c.RasTokenURL, c.RasClientID, c.RasSecret)
}

// bmAuth is how the BetMakers token is got, from the settings: nil if there is no way.
func (c Config) bmAuth() *bmAuth {
	return newBmAuth(c.BmToken, c.BmTokenURL, c.BmClientID, c.BmSecret)
}

// parseClients reads "name:key" or "name:key:full" items, separated by commas. The older single GATEWAY_KEY is one reader called "default".
// With neither the gateway has nobody it would answer, so that is an error.
func parseClients(list, legacyKey string) ([]Client, error) {
	var out []Client
	seen := map[string]bool{}
	for _, item := range strings.Split(list, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		parts := strings.Split(item, ":")
		if len(parts) < 2 || len(parts) > 3 || parts[0] == "" || len(parts[1]) < 16 {
			return nil, fmt.Errorf("GATEWAY_CLIENTS item %q: want name:key or name:key:full, with a key of at least 16 characters", parts[0])
		}
		scope := ScopeRead
		if len(parts) == 3 {
			switch parts[2] {
			case "full":
				scope = ScopeFull
			case "read":
			default:
				return nil, fmt.Errorf("GATEWAY_CLIENTS item %q: the scope is read or full, not %q", parts[0], parts[2])
			}
		}
		if seen[parts[1]] {
			return nil, fmt.Errorf("GATEWAY_CLIENTS: two clients share a key (%q)", parts[0])
		}
		seen[parts[1]] = true
		out = append(out, Client{Name: parts[0], Key: parts[1], Scope: scope})
	}
	if legacyKey != "" && !seen[legacyKey] {
		out = append(out, Client{Name: "default", Key: legacyKey, Scope: ScopeRead})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("set GATEWAY_CLIENTS (name:key[:full], comma separated; keys of at least 16 characters) or GATEWAY_KEY: the gateway answers nobody without a key")
	}
	return out, nil
}

// knownKeys are keys that are written in the repository (the development ones, and the placeholders of .env.example): anyone who has read it can use them.
var knownKeys = []string{"dev-portal-key-00000", "dev-graphics-key-0000", "change-me-portal-key-0000", "change-me-graphics-key"}

// weakClients names the clients whose key is one that is written in the repository, or looks like a placeholder to be changed ("change-me", "changeme", "dev-"): the
// gateway answers on the network, so a key like that is open to anyone who has read the documentation (audit finding 10).
func weakClients(clients []Client) []string {
	var out []string
	for _, c := range clients {
		k := strings.ToLower(c.Key)
		weak := strings.HasPrefix(k, "dev-") || strings.Contains(k, "change-me") || strings.Contains(k, "changeme")
		for _, w := range knownKeys {
			weak = weak || c.Key == w
		}
		if weak {
			out = append(out, c.Name)
		}
	}
	return out
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(key)); err == nil && v > 0 {
		return v
	}
	return def
}
