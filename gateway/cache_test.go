package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFileStoreRoundTrip(t *testing.T) {
	s := &fileStore{dir: t.TempDir()}
	u := "https://x.example/v1/tab-info-service/racing/dates/2026-10-17/meetings?jurisdiction=NSW"
	if _, _, err := s.Get(context.Background(), u); err == nil {
		t.Fatal("a miss should be an error")
	}
	if err := s.Put(context.Background(), u, []byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	body, at, err := s.Get(context.Background(), u)
	if err != nil || string(body) != `{"a":1}` {
		t.Fatalf("got %q, %v", body, err)
	}
	if time.Since(at) > time.Minute {
		t.Fatalf("stored at %s", at)
	}
	// The same page asked for with another query is another copy.
	if _, _, err := s.Get(context.Background(), strings.Replace(u, "NSW", "VIC", 1)); err == nil {
		t.Fatal("another jurisdiction should miss")
	}
	// No half-written file is left behind.
	entries, _ := os.ReadDir(s.dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".put-") {
			t.Fatalf("temporary file left: %s", e.Name())
		}
	}
}

func TestFileStoreLongKeysStayWithinAFileName(t *testing.T) {
	s := &fileStore{dir: t.TempDir()}
	long := "https://x.example/v1/" + strings.Repeat("segment/", 60) + "?jurisdiction=NSW"
	other := long + "&x=1"
	if err := s.Put(context.Background(), long, []byte("a")); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(context.Background(), other, []byte("b")); err != nil {
		t.Fatal(err)
	}
	if len(filepath.Base(s.path(long))) > 200 {
		t.Fatalf("file name is %d long", len(filepath.Base(s.path(long))))
	}
	a, _, _ := s.Get(context.Background(), long)
	b, _, _ := s.Get(context.Background(), other)
	if string(a) != "a" || string(b) != "b" {
		t.Fatalf("two long keys clashed: %q %q", a, b)
	}
}

func TestFileStoreSweepByAgeAndSize(t *testing.T) {
	s := &fileStore{dir: t.TempDir()}
	put := func(name string, size int, age time.Duration) {
		u := "https://x.example/v1/" + name
		if err := s.Put(context.Background(), u, []byte(strings.Repeat("z", size))); err != nil {
			t.Fatal(err)
		}
		past := time.Now().Add(-age)
		if err := os.Chtimes(s.path(u), past, past); err != nil {
			t.Fatal(err)
		}
	}
	has := func(name string) bool {
		_, err := os.Stat(s.path("https://x.example/v1/" + name))
		return err == nil
	}
	put("ancient", 10, 30*24*time.Hour)
	put("old", 10, 2*time.Hour)
	put("new", 10, time.Minute)
	if n := s.Sweep(time.Now(), 24*time.Hour, 0); n != 1 || has("ancient") || !has("old") || !has("new") {
		t.Fatalf("by age: removed %d, ancient %v old %v new %v", n, has("ancient"), has("old"), has("new"))
	}
	// Incompressible data, so the sizes on disk are about the sizes put.
	sizeOf := func(name string) int64 {
		st, _ := os.Stat(s.path("https://x.example/v1/" + name))
		return st.Size()
	}
	limit := sizeOf("new") + sizeOf("old")/2
	if n := s.Sweep(time.Now(), 0, limit); n != 1 || has("old") || !has("new") {
		t.Fatalf("by size: removed %d, old %v new %v (the oldest goes first)", n, has("old"), has("new"))
	}
}
