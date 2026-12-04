package gitcmd

import (
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/alethi-dev/gitstack/internal/redact"
)

// helperScheme matches git's remote-helper transport syntax "<helper>::<addr>"
// (e.g. "ext::sh -c payload", "transport::address"). A real URL never matches:
// "https://x" is "https:" + "//x", not "https::". This deliberately catches
// ext:: — the remote helper that runs an arbitrary command — and every other
// helper form.
var helperScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*::`)

// ValidateRemote accepts only the remote forms GitStack's own providers emit:
// an HTTPS URL (the GitHub mirror, credentials embedded) or an absolute local
// path (the configured local provider). Every other form is refused before it
// can reach `git clone/fetch/push/ls-remote` as a remote argument:
//
//   - empty values,
//   - option-shaped values (leading '-'),
//   - remote-helper schemes including ext:: (arbitrary command execution),
//   - scp syntax (user@host:path),
//   - file://, http://, ssh://, git://, and any other explicit scheme.
//
// It is a string-level allowlist; the shared runner additionally pins git's
// transport protocol policy (Options.Network) as defense in depth.
func ValidateRemote(remote string) error {
	if remote == "" {
		return fmt.Errorf("git remote: empty value")
	}
	if strings.HasPrefix(remote, "-") {
		return fmt.Errorf("git remote: option-shaped value not allowed")
	}
	if helperScheme.MatchString(remote) {
		return fmt.Errorf("git remote: remote-helper form not allowed")
	}

	if raw, _, ok := strings.Cut(remote, "://"); ok {
		scheme := strings.ToLower(raw)
		if scheme != "https" {
			// Rejects file, http, ssh, git, ftp, and anything else.
			return fmt.Errorf("git remote: unsupported scheme %q (only https)", scheme)
		}
		u, err := url.Parse(remote)
		if err != nil {
			return fmt.Errorf("git remote: unparseable https url: %w", err)
		}
		if u.Host == "" {
			return fmt.Errorf("git remote: https url missing host")
		}
		return nil
	}

	// No explicit scheme: reject scp syntax, accept only absolute paths.
	if isSCPSyntax(remote) {
		return fmt.Errorf("git remote: scp syntax not allowed (%s)", redact.URLCreds(remote))
	}
	if !filepath.IsAbs(remote) {
		return fmt.Errorf("git remote: must be an https url or absolute path")
	}
	return nil
}

// isSCPSyntax reports whether s is git's scp-like shorthand "[user@]host:path",
// which git accepts as an implicit ssh transport. The rule mirrors git's own:
// a ':' that appears before the first '/' (and the string has no "://") marks
// the scp form. An absolute path like "/srv/repo.git" has no such colon.
func isSCPSyntax(s string) bool {
	colon := strings.IndexByte(s, ':')
	if colon < 0 {
		return false
	}
	slash := strings.IndexByte(s, '/')
	return slash < 0 || colon < slash
}

// MirrorCloneArgs builds the argument list for a verified mirror clone.
// A remote without a scheme is a local path (ValidateRemote admits only
// absolute paths there), and git clones a local path by hardlinking its
// objects, skipping index-pack and with it the fsck that Options.Network
// turns on; --no-local forces the pack transport so the check runs.
func MirrorCloneArgs(remote, dst string) []string {
	args := []string{"clone", "--mirror"}
	if !strings.Contains(remote, "://") {
		args = append(args, "--no-local")
	}
	return append(args, "--", remote, dst)
}
