package githubapp

import (
	"strings"
	"testing"
)

// A branch-creation push (Old == ZeroSHA) must not clobber a branch that
// already exists on the mirror with history GitStack has never seen (created
// or rewritten out-of-band on GitHub). The push carries an expect-absent
// lease, so an occupied ref is refused like any other lease violation.
func TestMirrorCreationRefusesOccupiedBranch(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)

	// GitHub grew a same-named branch out-of-band; its tip is not in the
	// GitStack odb.
	oob := commitChildOn(t, target, base, "out of band")
	mustGit(t, "", "--git-dir", target, "update-ref", "refs/heads/feature", oob)

	local := commitChildOn(t, source, base, "local feature")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feature", local)

	err := mirrorSync(t, m, rec,
		RefUpdate{Old: ZeroSHA, New: local, Ref: "refs/heads/feature"})
	if err == nil {
		t.Fatal("creation push over an occupied mirror branch succeeded; want refusal")
	}

	got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/feature"))
	if got != oob {
		t.Fatalf("mirror feature = %s; want the out-of-band tip %s untouched", got, oob)
	}
}

// The normal case: creating a branch the mirror does not have yet succeeds
// under the expect-absent lease.
func TestMirrorCreationPushesWhenAbsent(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)

	local := commitChildOn(t, source, base, "new branch")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feature", local)

	if err := mirrorSync(t, m, rec,
		RefUpdate{Old: ZeroSHA, New: local, Ref: "refs/heads/feature"}); err != nil {
		t.Fatalf("creation push of an absent branch failed: %v", err)
	}
	got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/feature"))
	if got != local {
		t.Fatalf("mirror feature = %s; want %s", got, local)
	}
}

// A creation push that finds the mirror already holding the branch at a
// commit gs never pushed (created on GitHub, or a rollback there) is refused,
// even when that commit is an ancestor of the new tip: the branch was changed
// outside GitStack, and a pull or a forced resync decides which side wins.
// One that finds GitHub already at the new tip (a push whose reply was lost)
// converges.
func TestMirrorCreationOverExistingBranch(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)

	mustGit(t, "", "--git-dir", source, "push", target, base+":refs/heads/feature")
	local := commitChildOn(t, source, base, "advance")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feature", local)

	if err := mirrorSync(t, m, rec,
		RefUpdate{Old: ZeroSHA, New: local, Ref: "refs/heads/feature"}); err == nil {
		t.Fatal("creation push over a branch GitHub already had succeeded")
	}
	if got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/feature")); got != base {
		t.Fatalf("mirror feature = %s; want it left at %s", got, base)
	}

	mustGit(t, "", "--git-dir", source, "push", "--force", target, local+":refs/heads/feature")
	if err := mirrorSync(t, m, rec,
		RefUpdate{Old: ZeroSHA, New: local, Ref: "refs/heads/feature"}); err != nil {
		t.Fatalf("creation push GitHub already has: %v", err)
	}
	if st, ok := refRow(t, m, "refs/heads/feature"); !ok || st.Error != "" || st.SHA != local {
		t.Fatalf("row = %+v; want clean at %s", st, local)
	}
}
