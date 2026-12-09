package store

import (
	"context"
	"log/slog"
	"strings"
)

// riverLog is River's logger with its routine lines moved to debug: each
// producer logs its job counts every few seconds at info, which buries the
// lines an operator reads.
type riverLog struct{ slog.Handler }

// routine says whether River logs msg as a matter of course.
func routine(msg string) bool { return strings.HasSuffix(msg, ": Producer job counts") }

func (h riverLog) Handle(ctx context.Context, r slog.Record) error {
	if r.Level == slog.LevelInfo && routine(r.Message) {
		if !h.Enabled(ctx, slog.LevelDebug) {
			return nil
		}
		r.Level = slog.LevelDebug
	}
	return h.Handler.Handle(ctx, r)
}

func (h riverLog) WithAttrs(attrs []slog.Attr) slog.Handler {
	return riverLog{h.Handler.WithAttrs(attrs)}
}

func (h riverLog) WithGroup(name string) slog.Handler { return riverLog{h.Handler.WithGroup(name)} }
