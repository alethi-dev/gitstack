package aggregate

import "testing"

// TestReviewETagIncludesSchemaVersion proves the aggregate ETag depends on
// the schema version, so a server build that changes the aggregate/capabilities
// JSON shape produces a different ETag for the same review git state. Without
// this, clients keep serving a stale cached aggregate via 304 after a deploy.
func TestReviewETagIncludesSchemaVersion(t *testing.T) {
	const gitETag = `"0123456789abcdef"`
	e1 := reviewETag(gitETag, 2, "all", "")

	orig := etagSchemaVersion
	t.Cleanup(func() { etagSchemaVersion = orig })

	etagSchemaVersion = orig + "-bumped"
	if e2 := reviewETag(gitETag, 2, "all", ""); e1 == e2 {
		t.Fatalf("ETag unchanged after schema version bump: %s", e1)
	}

	// Restoring the version reproduces the original ETag — same inputs + same
	// version are stable (so the cache still works within a build).
	etagSchemaVersion = orig
	if e3 := reviewETag(gitETag, 2, "all", ""); e3 != e1 {
		t.Fatalf("ETag not stable for same inputs+version: %s vs %s", e1, e3)
	}
	if reviewETag(`"fedcba9876543210"`, 2, "all", "") == e1 {
		t.Fatal("ETag ignores the git state")
	}
}

// TestReviewETagIncludesViewedPatchset: the viewed patchset and the comment
// filter change the body (comment placement, which comments are listed)
// without moving the git state, so they must move the ETag. Otherwise a
// client holding patchset 2's body under patchset 1's URL revalidates it
// with a 304 and keeps the wrong placement until the review changes.
func TestReviewETagIncludesViewedPatchset(t *testing.T) {
	const gitETag = `"0123456789abcdef"`
	e := reviewETag(gitETag, 2, "all", "")
	if reviewETag(gitETag, 1, "all", "") == e {
		t.Fatal("ETag ignores the viewed patchset")
	}
	if reviewETag(gitETag, 2, "agent", "") == e {
		t.Fatal("ETag ignores the comment filter")
	}
}

// A change in who has access moves the ETag: grants and org roles live
// outside git, and the body's capabilities depend on them.
func TestReviewETagIncludesAccess(t *testing.T) {
	gitETag := `"0123456789abcdef"`
	if reviewETag(gitETag, 2, "all", "owner|bob||") == reviewETag(gitETag, 2, "all", "owner|||") {
		t.Fatal("a grant change kept the ETag")
	}
}

// TestPickBuildRevision: the production image is built without .git, so Go
// stamps no vcs.revision there; the commit the Dockerfile stamps into
// buildinfo.Commit must take its place, or the aggregate ETag would never
// change across deploys.
func TestPickBuildRevision(t *testing.T) {
	for _, tc := range []struct {
		name, vcs, stamped, want string
	}{
		{"vcs revision wins", "aaa111", "bbb222", "aaa111"},
		{"stamped commit when no vcs revision", "", "bbb222", "bbb222"},
		{"unstamped default", "", "unknown", "unknown"},
		{"nothing at all", "", "", "unknown"},
	} {
		if got := pickBuildRevision(tc.vcs, tc.stamped); got != tc.want {
			t.Errorf("%s: pickBuildRevision(%q, %q) = %q, want %q", tc.name, tc.vcs, tc.stamped, got, tc.want)
		}
	}
}
