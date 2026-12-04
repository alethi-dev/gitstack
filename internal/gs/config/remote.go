package config

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// One gs, several servers (docs/design/2026-10-31-open-source.md,
// "Releases and upgrades"). With no --profile, GS_PROFILE or repo pin, a
// repository whose origin is another server than the default profile's
// must not talk to the default's server: gs clone and gs login pin a repo
// to their profile, and for an unpinned one resolution picks the one
// profile whose server is the origin's, or refuses.

// SourceRemote is a profile picked because its server is the repository's
// origin.
const SourceRemote ProfileSource = "the repository's remote"

// remoteMismatchError refuses a repository whose origin no profile, or
// more than one, serves.
type remoteMismatchError struct {
	remote     string
	candidates []string
}

// ErrorCode is the --json error code.
func (e *remoteMismatchError) ErrorCode() string {
	if len(e.candidates) > 1 {
		return "ambiguous_profile"
	}
	return "no_profile_for_remote"
}

func (e *remoteMismatchError) Error() string {
	if len(e.candidates) > 1 {
		return fmt.Sprintf("profiles %s all sign in to %s, this repository's server; pin one with 'gs auth use <name> --repo'",
			strings.Join(e.candidates, ", "), e.remote)
	}
	return fmt.Sprintf("no profile signs in to %s, this repository's server; run 'gs login --server %s --profile <name>', or pin a profile with 'gs auth use <name> --repo'",
		e.remote, e.remote)
}

// matchRemote is the profile for the repository at wd when its origin is
// not the server of the profile selection would use (def): the one profile
// whose server is the origin's. ok is false when there is nothing to
// change: no repository or origin, an origin gs cannot read a server from,
// the default already serving it, or a repository that is not GitStack's
// and has no profile for its origin.
func matchRemote(wd, def string) (name string, ok bool, err error) {
	origin := OriginServer(wd)
	if origin == "" {
		return "", false, nil
	}
	defServer := profileServer(def)
	if defServer == "" || defServer == origin {
		return "", false, nil
	}
	var candidates []string
	names, err := ListProfiles()
	if err != nil {
		return "", false, err
	}
	for _, n := range append([]string{DefaultProfileName}, names...) {
		if n != def && profileServer(n) == origin {
			candidates = append(candidates, n)
		}
	}
	switch {
	case len(candidates) == 1:
		return candidates[0], true, nil
	case len(candidates) > 1:
		return "", false, &remoteMismatchError{remote: origin, candidates: candidates}
	case gitstackRepo(wd):
		return "", false, &remoteMismatchError{remote: origin}
	}
	return "", false, nil
}

// OriginServer is the server of the origin remote of the repository at
// wd, as profiles record servers (NormalizeServerURL of its scheme and
// host); "" when there is no repository, no origin, or it is not an
// http(s) URL.
func OriginServer(wd string) string {
	if wd == "" {
		return ""
	}
	out, err := exec.Command("git", "-C", wd, "remote", "get-url", "origin").Output()
	if err != nil {
		return ""
	}
	return ServerOf(strings.TrimSpace(string(out)))
}

// ServerOf is the server a git URL is on, as profiles record servers: its
// scheme and host, normalized; "" for a URL that is not http(s).
func ServerOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return normalizedOrRaw(u.Scheme + "://" + u.Host)
}

// profileServer is the named profile's server, normalized; "" when it has
// none or cannot be read.
func profileServer(name string) string {
	dir, err := ProfileDir(name)
	if err != nil {
		return ""
	}
	cfg, err := LoadFrom(dir)
	if err != nil || cfg == nil || cfg.Server == "" {
		return ""
	}
	return normalizedOrRaw(cfg.Server)
}

// gitstackRepo reports whether gs has worked in the repository at wd: its
// local manifest (.gitstack/branch-reviews.json) or a manifest ref. A
// .gitstack folder alone proves nothing, since repos commit
// .gitstack/policy.toml and every clone from a GitHub mirror has it.
func gitstackRepo(wd string) bool {
	out, err := exec.Command("git", "-C", wd, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return false
	}
	if st, err := os.Stat(filepath.Join(strings.TrimSpace(string(out)), ".gitstack", "branch-reviews.json")); err == nil && st.Mode().IsRegular() {
		return true
	}
	refs, err := exec.Command("git", "-C", wd, "for-each-ref", "--count=1", "refs/gitstack/").Output()
	return err == nil && len(strings.TrimSpace(string(refs))) > 0
}

// PinToServer pins the repository at wd to the profile named name when
// that profile's server is the repository's origin, and reports whether
// it did: what gs clone and gs login do, so the repo keeps talking to the
// server it came from whatever the default becomes.
func PinToServer(wd, name string) (bool, error) {
	origin := OriginServer(wd)
	if origin == "" || profileServer(name) != origin {
		return false, nil
	}
	if err := WriteRepoPin(wd, name); err != nil {
		return false, err
	}
	return true, nil
}

// PinClone pins a repository gs just cloned into wd to the profile that
// serves its origin, as selection inside it would pick that profile, and
// returns the profile and whether it pinned. A clone from a server no
// profile signs in to is left unpinned.
func PinClone(wd string) (string, bool, error) {
	name, _, err := selectProfile(wd, true)
	if err != nil {
		return "", false, err
	}
	pinned, err := PinToServer(wd, name)
	return name, pinned, err
}
