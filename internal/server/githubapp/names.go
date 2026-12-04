package githubapp

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// ErrInvalidRepoName is returned when an owner or repository name handed to a
// provider is not something GitHub could have issued. Callers that take the
// pair from a request should reject it at the boundary (400) before it
// reaches a provider; the provider-side check is the backstop.
var ErrInvalidRepoName = errors.New("invalid github owner or repo name")

// GitHub's own naming rules, which are deliberately looser than the
// GitStack namespace/repo rules in internal/server/repos/repo (repo.Path):
// a GitHub login may contain uppercase letters (logins are case-insensitive
// but preserve case), and a GitHub repository name may contain dots
// (".github", "foo.js") and run to 100 characters, where repo.ValidName
// stops at 63 and rejects dots. Both alphabets are still confined to
// [A-Za-z0-9._-], so a valid pair can never carry a path separator, and the
// only dot-only names ("." and "..") are refused explicitly.
var (
	ownerRe    = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9]|-[A-Za-z0-9])*$`)
	repoNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

const (
	maxOwnerLen    = 39
	maxRepoNameLen = 100
)

// ValidOwner reports whether owner is a well-formed GitHub user or
// organization login: letters, digits, and single hyphens that neither start
// nor end the login, at most 39 characters.
func ValidOwner(owner string) bool {
	return owner != "" && len(owner) <= maxOwnerLen && ownerRe.MatchString(owner)
}

// ValidRepoName reports whether name is a well-formed GitHub repository
// name: letters, digits, ".", "_" and "-", at most 100 characters, and not
// the bare "." or ".." directory names.
func ValidRepoName(name string) bool {
	if name == "." || name == ".." {
		return false
	}
	return name != "" && len(name) <= maxRepoNameLen && repoNameRe.MatchString(name)
}

// ValidateRepoRef checks an (owner, repo) pair against GitHub's naming rules
// and wraps ErrInvalidRepoName naming the offending field.
func ValidateRepoRef(owner, name string) error {
	if !ValidOwner(owner) {
		return fmt.Errorf("%w: owner %q", ErrInvalidRepoName, owner)
	}
	if !ValidRepoName(name) {
		return fmt.Errorf("%w: repo %q", ErrInvalidRepoName, name)
	}
	return nil
}

// repoPath is the single place the local provider turns an (owner, repo)
// pair into a bare-repo path under its root. It validates both segments
// against GitHub's naming rules and then asserts the absolute result still
// sits below the root with a separator boundary, mirroring repo.Path, so a
// request-supplied ".." or absolute segment can never point clone --mirror
// at an arbitrary repository on disk (#260).
func (p *localProvider) repoPath(owner, name string) (string, error) {
	if err := ValidateRepoRef(owner, name); err != nil {
		return "", err
	}
	abs, err := filepath.Abs(filepath.Join(p.root, owner, name+".git"))
	if err != nil {
		return "", err
	}
	rootAbs, err := filepath.Abs(p.root)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(abs, rootAbs+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %s/%s escapes the provider root", ErrInvalidRepoName, owner, name)
	}
	return abs, nil
}
