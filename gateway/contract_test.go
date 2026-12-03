package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The gateway's HTTP contract (contract/README.md) is a folder of cases: one request, and the response it must get. This test runs every case against the real handler, so
// a change to a status, a header or an error text fails here until the case (and the contract's VERSION and DIGEST) is changed on purpose. The graphics server and the Tips Portal
// keep a pinned copy of the cases and test their own clients against it.

// contractCase is one case file.
type contractCase struct {
	Name     string `json:"name"`
	About    string `json:"about"`
	Settings struct {
		ListingTTLMs int  `json:"listing_ttl_ms"` // the upstream's time to live for a listing (0: leave it)
		MinRefetchMs int  `json:"min_refetch_ms"` // the least gap between two calls to the upstream (0: leave it)
		CacheOnly    bool `json:"cache_only"`
	} `json:"settings"`
	Setup    []contractStep   `json:"setup"`
	As       string           `json:"as"` // full, read, nobody (no key) or wrong (a key nobody has)
	Request  contractRequest  `json:"request"`
	Response contractResponse `json:"response"`
	Client   *contractClient  `json:"client"` // what the graphics server's client makes of the answer (used by that repository's test)
}

type contractRequest struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"` // {today} is today's date
	Headers map[string]string `json:"headers"`
}

type contractStep struct {
	Get            *contractRequest `json:"get"`
	As             string           `json:"as"`
	UpstreamStatus int              `json:"upstream_status"`
	WaitMs         int              `json:"wait_ms"`
}

type contractResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"` // exact, or <any>, <int>, <rfc3339>, <contains:text>, <prefix:text>
	Absent  []string          `json:"absent"`  // headers that must not be there
	Text    *string           `json:"text"`    // the whole body, as text
	Body    json.RawMessage   `json:"body"`    // the whole body, as JSON (compared as JSON)
	Keys    []string          `json:"body_keys"`
	Error   string            `json:"error_contains"` // the body is {"error": "..."} and the text holds this
}

type contractClient struct {
	Call   map[string]any `json:"call"`
	Expect map[string]any `json:"expect"`
}

func loadContractCases(t *testing.T) ([]contractCase, []string) {
	t.Helper()
	files, err := filepath.Glob("contract/cases/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no cases in contract/cases: %v", err)
	}
	sort.Strings(files)
	var out []contractCase
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var c contractCase
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&c); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		out = append(out, c)
	}
	return out, files
}

var contractToken = regexp.MustCompile(`^<(any|int|rfc3339|contains:.*|prefix:.*)>$`)

// headerMatches says whether a header's value fits what a case expects: the exact text, or a token for a value that varies.
func headerMatches(want, got string) bool {
	m := contractToken.FindStringSubmatch(want)
	if m == nil {
		return want == got
	}
	switch kind := m[1]; {
	case kind == "any":
		return got != ""
	case kind == "int":
		_, err := strconv.ParseInt(got, 10, 64)
		return err == nil
	case kind == "rfc3339":
		_, err := time.Parse(time.RFC3339Nano, got)
		return err == nil
	case strings.HasPrefix(kind, "contains:"):
		return strings.Contains(got, strings.TrimPrefix(kind, "contains:"))
	default:
		return strings.HasPrefix(got, strings.TrimPrefix(kind, "prefix:"))
	}
}

func contractKey(as string) string {
	switch as {
	case "full":
		return "full"
	case "read":
		return "k"
	case "wrong":
		return "not-a-key"
	}
	return ""
}

func TestContractCases(t *testing.T) {
	cases, _ := loadContractCases(t)
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			f := newFakeTAB(t)
			g := testGateway(t, f)
			if c.Settings.ListingTTLMs > 0 {
				tabOf(g).listingTTL = time.Duration(c.Settings.ListingTTLMs) * time.Millisecond
			}
			if c.Settings.MinRefetchMs > 0 {
				old := gwMinRefetch
				gwMinRefetch = time.Duration(c.Settings.MinRefetchMs) * time.Millisecond
				t.Cleanup(func() { gwMinRefetch = old })
			}
			h := testHub(g)
			h.cacheOnly = c.Settings.CacheOnly
			srv := httptest.NewServer(h.Handler())
			t.Cleanup(srv.Close)

			do := func(r contractRequest, as string) *http.Response {
				method := r.Method
				if method == "" {
					method = "GET"
				}
				req, _ := http.NewRequest(method, srv.URL+strings.ReplaceAll(r.Path, "{today}", today()), nil)
				if k := contractKey(as); k != "" {
					req.Header.Set("x-gateway-key", k)
				}
				for k, v := range r.Headers {
					req.Header.Set(k, v)
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				return resp
			}
			for _, s := range c.Setup {
				switch {
				case s.Get != nil:
					resp := do(*s.Get, s.As)
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
				case s.UpstreamStatus != 0:
					f.setStatus(s.UpstreamStatus)
				case s.WaitMs > 0:
					time.Sleep(time.Duration(s.WaitMs) * time.Millisecond)
				}
			}
			resp := do(c.Request, c.As)
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			want := c.Response
			if resp.StatusCode != want.Status {
				t.Fatalf("status %d, want %d (body %s)", resp.StatusCode, want.Status, body)
			}
			for k, v := range want.Headers {
				if !headerMatches(v, resp.Header.Get(k)) {
					t.Errorf("header %s = %q, want %s", k, resp.Header.Get(k), v)
				}
			}
			for _, k := range want.Absent {
				if v := resp.Header.Get(k); v != "" {
					t.Errorf("header %s = %q, want it absent", k, v)
				}
			}
			switch {
			case want.Text != nil:
				if string(body) != *want.Text {
					t.Errorf("body %q, want %q", body, *want.Text)
				}
			case len(want.Body) > 0:
				var got, exp any
				if err := json.Unmarshal(body, &got); err != nil {
					t.Fatalf("body is not JSON: %s", body)
				}
				_ = json.Unmarshal(want.Body, &exp)
				if !reflect.DeepEqual(got, exp) {
					t.Errorf("body %s, want %s", body, want.Body)
				}
			}
			if len(want.Keys) > 0 {
				var got map[string]any
				if err := json.Unmarshal(body, &got); err != nil {
					t.Fatalf("body is not a JSON object: %s", body)
				}
				for _, k := range want.Keys {
					if _, ok := got[k]; !ok {
						t.Errorf("body has no %q: %s", k, body)
					}
				}
			}
			if want.Error != "" {
				var got struct {
					Error string `json:"error"`
				}
				if err := json.Unmarshal(body, &got); err != nil || !strings.Contains(got.Error, want.Error) {
					t.Errorf("body %s, want an error holding %q", body, want.Error)
				}
			}
		})
	}
}

// contractDigest is the hash of every case file, in name order, each preceded by its path: what contract/DIGEST holds (contract/digest.sh makes the same).
func contractDigest(t *testing.T) string {
	t.Helper()
	_, files := loadContractCases(t)
	h := sha256.New()
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		h.Write([]byte(strings.TrimPrefix(filepath.ToSlash(f), "contract/") + "\n"))
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// A change to a case without a new DIGEST (and so a deliberate decision about VERSION) fails here, so the contract can't drift quietly.
func TestContractDigestMatchesTheCases(t *testing.T) {
	want, err := os.ReadFile("contract/DIGEST")
	if err != nil {
		t.Fatal(err)
	}
	if got := contractDigest(t); strings.TrimSpace(string(want)) != got {
		t.Fatalf("the cases changed: contract/DIGEST is %s, the cases hash to %s.\nIf the change is meant, run contract/digest.sh > contract/DIGEST and change contract/VERSION (a new case or header: minor; a changed or removed one: major); see contract/README.md", strings.TrimSpace(string(want)), got)
	}
	v, err := os.ReadFile("contract/VERSION")
	if err != nil || !regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+\n?$`).Match(v) {
		t.Fatalf("contract/VERSION is not a version: %q %v", v, err)
	}
}

func TestContractCaseNamesAreTheFileNames(t *testing.T) {
	cases, files := loadContractCases(t)
	seen := map[string]bool{}
	for i, c := range cases {
		base := strings.TrimSuffix(filepath.Base(files[i]), ".json")
		if base != c.Name || seen[c.Name] {
			t.Errorf("%s: the case is named %q (names are the file's name, and unique)", files[i], c.Name)
		}
		seen[c.Name] = true
	}
}
