package log

import (
	"context"
	"log/slog"
	"strings"
)

// ParseLevelStrict maps a level name to a slog.Level, reporting ok=false for
// empty or unrecognized input so callers can choose their own fallback.
// Accepts "debug", "info", "warn"/"warning", "error".
func ParseLevelStrict(s string) (slog.Level, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug, true
	case "info":
		return slog.LevelInfo, true
	case "warn", "warning":
		return slog.LevelWarn, true
	case "error":
		return slog.LevelError, true
	default:
		return slog.LevelInfo, false
	}
}

// ParseLevel maps a level name to a slog.Level. Unknown/empty → LevelInfo,
// matching Init's lenient stderr default. Use ParseLevelStrict to distinguish
// an explicit level from an unrecognized one.
func ParseLevel(s string) slog.Level {
	lv, _ := ParseLevelStrict(s)
	return lv
}

// MinLevel returns a slog.Handler that drops records below min and delegates
// the rest to h. Used to send only high-severity records to a secondary sink
// (e.g. an OTLP log exporter) while a primary sink keeps a lower threshold.
func MinLevel(h slog.Handler, min slog.Level) slog.Handler {
	return minLevel{h: h, min: min}
}

type minLevel struct {
	h   slog.Handler
	min slog.Level
}

func (m minLevel) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= m.min && m.h.Enabled(ctx, l)
}
func (m minLevel) Handle(ctx context.Context, r slog.Record) error { return m.h.Handle(ctx, r) }
func (m minLevel) WithAttrs(as []slog.Attr) slog.Handler {
	return minLevel{h: m.h.WithAttrs(as), min: m.min}
}
func (m minLevel) WithGroup(n string) slog.Handler { return minLevel{h: m.h.WithGroup(n), min: m.min} }
