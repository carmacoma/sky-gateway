package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config is read from the environment. Each upstream's settings have the shared shape (settings.go); the rest are the gateway's own.
type Config struct {
	Addr       string        // GATEWAY_ADDR: where it listens
	DataDir    string        // GATEWAY_DATA_DIR: the cache, one folder per upstream
	Clients    []Client      // GATEWAY_CLIENTS, or the one client made from GATEWAY_KEY
	PublicBase string        // GATEWAY_PUBLIC_BASE: what links in served responses point at
	CacheOnly  bool          // CACHE_ONLY: never call an upstream (a full caller's forced refresh excepted)
	CacheDays  int           // API_CACHE_DAYS: how long a cached response is kept without being rewritten
	CacheMaxMB int           // API_CACHE_MAX_MB: the most the cache may hold (the oldest go first)
	TabJur     string        // TAB_JURISDICTION: appended as ?jurisdiction= to a request without one
	DigiResult time.Duration // DIGIAPI_RESULT_MS: while a race is closed and its result has not come, /raceresults is asked this often (0: no faster than the rest; 500 is twice a second)

	// Recording (record.go): GATEWAY_RECORD, true or the folder (empty or false: off); GATEWAY_RECORD_UPSTREAMS, which upstreams (comma separated; empty: all); GATEWAY_RECORD_DAYS and
	// GATEWAY_RECORD_MAX_MB, how long and how much the folder keeps; GATEWAY_RECORD_UPLOAD_MINUTES, how often today's file is put in the object store.
	RecordDir             string
	RecordUpstreams       []string
	RecordDays, RecordMax int
	RecordEvery           time.Duration
	// The object store the recording is put in (S3_ENDPOINT, S3_BUCKET, S3_ACCESS_KEY, S3_SECRET_KEY, S3_REGION: the graphics server's names); any of the first four
	// empty: the files stay in the folder.
	S3Endpoint, S3Bucket, S3AccessKey, S3SecretKey, S3Region string

	Tab       upstreamSettings // TAB_*: the TAB racing dates endpoint (TAB_URL); TAB_SECONDS is how long the day's meetings listing is reused
	Feed      upstreamSettings // TIPS_FEED_*: the third-party tips feed (tipsfeed.go)
	Digi      upstreamSettings // DIGIAPI_*: Sky's Data-DigiAPI (digiapi.go), e.g. https://sra-digiapi.skyracing.cloud; DIGIAPI_SECONDS is for a race that is near (see TTL in digiapi.go)
	SkyTracks upstreamSettings // SKY_TRACKS_*: Sky's track list (skytracks.go), reachable only from Sky's network
	Silks     upstreamSettings // SILKS_HOST_*: Sky's silks host (silks.go), e.g. https://silks.skyracing.com.au
	Ras       upstreamSettings // RAS_*: Racing and Sports' GraphQL endpoint (ras.go); a token from RAS_TOKEN, or RAS_CLIENT_ID and RAS_CLIENT_SECRET at RAS_TOKEN_URL
	Bm        upstreamSettings // BETMAKERS_*: BetMakers' RaceOdds GraphQL endpoint (betmakers.go); a token from BETMAKERS_TOKEN, or the client ID and secret
}

// recordDir turns GATEWAY_RECORD into the folder the recording goes in: a path is a path, a yes (true, 1, on, yes) is "record" inside the data folder (/data/record in
// Docker, so the volume holds it), and no (false, 0, off, no) or nothing is off. Case does not matter for the words.
func recordDir(value, dataDir string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "false", "0", "off", "no":
		return ""
	case "true", "1", "on", "yes":
		return filepath.Join(dataDir, "record")
	}
	return value
}

func loadConfig() (Config, error) {
	c := Config{
		Addr:        env("GATEWAY_ADDR", ":8081"),
		DataDir:     env("GATEWAY_DATA_DIR", "data"),
		PublicBase:  strings.TrimRight(env("GATEWAY_PUBLIC_BASE", ""), "/"),
		CacheOnly:   env("CACHE_ONLY", "false") == "true",
		CacheDays:   envInt("API_CACHE_DAYS", 7),
		CacheMaxMB:  envInt("API_CACHE_MAX_MB", 512),
		TabJur:      env("TAB_JURISDICTION", "NSW"),
		DigiResult:  time.Duration(envInt("DIGIAPI_RESULT_MS", 0)) * time.Millisecond,
		RecordDir:   recordDir(env("GATEWAY_RECORD", ""), env("GATEWAY_DATA_DIR", "data")),
		RecordDays:  envInt("GATEWAY_RECORD_DAYS", 7),
		RecordMax:   envInt("GATEWAY_RECORD_MAX_MB", 2048),
		RecordEvery: time.Duration(envInt("GATEWAY_RECORD_UPLOAD_MINUTES", 15)) * time.Minute,
		S3Endpoint:  env("S3_ENDPOINT", ""),
		S3Bucket:    env("S3_BUCKET", "graphics-assets"),
		S3AccessKey: env("S3_ACCESS_KEY", ""),
		S3SecretKey: env("S3_SECRET_KEY", ""),
		S3Region:    env("S3_REGION", "us-east-1"),
		Tab:         readUpstream(specTab),
		Feed:        readUpstream(specFeed),
		Digi:        readUpstream(specDigi),
		SkyTracks:   readUpstream(specSkyTracks),
		Silks:       readUpstream(specSilks),
		Ras:         readUpstream(specRas),
		Bm:          readUpstream(specBm),
	}
	if c.Bm.URL != "" {
		if c.bmAuth() == nil {
			return c, fmt.Errorf("BETMAKERS_URL is set but there is no way to get a token: set BETMAKERS_TOKEN, or BETMAKERS_CLIENT_ID and BETMAKERS_CLIENT_SECRET (with BETMAKERS_TOKEN_URL an http(s) address)")
		}
		if newBmUpstream(c.Bm.URL, c.Bm.TTL, c.Bm.RPS, c.bmAuth()) == nil {
			return c, fmt.Errorf("BETMAKERS_URL %q is not an http(s) address with a path", c.Bm.URL)
		}
	}
	if c.Ras.URL != "" {
		if c.rasAuth() == nil {
			return c, fmt.Errorf("RAS_URL is set but there is no way to get a token: set RAS_TOKEN, or RAS_CLIENT_ID and RAS_CLIENT_SECRET (with RAS_TOKEN_URL an http(s) address)")
		}
		if newRasUpstream(c.Ras.URL, c.Ras.TTL, c.Ras.RPS, c.rasAuth()) == nil {
			return c, fmt.Errorf("RAS_URL %q is not an http(s) address with a path", c.Ras.URL)
		}
	}
	if c.Feed.URL != "" && newFeedUpstream(c.Feed.URL, c.Feed.TTL, c.Feed.RPS) == nil {
		return c, fmt.Errorf("TIPS_FEED_URL %q is not an http(s) address with a path", c.Feed.URL)
	}
	if c.Digi.URL != "" && newDigiUpstream(c.Digi.URL, c.Digi.TTL, c.Digi.gap()) == nil {
		return c, fmt.Errorf("DIGIAPI_URL %q is not an http(s) address", c.Digi.URL)
	}
	if c.SkyTracks.URL != "" && newSkyTracksUpstream(c.SkyTracks.URL, c.SkyTracks.TTL) == nil {
		return c, fmt.Errorf("SKY_TRACKS_URL %q is not an http(s) address with a path", c.SkyTracks.URL)
	}
	if c.Silks.URL != "" && newSilksUpstream(c.Silks.URL, c.Silks.TTL, c.Silks.RPS) == nil {
		return c, fmt.Errorf("SILKS_HOST_URL %q is not an http(s) address", c.Silks.URL)
	}
	if list := env("GATEWAY_RECORD_UPSTREAMS", ""); list != "" {
		c.RecordUpstreams = strings.Split(list, ",")
	}
	clients, err := parseClients(env("GATEWAY_CLIENTS", ""), env("GATEWAY_KEY", ""))
	c.Clients = clients
	return c, err
}

// upstreams are the settings of every upstream, for what applies to them all (the engine's limits, the old names in use).
func (c Config) upstreams() []upstreamSettings {
	return []upstreamSettings{c.Tab, c.Feed, c.Digi, c.SkyTracks, c.Silks, c.Ras, c.Bm}
}

// oldNames are the names from before the settings shape that are set, so the start-up log can say to rename them.
func (c Config) oldNames() []string {
	var out []string
	for _, s := range c.upstreams() {
		out = append(out, s.OldNames...)
	}
	return out
}

// rasAuth is how the RAS token is got, from the settings: nil if there is no way.
func (c Config) rasAuth() *rasAuth {
	return newRasAuth(c.Ras.Token, c.Ras.TokenURL, c.Ras.ClientID, c.Ras.Secret)
}

// bmAuth is how the BetMakers token is got, from the settings: nil if there is no way.
func (c Config) bmAuth() *bmAuth {
	return newBmAuth(c.Bm.Token, c.Bm.TokenURL, c.Bm.ClientID, c.Bm.Secret)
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
