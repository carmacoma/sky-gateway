package main

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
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

// readRecording reads every saved response in dir.
func readRecording(dir string) ([]recordedEntry, error) {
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
