package log

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestParseLevel(t *testing.T) {
	cases := map[string]slog.Level{
		"debug": slog.LevelDebug, "info": slog.LevelInfo, "warn": slog.LevelWarn,
		"warning": slog.LevelWarn, "error": slog.LevelError, "": slog.LevelInfo, "bogus": slog.LevelInfo,
	}
	for in, want := range cases {
		if got := ParseLevel(in); got != want {
			t.Errorf("ParseLevel(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestParseLevelStrict(t *testing.T) {
	cases := []struct {
		in     string
		want   slog.Level
		wantOK bool
	}{
		{"info", slog.LevelInfo, true},
		{"warn", slog.LevelWarn, true},
		{"error", slog.LevelError, true},
		{"debug", slog.LevelDebug, true},
		{"", slog.LevelInfo, false},
		{"bogus", slog.LevelInfo, false},
	}
	for _, c := range cases {
		got, ok := ParseLevelStrict(c.in)
		if got != c.want || ok != c.wantOK {
			t.Errorf("ParseLevelStrict(%q) = (%v, %v), want (%v, %v)", c.in, got, ok, c.want, c.wantOK)
		}
	}
}

// An INFO record reaches the primary (info) sink but NOT the MinLevel(warn)
// secondary sink; a WARN record reaches both. This is the exact
// multi-handler the telemetry node builds (stderr + a warn-gated OTLP
// bridge).
func TestMinLevelGatesSecondarySink(t *testing.T) {
	var primary, secondary bytes.Buffer
	h := slog.NewMultiHandler(
		slog.NewTextHandler(&primary, &slog.HandlerOptions{Level: slog.LevelInfo}),
		MinLevel(slog.NewTextHandler(&secondary, &slog.HandlerOptions{Level: slog.LevelDebug}), slog.LevelWarn),
	)
	l := slog.New(h)
	l.Info("an-info-line")
	l.Warn("a-warn-line")

	if !strings.Contains(primary.String(), "an-info-line") || !strings.Contains(primary.String(), "a-warn-line") {
		t.Fatalf("primary missing records: %q", primary.String())
	}
	if strings.Contains(secondary.String(), "an-info-line") {
		t.Fatalf("secondary sink got an INFO record (gate broken): %q", secondary.String())
	}
	if !strings.Contains(secondary.String(), "a-warn-line") {
		t.Fatalf("secondary sink missed the WARN record: %q", secondary.String())
	}
}
