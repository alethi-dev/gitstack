package mirrorgit

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

func ghHas(t *testing.T, gh, branch string) string {
	t.Helper()
	return strings.TrimSpace(gitCapture(t, gh, "for-each-ref", "--format=%(objectname)", "refs/heads/"+branch))
}

// A strict push never falls back to pushing over a GitHub tip it did not
// lease on, even one that is an ancestor of the new commit (a rollback looks
// exactly like that). A tip that already equals the new commit converges.
func TestStrictPushRefusesMovedTipButConverges(t *testing.T) {
	gs, gh, base := pullRepos(t)
	one := commitOnParent(t, gs, base, "one")
	two := commitOnParent(t, gs, one, "two")
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/main", two)

	// GitHub sits at base; the lease names one (gs believes GitHub is there).
	err := PushMirrorMove(context.Background(), gs, gh, gitserver.MirrorMove{Branch: "main", New: two, Lease: one, Strict: true})
	if err == nil || !IsStaleInfo(err) {
		t.Fatalf("strict push over a moved tip: err = %v; want a stale-info refusal", err)
	}
	if got := ghHas(t, gh, "main"); got != base {
		t.Fatalf("GitHub main = %s; want it left at %s", got, base)
	}

	mustGit(t, "", "--git-dir", gs, "push", gh, two+":refs/heads/main")
	if err := PushMirrorMove(context.Background(), gs, gh, gitserver.MirrorMove{Branch: "main", New: two, Lease: one, Strict: true}); err != nil {
		t.Fatalf("strict push to a tip GitHub already has: %v", err)
	}
}

// A strict deletion leases on the known tip; with none known it expects the
// branch to be absent, so it only ever converges a branch GitHub already
// dropped and never deletes one GitHub has.
func TestStrictDeletion(t *testing.T) {
	gs, gh, base := pullRepos(t)
	mustGit(t, "", "--git-dir", gs, "push", gh, base+":refs/heads/gone")

	if err := PushMirrorMove(context.Background(), gs, gh, gitserver.MirrorMove{Branch: "gone", Strict: true}); err == nil {
		t.Fatal("expect-absent deletion removed a branch GitHub has")
	}
	if ghHas(t, gh, "gone") != base {
		t.Fatal("GitHub lost the branch")
	}
	if err := PushMirrorMove(context.Background(), gs, gh, gitserver.MirrorMove{Branch: "gone", Lease: base, Strict: true}); err != nil {
		t.Fatalf("leased deletion on the known tip: %v", err)
	}
	if ghHas(t, gh, "gone") != "" {
		t.Fatal("leased deletion left the branch")
	}
	if err := PushMirrorMove(context.Background(), gs, gh, gitserver.MirrorMove{Branch: "gone", Strict: true}); err != nil {
		t.Fatalf("expect-absent deletion of an absent branch: %v", err)
	}
}
