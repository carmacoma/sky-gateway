package main

import (
	"bytes"
	"html"
	"regexp"
	"strings"
)

var (
	htmlTitleRe = regexp.MustCompile(`(?is)<title[^>]*>\s*(.*?)\s*</title>`)
	htmlTagRe   = regexp.MustCompile(`(?s)<[^>]*>`)
	// edgeRefRe finds the reference an edge network's error page prints ("Reference #18.2a3b4c5d.1760493600.1b2c3d4e") once its HTML
	// entities are undone (the page writes it as "Reference&#32;&#35;18&#46;2a3b...").
	edgeRefRe = regexp.MustCompile(`(?i)reference\s*#\s*([0-9A-Za-z][0-9A-Za-z.\-_]*)`)
	spaceRe   = regexp.MustCompile(`\s+`)
)

// describeErrorBody is how a non-200 answer's body reads in a log line. A JSON or plain error is its first 200 bytes. An HTML error page,
// like the "Access Denied" page TAB's edge network sends to a client it will not serve, is its title and the reference number the page
// prints (the thing to quote to Tabcorp so they can find the rule that blocked the request); a page with no reference gives the start of
// its text instead. The whole page is mostly escaped markup and the reference sits at its end, so the first 200 bytes lost it.
func describeErrorBody(body []byte) string {
	if !bytes.Contains(bytes.ToLower(body[:min(len(body), 1024)]), []byte("<html")) {
		return string(bytes.TrimSpace(body[:min(len(body), 200)]))
	}
	page := html.UnescapeString(string(body[:min(len(body), 16<<10)]))
	title := ""
	if m := htmlTitleRe.FindStringSubmatch(page); m != nil {
		title = strings.TrimSpace(m[1])
	}
	if title == "" {
		title = "HTML error page"
	}
	if m := edgeRefRe.FindStringSubmatch(page); m != nil {
		return title + " (edge reference #" + m[1] + ")"
	}
	text := strings.TrimSpace(spaceRe.ReplaceAllString(htmlTagRe.ReplaceAllString(page, " "), " "))
	return title + " (no reference on the page: " + text[:min(len(text), 300)] + ")"
}
