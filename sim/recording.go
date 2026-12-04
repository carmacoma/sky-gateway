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

// This reads what the TAB API said, in the three forms it is kept in. Reading only; the sim has no dependency on the server's or the gateway's module.
//
//   - The folder the graphics server writes when it talks to the live TAB API (server/recording): one gzipped file per response, api/<hash of the URL>.json.gz,
//     holding the URL, when it was saved and the body.
//   - A crawl file (`server crawl`): JSON lines in gzip members, each with url, status, fetchedAt and body.
//   - The gateway's own recording (GATEWAY_RECORD, gateway/record.go): a folder of <upstream>-<day>.jsonl.gz, a JSON line for each request with upstream, url, status,
//     at and body, and failures and other upstreams' answers in it too. Only the tab files and the tab lines of a file are used, and a line is the answer as TAB
//     sent it (the gateway records below its own rewriting of links), so the sim rewrites it as it does any other.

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

// readRecording reads every saved response in dir: a folder (the server's api/ files, and the gateway's tab-*.jsonl.gz files, whichever it holds), or a file, which is
// read as a crawl or a gateway day (the two are told apart by their lines, readCrawl), so any crawl of the TAB API or day of the gateway's recording can drive the
// simulator. Several, separated by commas, are read in the order they were saved.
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
	// The gateway's recording: a file for each day of TAB, appended to as the day goes (a crash leaves what was written), read oldest first.
	days, err := filepath.Glob(filepath.Join(dir, "tab-*.jsonl.gz"))
	if err != nil {
		return nil, err
	}
	sort.Strings(days) // the day is in the name, and a day's file is written in the order of its requests
	var fromGateway []recordedEntry
	for _, f := range days {
		e, err := readCrawl(f)
		fromGateway = append(fromGateway, e...) // what was read before an error is kept, as for a crawl
		if err != nil {
			return append(out, fromGateway...), err
		}
	}
	return append(out, fromGateway...), nil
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
			FetchedAt time.Time       `json:"fetchedAt"` // a crawl
			At        time.Time       `json:"at"`        // the gateway's recording, which also says which upstream asked
			Upstream  string          `json:"upstream"`
			Body      json.RawMessage `json:"body"`
		}
		if err := dec.Decode(&r); err != nil {
			if err == io.EOF {
				return out, nil
			}
			return out, fmt.Errorf("%s: %w (read %d answers)", file, err, len(out))
		}
		if r.Upstream != "" && r.Upstream != "tab" {
			continue // a gateway file of another upstream (the sim makes the others from TAB's day)
		}
		if r.Status == 200 && len(r.Body) > 0 && json.Valid(r.Body) {
			at := r.FetchedAt
			if at.IsZero() {
				at = r.At
			}
			out = append(out, recordedEntry{URL: r.URL, SavedAt: at, Body: r.Body})
		}
	}
}
