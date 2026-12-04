package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Recording (docs/EGRESS-GATEWAY.md, "Recording"; GATEWAY_RECORD=<folder>): every request the gateway sends to an outside API, and what came back, is written down,
// so a new API can be studied, fixtures made from real answers, the gateway's own behaviour measured (how often each upstream was really asked, design step 7) and a
// problem replayed. Off unless GATEWAY_RECORD is true (the data folder's record/) or names a folder. Answers served from the cache are not recorded: they are what was already recorded.
//
//   - One file for each upstream and day (UTC), <upstream>-<YYYY-MM-DD>.jsonl.gz: one JSON line a request (recordLine), each written as a gzip block of its own, so the
//     file can be appended to, a crash loses nothing already written, and `zcat file | jq` reads it whole.
//   - The answer is kept as JSON when it is JSON, as text when it is other text, and only its size when it is binary (a silk picture).
//   - Credentials are in headers, never in a URL (auth.go), and headers are not recorded, so a recording holds no secret.
//   - Limits: files older than GATEWAY_RECORD_DAYS (7) go, and past GATEWAY_RECORD_MAX_MB (2048) recording pauses (logged once) until the oldest files go.
//   - The object store (Brendan, 2026-11-12: "all files to be backed up or archived should live in there"): with S3_ENDPOINT, S3_BUCKET and both keys, a day that is
//     over is put in the bucket under archive/gateway/ and removed here once the store has it, and today's file is put there as a snapshot every
//     GATEWAY_RECORD_UPLOAD_MINUTES (15). A store that is down is tried again at the next pass.
type Recorder struct {
	dir      string
	only     map[string]bool // the upstreams recorded; empty: all
	keepDays int
	maxBytes int64
	store    *s3Store
	every    time.Duration
	now      func() time.Time

	mu      sync.Mutex
	size    int64 // what the folder holds, as of the last sweep plus what was written since
	full    bool  // over maxBytes: not recording until a sweep frees room
	counts  map[string]int64
	failed  int64
	warned  bool
	written map[string]bool // files written to since the last upload pass
}

// recordLine is one request to an upstream and its answer.
type recordLine struct {
	At          string          `json:"at"` // when the request was sent (RFC 3339, UTC)
	Upstream    string          `json:"upstream"`
	URL         string          `json:"url"`
	Status      int             `json:"status"` // the HTTP status; 0 when no answer came
	Ms          int64           `json:"ms"`     // how long until the answer was read
	Error       string          `json:"error,omitempty"`
	ContentType string          `json:"contentType,omitempty"`
	Bytes       int             `json:"bytes"`
	Body        json.RawMessage `json:"body,omitempty"` // the answer, when it is JSON
	Text        string          `json:"text,omitempty"` // the answer, when it is other text
}

const recordPrefix = "archive/gateway/"

var recordFileName = regexp.MustCompile(`^([a-z0-9]+)-(\d{4}-\d{2}-\d{2})\.jsonl\.gz$`)

// NewRecorder makes the folder and returns the recorder; nil when dir is empty (recording is off).
func NewRecorder(dir string, only []string, keepDays, maxMB int, store *s3Store, every time.Duration) (*Recorder, error) {
	if dir == "" {
		return nil, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	r := &Recorder{dir: dir, only: map[string]bool{}, keepDays: max(keepDays, 1), maxBytes: int64(max(maxMB, 1)) << 20, store: store, every: every,
		now: time.Now, counts: map[string]int64{}, written: map[string]bool{}}
	for _, u := range only {
		if u = strings.TrimSpace(strings.ToLower(u)); u != "" {
			r.only[u] = true
		}
	}
	if r.every <= 0 {
		r.every = 15 * time.Minute
	}
	r.sweep()
	return r, nil
}

// Record writes one request and its answer. It never fails the request: a write that fails is counted and logged once.
func (r *Recorder) Record(upstream, u string, sent time.Time, status int, contentType string, body []byte, reqErr error) {
	if r == nil || (len(r.only) > 0 && !r.only[upstream]) {
		return
	}
	line := recordLine{At: sent.UTC().Format(time.RFC3339Nano), Upstream: upstream, URL: u, Status: status, Ms: r.now().Sub(sent).Milliseconds(),
		ContentType: contentType, Bytes: len(body)}
	if reqErr != nil {
		line.Error = reqErr.Error()
	}
	switch {
	case len(body) == 0:
	case json.Valid(body):
		line.Body = body
	case utf8.Valid(body) && !strings.HasPrefix(contentType, "image/"):
		line.Text = string(body)
	}
	b, err := json.Marshal(line)
	if err != nil {
		return
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(append(b, '\n'))
	_ = zw.Close()

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.full || r.size+int64(gz.Len()) > r.maxBytes {
		if !r.full {
			r.full = true
			slog.Warn("recording paused: the folder is at GATEWAY_RECORD_MAX_MB; it goes on when older files are put in the store or expire", "dir", r.dir, "max_mb", r.maxBytes>>20)
		}
		return
	}
	name := upstream + "-" + sent.UTC().Format("2006-01-02") + ".jsonl.gz"
	f, err := os.OpenFile(filepath.Join(r.dir, name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err == nil {
		_, err = f.Write(gz.Bytes())
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		r.failed++
		if !r.warned {
			r.warned = true
			slog.Warn("recording: writing failed, further failures not logged", "dir", r.dir, "err", err)
		}
		return
	}
	r.size += int64(gz.Len())
	r.counts[upstream]++
	r.written[name] = true
}

// Recorded is how many requests have been recorded for each upstream, and how many writes failed.
func (r *Recorder) Recorded() (map[string]int64, int64) {
	if r == nil {
		return nil, 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]int64, len(r.counts))
	for k, v := range r.counts {
		out[k] = v
	}
	return out, r.failed
}

// Run sweeps the folder every hour and, with a store, puts the files in it every r.every, until ctx ends.
func (r *Recorder) Run(ctx context.Context) {
	if r == nil {
		return
	}
	slog.Info("recording every request to the outside APIs", "dir", r.dir, "keep_days", r.keepDays, "max_mb", r.maxBytes>>20, "to_store", r.store != nil)
	r.upload(ctx)
	sweep := time.NewTicker(time.Hour)
	defer sweep.Stop()
	up := time.NewTicker(r.every)
	defer up.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-sweep.C:
			r.sweep()
		case <-up.C:
			r.upload(ctx)
		}
	}
}

// recordFile is one file of the folder.
type recordFile struct {
	name, day string
	size      int64
}

func (r *Recorder) files() []recordFile {
	entries, _ := os.ReadDir(r.dir)
	var out []recordFile
	for _, e := range entries {
		m := recordFileName.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, recordFile{name: e.Name(), day: m[2], size: info.Size()})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].day < out[j].day || (out[i].day == out[j].day && out[i].name < out[j].name)
	})
	return out
}

// sweep removes the files older than keepDays, then the oldest days (never today's) while the folder is over maxBytes, and works out its size again.
func (r *Recorder) sweep() {
	r.mu.Lock()
	defer r.mu.Unlock()
	today := r.now().UTC().Format("2006-01-02")
	oldest := r.now().UTC().AddDate(0, 0, -r.keepDays).Format("2006-01-02")
	var total int64
	files := r.files()
	for _, f := range files {
		total += f.size
	}
	for _, f := range files {
		if f.day >= oldest && (total <= r.maxBytes || f.day >= today) {
			continue
		}
		if err := os.Remove(filepath.Join(r.dir, f.name)); err == nil {
			total -= f.size
			slog.Info("recording: removed an old file", "file", f.name, "day", f.day)
		}
	}
	r.size = total
	if r.full && total < r.maxBytes*9/10 {
		r.full = false
		slog.Info("recording goes on: there is room in the folder again", "dir", r.dir)
	}
}

// upload puts the files in the store: a day that is over whole, then removed here; today's as a snapshot of what it holds now.
func (r *Recorder) upload(ctx context.Context) int {
	if r == nil || r.store == nil {
		return 0
	}
	today := r.now().UTC().Format("2006-01-02")
	put := 0
	for _, f := range r.files() {
		key := recordPrefix + f.name
		body, err := r.read(f.name)
		if err != nil || len(body) == 0 {
			continue
		}
		if f.day >= today {
			r.mu.Lock()
			changed := r.written[f.name]
			delete(r.written, f.name)
			r.mu.Unlock()
			if !changed {
				continue // nothing new since the last snapshot
			}
		}
		cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		err = r.store.put(cctx, key, body, "application/gzip")
		cancel()
		if err != nil {
			slog.Warn("recording: putting a file in the store, trying again next pass", "key", key, "err", err)
			if f.day >= today {
				r.mu.Lock()
				r.written[f.name] = true
				r.mu.Unlock()
			}
			continue
		}
		put++
		if f.day < today {
			r.mu.Lock()
			if os.Remove(filepath.Join(r.dir, f.name)) == nil {
				r.size -= f.size
			}
			r.mu.Unlock()
		}
	}
	if put > 0 {
		slog.Info("recording: put in the object store", "objects", put, "prefix", recordPrefix)
	}
	return put
}

// read is a file's whole gzip blocks as they are now: the size is taken under the lock, so a block being written is not cut.
func (r *Recorder) read(name string) ([]byte, error) {
	r.mu.Lock()
	f, err := os.Open(filepath.Join(r.dir, name))
	if err != nil {
		r.mu.Unlock()
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	r.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(f, info.Size()))
}
