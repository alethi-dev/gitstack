//go:build integration

package integration_test

import "testing"

// An annotated tag's object is the tag, not the commit: its build builds
// the commit it names.
func TestBuildkiteAnnotatedTagBuildsItsCommit(t *testing.T) {
	repo, clone := newRepoAndCloneWith(t, eventsPolicy)
	connectBuildkite(t, repo)
	mustGitIn(t, clone, "fetch", "-q", "origin")
	tip := revParse(t, clone, "origin/main")
	mustGitIn(t, clone, "-c", "tag.gpgSign=false", "tag", "-a", "v3.0.0", "-m", "release 3.0.0", tip)
	if object := revParse(t, clone, "v3.0.0"); object == tip {
		t.Fatal("the tag is not annotated")
	}
	mustGitIn(t, clone, "push", "-q", "origin", "v3.0.0")
	if b := waitForBuild(t, tip, "tag"); b.Branch != "v3.0.0" || b.Commit != tip {
		t.Fatalf("tag build = %+v, want a build of %s", b, tip)
	}
}
