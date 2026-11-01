package main

import (
	"log/slog"
	"os"
	"strings"
)

// setupLogging makes structured logging (log/slog, key=value text on stderr) the default for this process (Brendan, 2026-11-01: "I am happy for log structure
// changes despite historical logs already existing"). The log stays the record of what went on air, so a line keeps every value as an attribute; anything still
// written with the log package comes out through the same handler. LOG_LEVEL (debug, info, warn or error; default info) sets how much is written.
// The same file is in each main package (server, server/fakeapi, server/cmd/natspass, gateway, caspar, sim): they share no code, so it is copied.
func setupLogging() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: logLevel(os.Getenv("LOG_LEVEL"))})))
}

// logLevel reads LOG_LEVEL; anything it does not know is info.
func logLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// fatal logs an error and ends the process, as log.Fatalf did.
func fatal(msg string, args ...any) {
	slog.Error(msg, args...)
	os.Exit(1)
}
