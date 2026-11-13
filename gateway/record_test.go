package main

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// readRecording reads a recording file the way `zcat file | jq` does: every gzip block, every line.
func readRecording(t *testing.T, path string) []recordLine {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f) // multistream: reads block after block
	if err != nil {
		t.Fatal(err)
	}
	var out []recordLine
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var l recordLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("a line that is not JSON: %s", sc.Text())
		}
		out = append(out, l)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func testRecorder(t *testing.T, only []string, maxMB int, store *s3Store) (*Recorder, string) {
	t.Helper()
	dir := t.TempDir()
	r, err := NewRecorder(dir, only, 7, maxMB, store, time.Minute)
	if err != nil || r == nil {
		t.Fatal(err)
	}
	return r, dir
}

// Off without a folder; with one, each request is a line in its upstream's file for the day: JSON answers as JSON, other text as text, a picture only by its size,
// and a request that got no answer with status 0 and the error.
func TestRecorderWritesEachRequest(t *testing.T) {
	if r, err := NewRecorder("", nil, 7, 10, nil, 0); r != nil || err != nil {
		t.Fatal("no folder: no recorder")
	}
	var none *Recorder
	none.Record("tab", "x", time.Now(), 200, "", nil, nil) // a nil recorder does nothing
	r, dir := testRecorder(t, nil, 10, nil)
	sent := time.Date(2026, 11, 13, 4, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return sent.Add(120 * time.Millisecond) }
	r.Record("tab", "https://api.beta.tab.com.au/v1/x", sent, 200, "application/json", []byte(`{"meetings":[1,2]}`), nil)
	r.Record("tab", "https://api.beta.tab.com.au/v1/y", sent, 503, "text/plain", []byte("Service Unavailable"), nil)
	r.Record("silks", "https://silks.example/JC1.png", sent, 200, "image/png", []byte{0x89, 'P', 'N', 'G', 0xff, 0xfe}, nil)
	r.Record("tab", "https://api.beta.tab.com.au/v1/z", sent, 0, "", nil, errors.New("dial tcp: timeout"))

	tab := readRecording(t, filepath.Join(dir, "tab-2026-11-13.jsonl.gz"))
	if len(tab) != 3 {
		t.Fatalf("tab lines %+v", tab)
	}
	if tab[0].At != "2026-11-13T04:00:00Z" || tab[0].Status != 200 || tab[0].Ms != 120 || string(tab[0].Body) != `{"meetings":[1,2]}` || tab[0].Bytes != 18 || tab[0].Upstream != "tab" {
		t.Errorf("a JSON answer %+v", tab[0])
	}
	if tab[1].Status != 503 || tab[1].Text != "Service Unavailable" || tab[1].Body != nil {
		t.Errorf("a text answer %+v", tab[1])
	}
	if tab[2].Status != 0 || tab[2].Error != "dial tcp: timeout" {
		t.Errorf("no answer %+v", tab[2])
	}
	silks := readRecording(t, filepath.Join(dir, "silks-2026-11-13.jsonl.gz"))
	if len(silks) != 1 || silks[0].Bytes != 6 || silks[0].Body != nil || silks[0].Text != "" || silks[0].ContentType != "image/png" {
		t.Errorf("a picture: its size only %+v", silks)
	}
	if counts, failed := r.Recorded(); counts["tab"] != 3 || counts["silks"] != 1 || failed != 0 {
		t.Errorf("counts %v failed %d", counts, failed)
	}
}

// GATEWAY_RECORD_UPSTREAMS records only the upstreams it names.
func TestRecorderOnlyTheNamedUpstreams(t *testing.T) {
	r, dir := testRecorder(t, []string{" DigiAPI", "ras"}, 10, nil)
	r.Record("tab", "u", time.Now(), 200, "", []byte(`{}`), nil)
	r.Record("digiapi", "u", time.Now(), 200, "", []byte(`{}`), nil)
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(files) != 1 || !strings.HasPrefix(filepath.Base(files[0]), "digiapi-") {
		t.Errorf("files %v", files)
	}
}

// The engine records what it sends to the upstream and nothing it serves from the cache; each try of a failing request is a line.
func TestEngineRecordsWhatItAsks(t *testing.T) {
	f := newFakeTAB(t)
	g := testGateway(t, f)
	r, dir := testRecorder(t, nil, 10, nil)
	g.SetRecorder(r)
	u := tabOf(g).root + today() + "/meetings"
	for i := 0; i < 3; i++ {
		if _, err := g.Get(context.Background(), u, 0, false); err != nil {
			t.Fatal(err)
		}
	}
	f.setStatus(500)
	_, _ = g.Get(context.Background(), u+"?x=1", 0, false)
	lines := readRecording(t, filepath.Join(dir, "tab-"+time.Now().UTC().Format("2006-01-02")+".jsonl.gz"))
	if len(lines) != 4 || lines[0].URL != u || lines[0].Status != 200 || lines[1].Status != 500 || lines[3].Status != 500 {
		t.Fatalf("recorded %d lines %+v: want the one fetch and the three tries of the failing one", len(lines), lines)
	}
	if f.hits.Load() != 4 {
		t.Errorf("the API was asked %d times", f.hits.Load())
	}
}

// A recording holds no credential: the bearer token goes in a header, which is not recorded.
func TestRecordingHoldsNoToken(t *testing.T) {
	const token = "secret-token-0123456789"
	var sawToken bool
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawToken = r.Header.Get("Authorization") == "Bearer "+token
		_, _ = w.Write([]byte(`{"data":{"race":null}}`))
	}))
	defer api.Close()
	up := newRasUpstream(api.URL+"/query", 30*time.Second, 5, newRasAuth(token, "", "", ""))
	g := NewEngine(up, &memStore{})
	r, dir := testRecorder(t, nil, 10, nil)
	g.SetRecorder(r)
	u, _, _ := up.Resolve("/race", "id=cmFzOjE6UmFjZTo0MTA1MzAw", ScopeFull, time.Now())
	if _, err := g.Get(context.Background(), u, 0, false); err != nil || !sawToken {
		t.Fatalf("%v, token sent %v", err, sawToken)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "ras-"+time.Now().UTC().Format("2006-01-02")+".jsonl.gz"))
	zr, _ := gzip.NewReader(strings.NewReader(string(b)))
	all, _ := io.ReadAll(zr)
	if len(all) == 0 || strings.Contains(string(all), token) {
		t.Errorf("the recording (%d bytes) holds the token", len(all))
	}
}

// Past GATEWAY_RECORD_MAX_MB recording pauses; a sweep that removes the old files lets it go on. Files older than the days kept are removed.
func TestRecorderLimits(t *testing.T) {
	r, dir := testRecorder(t, nil, 1, nil)
	now := time.Date(2026, 11, 13, 4, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }
	old := filepath.Join(dir, "tab-2026-11-01.jsonl.gz") // older than the 7 days kept
	if err := os.WriteFile(old, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(dir, "tab-2026-11-12.jsonl.gz") // yesterday, and more than the megabyte
	if err := os.WriteFile(big, make([]byte, 1<<20+100), 0o644); err != nil {
		t.Fatal(err)
	}
	r.sweep()
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("a file older than the days kept should go")
	}
	r.mu.Lock()
	r.size = 1 << 20 // as if yesterday's file were all of it
	r.mu.Unlock()
	r.Record("tab", "u", now, 200, "", []byte(`{"a":1}`), nil)
	if _, err := os.Stat(filepath.Join(dir, "tab-2026-11-13.jsonl.gz")); !os.IsNotExist(err) || !r.full {
		t.Fatal("over the limit, nothing is written")
	}
	r.sweep() // over the limit: yesterday's file goes (never today's)
	r.Record("tab", "u", now, 200, "", []byte(`{"a":1}`), nil)
	if len(readRecording(t, filepath.Join(dir, "tab-2026-11-13.jsonl.gz"))) != 1 || r.full {
		t.Error("with room again, recording goes on")
	}
}

// fakeS3 keeps what is put; fail makes it answer 500.
type fakeS3 struct {
	mu   sync.Mutex
	puts map[string][]byte
	fail bool
}

func newFakeS3(t *testing.T) (*fakeS3, *s3Store) {
	f := &fakeS3{puts: map[string][]byte{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Method != http.MethodPut || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") || f.fail {
			w.WriteHeader(500)
			return
		}
		b, _ := io.ReadAll(r.Body)
		f.puts[strings.TrimPrefix(r.URL.Path, "/bucket/")] = b
	}))
	t.Cleanup(srv.Close)
	return f, newS3Store(srv.URL, "bucket", "us-east-1", "access", "secret")
}

// With the object store: a day that is over is put whole and removed here; today's is put as a snapshot and kept, and put again only when it has grown; a store
// that is down keeps everything for the next pass.
func TestRecorderPutsTheFilesInTheStore(t *testing.T) {
	s3, store := newFakeS3(t)
	r, dir := testRecorder(t, nil, 10, store)
	now := time.Date(2026, 11, 13, 4, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }
	r.Record("tab", "u1", now.Add(-24*time.Hour), 200, "", []byte(`{"day":"yesterday"}`), nil)
	r.Record("tab", "u2", now, 200, "", []byte(`{"day":"today"}`), nil)

	s3.fail = true
	if n := r.upload(context.Background()); n != 0 {
		t.Fatalf("a store that is down took %d", n)
	}
	if files, _ := filepath.Glob(filepath.Join(dir, "*")); len(files) != 2 {
		t.Fatalf("nothing is removed while the store is down: %v", files)
	}
	s3.fail = false
	if n := r.upload(context.Background()); n != 2 {
		t.Fatalf("put %d, want yesterday's and today's", n)
	}
	if _, err := os.Stat(filepath.Join(dir, "tab-2026-11-12.jsonl.gz")); !os.IsNotExist(err) {
		t.Error("yesterday's file should be gone once the store has it")
	}
	if _, err := os.Stat(filepath.Join(dir, "tab-2026-11-13.jsonl.gz")); err != nil {
		t.Error("today's file stays: it is still being written")
	}
	put := s3.puts["archive/gateway/tab-2026-11-12.jsonl.gz"]
	zr, err := gzip.NewReader(strings.NewReader(string(put)))
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(zr); !strings.Contains(string(b), `"yesterday"`) {
		t.Errorf("the store has %s", b)
	}
	if n := r.upload(context.Background()); n != 0 {
		t.Errorf("today's file has not grown: put again %d times", n)
	}
	r.Record("tab", "u3", now, 200, "", []byte(`{"more":1}`), nil)
	if n := r.upload(context.Background()); n != 1 || !strings.Contains(gunzipString(t, s3.puts["archive/gateway/tab-2026-11-13.jsonl.gz"]), `"more"`) {
		t.Errorf("today's file grew: put %d", n)
	}
}

func gunzipString(t *testing.T, b []byte) string {
	t.Helper()
	zr, err := gzip.NewReader(strings.NewReader(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(zr)
	return string(out)
}
