package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// BlobStore is where an Engine keeps its copies between restarts.
type BlobStore interface {
	Put(ctx context.Context, u string, body []byte) error
	Get(ctx context.Context, u string) ([]byte, time.Time, error)
}

var keyUnsafe = regexp.MustCompile(`[^A-Za-z0-9_=-]+`)

// cacheKey turns a URL into a readable key, e.g.
// v1.tab-info-service.racing.dates.2026-10-07.meetings.R.RKE.races.1.jurisdiction=NSW
func cacheKey(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return strings.Trim(keyUnsafe.ReplaceAllString(u, "."), ".")
	}
	return strings.Trim(keyUnsafe.ReplaceAllString(p.Path+"."+p.Query().Encode(), "."), ".")
}

// fileStore keeps each copy as one gzipped file in a folder, named by the URL's cache key. It is the gateway's own persistent cache (it needs no
// database and survives restarts with its folder). The file's modified time is when the copy was fetched.
type fileStore struct{ dir string }

const maxFileName = 150 // longer keys end in a hash of the whole key, so the name stays within what file systems allow

func (s *fileStore) path(u string) string {
	k := cacheKey(u)
	if len(k) > maxFileName {
		sum := sha256.Sum256([]byte(k))
		k = k[:maxFileName-17] + "~" + hex.EncodeToString(sum[:8])
	}
	return filepath.Join(s.dir, k+".json.gz")
}

func (s *fileStore) Put(_ context.Context, u string, body []byte) error {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(body); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, ".put-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(buf.Bytes())
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(tmp.Name())
		return errors.Join(werr, cerr)
	}
	return os.Rename(tmp.Name(), s.path(u)) // a reader never sees half a file
}

func (s *fileStore) Get(_ context.Context, u string) ([]byte, time.Time, error) {
	f, err := os.Open(s.path(u))
	if err != nil {
		return nil, time.Time{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, time.Time{}, err
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, time.Time{}, err
	}
	body, err := io.ReadAll(zr)
	return body, st.ModTime(), err
}

// Sweep deletes copies not rewritten for maxAge, then the oldest until what is left fits in maxBytes (0 turns a limit off). It returns how
// many files it removed.
func (s *fileStore) Sweep(now time.Time, maxAge time.Duration, maxBytes int64) int {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return 0
	}
	type file struct {
		path string
		at   time.Time
		size int64
	}
	var files []file
	var total int64
	removed := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json.gz") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		p := filepath.Join(s.dir, e.Name())
		if maxAge > 0 && now.Sub(info.ModTime()) > maxAge {
			if os.Remove(p) == nil {
				removed++
			}
			continue
		}
		files = append(files, file{p, info.ModTime(), info.Size()})
		total += info.Size()
	}
	if maxBytes > 0 && total > maxBytes {
		sort.Slice(files, func(i, j int) bool { return files[i].at.Before(files[j].at) })
		for _, f := range files {
			if total <= maxBytes {
				break
			}
			if os.Remove(f.path) == nil {
				total -= f.size
				removed++
			}
		}
	}
	if removed > 0 {
		slog.Info("cache: removed old copies", "dir", s.dir, "removed", removed)
	}
	return removed
}
