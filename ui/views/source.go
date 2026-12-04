package views

import (
	"regexp"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
)

// SourceRepo is where this server's source code is published. The AGPL
// (section 13) has a server that runs modified code offer that code to the
// people who use it, so anyone running a changed build points this at their
// own published copy.
const SourceRepo = "https://github.com/alethi-dev/gitstack"

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// SourceHref links to the running build's source: its commit in SourceRepo
// when the build is stamped with one, the repository itself otherwise.
func SourceHref() string {
	return sourceHref(buildinfo.Commit)
}

func sourceHref(commit string) string {
	if fullCommit.MatchString(commit) {
		return SourceRepo + "/tree/" + commit
	}
	return SourceRepo
}
