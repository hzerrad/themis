package store

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestRiverLogMovesJobCountsToDebug(t *testing.T) {
	for _, level := range []slog.Level{slog.LevelInfo, slog.LevelDebug} {
		var out bytes.Buffer
		log := slog.New(riverLog{slog.NewTextHandler(&out, &slog.HandlerOptions{Level: level})}).With("component", "river")
		log.Info("producer: Producer job counts", "queue", "default")
		log.Info("producer: Started")
		got := out.String()
		if !strings.Contains(got, "Started") {
			t.Errorf("at %s, the other line is gone: %q", level, got)
		}
		counts := strings.Contains(got, "level=DEBUG") && strings.Contains(got, "job counts")
		if counts != (level == slog.LevelDebug) || strings.Contains(got, "level=INFO msg=\"producer: Producer job counts") {
			t.Errorf("at %s, the job counts are logged as %q", level, got)
		}
	}
}
