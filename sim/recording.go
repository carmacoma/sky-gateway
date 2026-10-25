package main

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// This reads the folder the graphics server writes when it talks to the live TAB API (server/recording): one gzipped file per response,
// api/<hash of the URL>.json.gz, holding the URL, when it was saved and the body. Reading only; the sim has no dependency on the server's module.

type recordedEntry struct {
	URL     string          `json:"url"`
	SavedAt time.Time       `json:"savedAt"`
	Body    json.RawMessage `json:"body"`
}

// canonicalParts is the key responses are matched on: the escaped path plus the query with its keys sorted (the host is ignored).
func canonicalParts(escapedPath, rawQuery string) string {
	q, err := url.ParseQuery(rawQuery)
	if err != nil || len(q) == 0 {
		return escapedPath
	}
	return escapedPath + "?" + q.Encode() // Encode sorts by key
}

// readRecording reads every saved response in dir. A file instead of a folder is read as a crawl (scripts: `server crawl`, one JSON object per
// line in gzip members: url, status, fetchedAt, body), so any crawl of the TAB API can drive the simulator.
func readRecording(dir string) ([]recordedEntry, error) {
	if strings.Contains(dir, ",") { // several crawls of one day: their answers in the order they were saved, so the latest of each wins
		var out []recordedEntry
		for _, f := range strings.Split(dir, ",") {
			e, err := readRecording(strings.TrimSpace(f))
			if err != nil {
				return out, err
			}
			out = append(out, e...)
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].SavedAt.Before(out[j].SavedAt) })
		return out, nil
	}
	if fi, err := os.Stat(dir); err == nil && !fi.IsDir() {
		return readCrawl(dir)
	}
	files, err := filepath.Glob(filepath.Join(dir, "api", "*.json.gz"))
	if err != nil {
		return nil, err
	}
	out := make([]recordedEntry, 0, len(files))
	for _, f := range files {
		e, err := readGz(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		out = append(out, e)
	}
	return out, nil
}

func readGz(path string) (recordedEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return recordedEntry{}, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return recordedEntry{}, err
	}
	defer zr.Close()
	b, err := io.ReadAll(zr)
	if err != nil {
		return recordedEntry{}, err
	}
	var e recordedEntry
	return e, json.Unmarshal(b, &e)
}

func readCrawl(file string) ([]recordedEntry, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f) // reads every member
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	dec := json.NewDecoder(zr)
	var out []recordedEntry
	for {
		var r struct {
			URL       string          `json:"url"`
			Status    int             `json:"status"`
			FetchedAt time.Time       `json:"fetchedAt"`
			Body      json.RawMessage `json:"body"`
		}
		if err := dec.Decode(&r); err != nil {
			if err == io.EOF {
				return out, nil
			}
			return out, fmt.Errorf("%s: %w (read %d answers)", file, err, len(out))
		}
		if r.Status == 200 && len(r.Body) > 0 && json.Valid(r.Body) {
			out = append(out, recordedEntry{URL: r.URL, SavedAt: r.FetchedAt, Body: r.Body})
		}
	}
}
