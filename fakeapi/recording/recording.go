// Package recording saves the TAB API's raw responses to disk, keyed by the
// URL they came from, and reads them back. The server writes a recording
// whenever it talks to the live API; the fake API (../fakeapi) and the
// server's fixture mode replay it, so everything can run without the internet.
//
// Each response is one gzipped JSON file, api/<hash of the URL>.json.gz, holding
// the URL, when it was saved and the response body. The newest meetings list is
// also kept as meetings-latest.json.gz so fixture mode can find it quickly.
package recording

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Entry is one saved response.
type Entry struct {
	URL     string          `json:"url"`
	SavedAt time.Time       `json:"savedAt"`
	Body    json.RawMessage `json:"body"`
}

// Store is a recording folder.
type Store struct{ Dir string }

const latestMeetings = "meetings-latest.json.gz"

// Canonical turns a URL (or just a path and query) into the key responses are
// matched on: the escaped path plus the query with its keys sorted. The host is
// ignored, so a recording made against the real API replays from the fake one.
func Canonical(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return CanonicalParts(u.EscapedPath(), u.RawQuery)
}

// CanonicalParts is Canonical for a path and a raw query string.
func CanonicalParts(escapedPath, rawQuery string) string {
	q, err := url.ParseQuery(rawQuery)
	if err != nil || len(q) == 0 {
		return escapedPath
	}
	return escapedPath + "?" + q.Encode() // Encode sorts by key
}

// IsMeetingsList reports whether a URL is a day's meetings list.
func IsMeetingsList(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && strings.HasSuffix(strings.TrimRight(u.EscapedPath(), "/"), "/meetings")
}

func (s *Store) file(canonical string) string {
	sum := sha256.Sum256([]byte(canonical))
	return filepath.Join(s.Dir, "api", hex.EncodeToString(sum[:12])+".json.gz")
}

// Save writes one response. A body that isn't JSON is not saved.
func (s *Store) Save(rawURL string, body []byte) error {
	if !json.Valid(body) {
		return errors.New("response is not JSON")
	}
	e := Entry{URL: rawURL, SavedAt: time.Now().UTC(), Body: body}
	if err := writeGz(s.file(Canonical(rawURL)), e); err != nil {
		return err
	}
	if IsMeetingsList(rawURL) {
		return writeGz(filepath.Join(s.Dir, latestMeetings), e)
	}
	return nil
}

// Get reads the saved response for a URL.
func (s *Store) Get(rawURL string) (Entry, bool) {
	e, err := readGz(s.file(Canonical(rawURL)))
	return e, err == nil
}

// LatestMeetings is the most recently saved meetings list.
func (s *Store) LatestMeetings() (Entry, bool) {
	e, err := readGz(filepath.Join(s.Dir, latestMeetings))
	return e, err == nil
}

// All reads every saved response.
func (s *Store) All() ([]Entry, error) {
	files, err := filepath.Glob(filepath.Join(s.Dir, "api", "*.json.gz"))
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(files))
	for _, f := range files {
		e, err := readGz(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		out = append(out, e)
	}
	return out, nil
}

func writeGz(path string, e Entry) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if err := json.NewEncoder(zw).Encode(e); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	// Write beside the target and rename, so a reader never sees half a file.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readGz(path string) (Entry, error) {
	f, err := os.Open(path)
	if err != nil {
		return Entry{}, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return Entry{}, err
	}
	defer zr.Close()
	b, err := io.ReadAll(zr)
	if err != nil {
		return Entry{}, err
	}
	var e Entry
	return e, json.Unmarshal(b, &e)
}
