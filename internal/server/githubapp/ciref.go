package githubapp

import (
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// CIBranchPrefix is the GitHub branch namespace for on-demand review CI
// runs. It is defined with the git side (gitserver.CIBranchPrefix), which
// refuses user pushes into it.
const CIBranchPrefix = gitserver.CIBranchPrefix

// CIMirrorRef is the mirror ref a CI request for reviewID pushes to.
func CIMirrorRef(reviewID string) string {
	return "refs/heads/" + CIBranchPrefix + reviewID
}

// IsCIBranch reports whether a short branch name is in (or is the root of)
// the CI namespace. The root itself counts: a user branch named gitstack/ci
// would block every CI branch under it on GitHub.
func IsCIBranch(branch string) bool {
	return branch == strings.TrimSuffix(CIBranchPrefix, "/") || strings.HasPrefix(branch, CIBranchPrefix)
}

// IsPRRef reports whether ref is a GitHub pull request's forge branch
// (gitserver.IsPRBranch): it never reaches the mirror.
func IsPRRef(ref string) bool {
	branch, ok := strings.CutPrefix(ref, "refs/heads/")
	return ok && gitserver.IsPRBranch(branch)
}

// IsCIRef is IsCIBranch for a full refs/heads/ ref.
func IsCIRef(ref string) bool {
	branch, ok := strings.CutPrefix(ref, "refs/heads/")
	return ok && IsCIBranch(branch)
}
