package skill

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/alethi-dev/gitstack/internal/protocol"
)

// StateFile is skill-state.json's name in the gs config directory.
const StateFile = "skill-state.json"

// EnvRefresh names the environment variable that turns the automatic refresh
// off when set to "off". Test and sandbox harnesses that run gs set it so a
// run never writes or reminds about the developer's real installed skill.
const EnvRefresh = "GS_SKILL_REFRESH"

// remindEvery throttles the "your skill is out of date" line.
const remindEvery = 24 * time.Hour

// state is skill-state.json: where gs installed the skill, and when it last
// printed a reminder. Machine-global, like update-state.json.
type state struct {
	Paths      []string  `json:"paths,omitempty"`
	RemindedAt time.Time `json:"reminded_at,omitzero"`
}

// RefreshOptions configures MaybeRefresh.
type RefreshOptions struct {
	// Version is the running gs version, written into refreshed stamps.
	Version string
	// StatePath is skill-state.json; "" disables the check.
	StatePath string
	// DefaultPath is also checked when it exists, so a copy installed before
	// gs recorded paths still gets a reminder. "" skips it.
	DefaultPath string
	// AutoRefresh rewrites an out-of-date copy nobody edited. When false, or
	// when the copy was edited, gs only reminds.
	AutoRefresh bool
	// Quiet suppresses reminders (machine output, not a terminal). Refreshes
	// still happen and still print their one line.
	Quiet bool
	Now   func() time.Time
}

// RecordInstall remembers path so later gs runs keep it current.
func RecordInstall(statePath, path string) {
	if statePath == "" {
		return
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return
	}
	st := loadState(statePath)
	if !slices.Contains(st.Paths, abs) {
		st.Paths = append(st.Paths, abs)
		saveState(statePath, st)
	}
}

// MaybeRefresh keeps installed skills in step with the running gs. For each
// recorded install (plus the default path): a current copy is left alone, and
// so is a copy stamped by the same or a newer release; an older copy nobody
// edited is rewritten when AutoRefresh is on; anything else gets a throttled
// reminder naming the reinstall command. Only a release build acts: a dev or
// snapshot gs (a worktree build, the sandbox) carries unreleased skill text,
// so it neither rewrites nor reminds. Best-effort: errors are ignored and it
// never fails the command.
func MaybeRefresh(w io.Writer, o RefreshOptions) {
	if o.StatePath == "" || !IsRelease(o.Version) {
		return
	}
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	st := loadState(o.StatePath)
	paths := st.Paths
	if o.DefaultPath != "" && !slices.Contains(paths, o.DefaultPath) {
		paths = append(slices.Clone(paths), o.DefaultPath)
	}
	var stale []string
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		in := Inspect(data)
		if in.Current && !in.Edited {
			continue
		}
		if !supersedes(o.Version, in.Version) {
			continue // written by this release or a newer one
		}
		if in.Stamped && !in.Edited && o.AutoRefresh {
			if err := os.WriteFile(p, Stamped(o.Version), 0o644); err == nil {
				_, _ = fmt.Fprintf(w, "gs: updated %s skill (%s -> %s): %s\n", Name, in.Version, o.Version, p)
				continue
			}
		}
		if !in.Current {
			stale = append(stale, p)
		}
	}
	if len(stale) == 0 || o.Quiet || now().Sub(st.RemindedAt) < remindEvery {
		return
	}
	for _, p := range stale {
		_, _ = fmt.Fprintf(w, "gs: the %s skill at %s is out of date; refresh it with: gs skill install %s --force\n",
			Name, p, installArg(p))
	}
	st.RemindedAt = now()
	saveState(o.StatePath, st)
}

// releaseRE matches a release version: X.Y.Z with an optional leading "v".
// Dev builds ("dev", ""), snapshots and prereleases do not match.
var releaseRE = regexp.MustCompile(`^v?\d+\.\d+\.\d+$`)

// IsRelease reports whether version names a released gs, as opposed to a
// dev or snapshot build whose embedded skill may describe unreleased commands.
func IsRelease(version string) bool { return releaseRE.MatchString(version) }

// supersedes reports whether a refresh from running may replace a copy
// stamped installed: running must be a release, and installed must be an
// older release or not a release at all (a dev copy, or unstamped).
func supersedes(running, installed string) bool {
	if !IsRelease(running) {
		return false
	}
	if !IsRelease(installed) {
		return true
	}
	return protocol.Compare(installed, running) < 0
}

// installArg is the argument that reinstalls to p: its skills directory when p
// sits at <dir>/<Name>/SKILL.md, else p itself.
func installArg(p string) string {
	if filepath.Base(p) == "SKILL.md" && filepath.Base(filepath.Dir(p)) == Name {
		return filepath.Dir(filepath.Dir(p)) + string(filepath.Separator)
	}
	return p
}

func loadState(path string) state {
	var st state
	data, err := os.ReadFile(path)
	if err != nil {
		return st
	}
	_ = json.Unmarshal(data, &st)
	return st
}

func saveState(path string, st state) {
	data, err := json.Marshal(st)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	_ = os.WriteFile(path, data, 0o600)
}
