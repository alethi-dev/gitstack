// Package update prints a soft "a newer gs is available" nudge, throttled and
// opt-out-able, using the latest-release version the server in use
// advertises (read off responses by internal/gs/gshttp and remembered per
// server in servers.json, internal/gs/serverstate). It never contacts
// GitHub itself.
package update

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/serverstate"
	"github.com/alethi-dev/gitstack/internal/protocol"
)

// siteURL is the public site the nudge points at for the changelog.
const siteURL = "https://gitstack.sh"

// ChangelogURL is the changelog entry for gs version v: the /changelog page
// anchors the first entry of each gs release as gs-<version>.
func ChangelogURL(v string) string {
	return siteURL + "/changelog#gs-" + strings.TrimPrefix(v, "v")
}

// DefaultInterval is the default minimum time between nudges.
const DefaultInterval = 24 * time.Hour

// NudgeConfig is the resolved [update] preference.
type NudgeConfig struct {
	Disabled bool
	Interval time.Duration
}

// ParseNudge maps a raw config value ("24h", "168h", "never", "") to a
// NudgeConfig. Unrecognized or non-positive durations fall back to the
// default cadence; "never"/"off"/"0"/"false" disable the nudge.
func ParseNudge(raw string) NudgeConfig {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return NudgeConfig{Interval: DefaultInterval}
	case "never", "off", "false", "0":
		return NudgeConfig{Disabled: true}
	}
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || d <= 0 {
		return NudgeConfig{Interval: DefaultInterval}
	}
	return NudgeConfig{Interval: d}
}

// state is the machine-managed nudge throttle, separate from config.toml.
// The latest release each server advertised lives in servers.json; an
// older gs's latest_seen field here is ignored.
type state struct {
	LastNudgeVersion string    `json:"last_nudge_version"`
	LastNudgeAt      time.Time `json:"last_nudge_at"`
}

// MaybeNudge is the production entry point. server is the active profile's
// server and observedLatest what it advertised this run ("" when the
// command did not reach it). It resolves the state paths and the real
// clock, then delegates to maybeNudge.
func MaybeNudge(w io.Writer, clientVersion, server, observedLatest string, quiet bool, cfg NudgeConfig) {
	maybeNudge(w, clientVersion, server, observedLatest, quiet, cfg, time.Now, defaultStatePath(), serverstate.DefaultPath())
}

// defaultStatePath returns ~/.config/gs/update-state.json, or "" if the home
// dir cannot be resolved (in which case maybeNudge degrades to in-memory).
func defaultStatePath() string {
	dir, err := config.Dir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "update-state.json")
}

// maybeNudge is the testable core: pure but for the injected clock and state
// paths. It never returns an error; any I/O problem degrades to "no nudge".
// The release it names is the one the server in use last advertised, so a
// user with profiles on two servers is only nudged toward what the current
// one supports.
func maybeNudge(w io.Writer, clientVersion, server, observedLatest string, quiet bool, cfg NudgeConfig, now func() time.Time, statePath, serversPath string) {
	if server == "" {
		return
	}
	if observedLatest != "" {
		serverstate.Update(serversPath, server, func(e *serverstate.Entry) { e.LatestClient = observedLatest })
	}
	latest := serverstate.Get(serversPath, server).LatestClient
	if latest == "" {
		latest = observedLatest // the file could not be written
	}
	st := loadState(statePath)
	if shouldNudge(clientVersion, latest, quiet, cfg, st, now()) {
		fmt.Fprintf(w, "gs %s is available (you have %s).\nUpgrade: gs update\nWhat's new: %s\n",
			latest, clientVersion, ChangelogURL(latest))
		st.LastNudgeVersion = latest
		st.LastNudgeAt = now()
		saveState(statePath, st)
	}
}

// shouldNudge encodes the full decision so it is unit-checkable in isolation.
func shouldNudge(clientVersion, latest string, quiet bool, cfg NudgeConfig, st state, now time.Time) bool {
	if cfg.Disabled || quiet || latest == "" {
		return false
	}
	if protocol.Compare(clientVersion, latest) >= 0 {
		return false // current, ahead, or a dev/unparseable build
	}
	// A brand-new release re-surfaces immediately; otherwise honor the window.
	if latest != st.LastNudgeVersion {
		return true
	}
	return now.Sub(st.LastNudgeAt) >= cfg.Interval
}

func loadState(path string) state {
	var st state
	if path == "" {
		return st
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return st // missing or unreadable => empty
	}
	_ = json.Unmarshal(data, &st) // malformed => empty
	return st
}

func saveState(path string, st state) {
	if path == "" {
		return
	}
	data, err := json.Marshal(st)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	_ = os.WriteFile(path, data, 0o600)
}
