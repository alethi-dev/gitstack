package update

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixedClock(ts time.Time) func() time.Time { return func() time.Time { return ts } }

const hosted = "https://gitstack.sh"

// serversPath is the servers.json beside a test's update-state file.
func serversPath(statePath string) string {
	return filepath.Join(filepath.Dir(statePath), "servers.json")
}

func TestParseNudge(t *testing.T) {
	cases := map[string]struct {
		disabled bool
		interval time.Duration
	}{
		"":        {false, DefaultInterval},
		"24h":     {false, 24 * time.Hour},
		"168h":    {false, 168 * time.Hour},
		"never":   {true, 0},
		"NEVER":   {true, 0},
		"garbage": {false, DefaultInterval},
		"0":       {true, 0},
	}
	for raw, want := range cases {
		got := ParseNudge(raw)
		if got.Disabled != want.disabled || (!want.disabled && got.Interval != want.interval) {
			t.Errorf("ParseNudge(%q) = %+v, want %+v", raw, got, want)
		}
	}
}

func TestNudgeFiresWhenBehind(t *testing.T) {
	var buf bytes.Buffer
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "state.json")
	maybeNudge(&buf, "0.2.0", hosted, "0.3.1", false, NudgeConfig{Interval: DefaultInterval}, fixedClock(now), path, serversPath(path))
	if !strings.Contains(buf.String(), "0.3.1") || !strings.Contains(buf.String(), "0.2.0") {
		t.Errorf("nudge missing versions: %q", buf.String())
	}
	if !strings.Contains(buf.String(), "What's new: https://gitstack.sh/changelog#gs-0.3.1\n") {
		t.Errorf("nudge missing the changelog link for the latest version: %q", buf.String())
	}
}

func TestChangelogURL(t *testing.T) {
	for _, v := range []string{"0.7.1", "v0.7.1"} {
		if got := ChangelogURL(v); got != "https://gitstack.sh/changelog#gs-0.7.1" {
			t.Errorf("ChangelogURL(%q) = %q", v, got)
		}
	}
}

func TestNoNudgeWhenQuiet(t *testing.T) {
	var buf bytes.Buffer
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "state.json")
	maybeNudge(&buf, "0.2.0", hosted, "0.3.1", true, NudgeConfig{Interval: DefaultInterval}, fixedClock(now), path, serversPath(path))
	if buf.Len() != 0 {
		t.Errorf("expected no output when quiet, got %q", buf.String())
	}
}

func TestNoNudgeWhenDisabled(t *testing.T) {
	var buf bytes.Buffer
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "state.json")
	maybeNudge(&buf, "0.2.0", hosted, "0.3.1", false, NudgeConfig{Disabled: true}, fixedClock(now), path, serversPath(path))
	if buf.Len() != 0 {
		t.Errorf("expected no output when disabled, got %q", buf.String())
	}
}

func TestNoNudgeWhenUpToDate(t *testing.T) {
	var buf bytes.Buffer
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "state.json")
	maybeNudge(&buf, "0.3.1", hosted, "0.3.1", false, NudgeConfig{Interval: DefaultInterval}, fixedClock(now), path, serversPath(path))
	if buf.Len() != 0 {
		t.Errorf("expected no output when current, got %q", buf.String())
	}
}

func TestNoNudgeForDevBuild(t *testing.T) {
	var buf bytes.Buffer
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "state.json")
	maybeNudge(&buf, "dev", hosted, "0.3.1", false, NudgeConfig{Interval: DefaultInterval}, fixedClock(now), path, serversPath(path))
	if buf.Len() != 0 {
		t.Errorf("dev build must not nudge, got %q", buf.String())
	}
}

func TestThrottleSuppressesSecondNudge(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	var buf1 bytes.Buffer
	maybeNudge(&buf1, "0.2.0", hosted, "0.3.1", false, NudgeConfig{Interval: DefaultInterval}, fixedClock(now), path, serversPath(path))
	if buf1.Len() == 0 {
		t.Fatal("first nudge should fire")
	}
	// One hour later, same latest: throttled.
	var buf2 bytes.Buffer
	maybeNudge(&buf2, "0.2.0", hosted, "0.3.1", false, NudgeConfig{Interval: DefaultInterval}, fixedClock(now.Add(time.Hour)), path, serversPath(path))
	if buf2.Len() != 0 {
		t.Errorf("second nudge within window should be suppressed, got %q", buf2.String())
	}
}

func TestNewVersionResurfacesMidWindow(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	var buf1 bytes.Buffer
	maybeNudge(&buf1, "0.2.0", hosted, "0.3.1", false, NudgeConfig{Interval: DefaultInterval}, fixedClock(now), path, serversPath(path))
	if buf1.Len() == 0 {
		t.Fatal("first nudge should fire")
	}
	// One hour later a newer release appears: fires despite the window.
	var buf2 bytes.Buffer
	maybeNudge(&buf2, "0.2.0", hosted, "0.3.2", false, NudgeConfig{Interval: DefaultInterval}, fixedClock(now.Add(time.Hour)), path, serversPath(path))
	if !strings.Contains(buf2.String(), "0.3.2") {
		t.Errorf("new version should resurface, got %q", buf2.String())
	}
}

func TestCachedLatestDrivesNudgeWithNoObserved(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	// First run observes 0.3.1 (server-touching command).
	var buf1 bytes.Buffer
	maybeNudge(&buf1, "0.2.0", hosted, "0.3.1", false, NudgeConfig{Interval: DefaultInterval}, fixedClock(now), path, serversPath(path))
	// Later local-only run: no observed value, but state remembers 0.3.1,
	// and the throttle window has elapsed.
	var buf2 bytes.Buffer
	maybeNudge(&buf2, "0.2.0", hosted, "", false, NudgeConfig{Interval: DefaultInterval}, fixedClock(now.Add(48*time.Hour)), path, serversPath(path))
	if !strings.Contains(buf2.String(), "0.3.1") {
		t.Errorf("cached latest should drive nudge, got %q", buf2.String())
	}
}

// Each server's advertised release is its own: after hosted advertises
// 0.12.0, a command against a self-host that advertised 0.11.2 nudges
// toward 0.11.2, never toward the release hosted named.
func TestLatestIsKeptPerServer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	cfg := NudgeConfig{Interval: DefaultInterval}
	var buf bytes.Buffer
	maybeNudge(&buf, "0.11.0", hosted, "0.12.0", false, cfg, fixedClock(now), path, serversPath(path))
	if !strings.Contains(buf.String(), "gs 0.12.0 is available") {
		t.Fatalf("hosted nudge = %q", buf.String())
	}
	const selfHost = "https://git.example.com"
	buf.Reset()
	maybeNudge(&buf, "0.11.0", selfHost, "0.11.2", false, cfg, fixedClock(now.Add(time.Minute)), path, serversPath(path))
	if !strings.Contains(buf.String(), "gs 0.11.2 is available") {
		t.Fatalf("self-host nudge = %q", buf.String())
	}
	// A later local-only run on the self-host remembers its own value.
	buf.Reset()
	maybeNudge(&buf, "0.11.0", selfHost, "", false, cfg, fixedClock(now.Add(48*time.Hour)), path, serversPath(path))
	if !strings.Contains(buf.String(), "gs 0.11.2 is available") || strings.Contains(buf.String(), "0.12.0") {
		t.Fatalf("self-host nudge from the file = %q", buf.String())
	}
	// No server configured: nothing to go on.
	buf.Reset()
	maybeNudge(&buf, "0.11.0", "", "0.12.0", false, cfg, fixedClock(now.Add(96*time.Hour)), path, serversPath(path))
	if buf.Len() != 0 {
		t.Fatalf("nudge with no server = %q", buf.String())
	}
}
