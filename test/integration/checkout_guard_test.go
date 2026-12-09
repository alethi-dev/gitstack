//go:build integration

package integration_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// TestCheckoutStackShapedRefRefuses is the CLI-level pin that a mistyped
// review ref must error with the --branch escape named, not silently create a
// branch.
func TestCheckoutStackShapedRefRefuses(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	out, err := runGS(clone, "checkout", "r9")
	if err == nil {
		t.Fatalf("gs checkout r9 must fail (R9 is not in the manifest); got:\n%s", out)
	}
	if !strings.Contains(out, "gs checkout --branch r9") {
		t.Errorf("error must name the --branch escape; got:\n%s", out)
	}
	if o, _ := runGS(clone, "branch"); strings.Contains(o, "r9") {
		t.Errorf("a branch named r9 was created:\n%s", o)
	}
}

// TestSwitchPreservesUnpushedCarve pins the data-loss half of the guard: an
// unpushed carve (`gs review create --no-push`) must survive switching away
// from the branch and be intact on return. Before the fix, the post-switch
// bookkeeping cleared the manifest slot on the assumption the server could
// rehydrate it.
func TestSwitchPreservesUnpushedCarve(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)

	mustGS(t, clone, "switch", "-c", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "step one")
	mustGS(t, clone, "push") // branch only; the carve below stays local
	mustGS(t, clone, "review", "create", "-t", "unpushed carve", "--no-push")

	manifestPath := filepath.Join(clone, ".gitstack", "branch-reviews.json")
	if _, err := os.Stat(manifestPath); err != nil {
		t.Fatalf("carve did not write a manifest: %v", err)
	}

	mustGS(t, clone, "switch", "main")
	if _, err := os.Stat(manifestPath); err != nil {
		t.Fatalf("switching away destroyed the unpushed carve: %v", err)
	}
	m, err := manifest.Load(clone)
	if err != nil {
		t.Fatalf("load preserved manifest: %v", err)
	}
	if m.Branch != "feat" || len(m.Reviews) != 1 {
		t.Fatalf("preserved manifest corrupted: %+v", m)
	}

	// Back on the branch the carve is usable and pushable. (gs stack renders
	// server-known reviews, so the local-only carve is proven via status +
	// the push allocating its first patchset.)
	mustGS(t, clone, "switch", "feat")
	if out := mustGS(t, clone, "status"); !strings.Contains(out, "R1 of 1") {
		t.Fatalf("status should place HEAD at the carved review; got:\n%s", out)
	}
	if out := mustGS(t, clone, "push"); !strings.Contains(out, "patchset 1") {
		t.Fatalf("push after return should allocate patchset 1; got:\n%s", out)
	}
}

// TestSwitchStillClearsPushedForeignManifest pins what the guard must NOT
// change: a manifest the server already has (mirror ref matches) is cleared
// on switch so the new branch can hydrate.
func TestSwitchStillClearsPushedForeignManifest(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone) // fully pushed on feat

	mustGS(t, clone, "switch", "main")
	m, err := manifest.Load(clone)
	if err == nil && m != nil && m.Branch == "feat" {
		t.Fatalf("pushed foreign manifest should have been cleared; still holds %+v", m)
	}
}

// TestSwitchCreateHonorsStartPoint pins that `gs switch -c <name>
// <start-point>` starts the new branch at the start point, as git switch
// -c does, instead of at HEAD; that a start point git cannot resolve is
// refused without creating the branch; and that a start point without -c
// is refused rather than ignored.
func TestSwitchCreateHonorsStartPoint(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "f.txt", "f\n", "feat commit")
	mainTip := strings.TrimSpace(mustGitIn(t, clone, "rev-parse", "origin/main"))

	mustGS(t, clone, "switch", "-c", "fresh", "origin/main")
	if head := strings.TrimSpace(mustGitIn(t, clone, "rev-parse", "HEAD")); head != mainTip {
		t.Errorf("gs switch -c fresh origin/main: HEAD = %s; want origin/main %s", head, mainTip)
	}
	if branch := strings.TrimSpace(mustGitIn(t, clone, "branch", "--show-current")); branch != "fresh" {
		t.Errorf("current branch = %q; want fresh", branch)
	}

	if out, err := runGS(clone, "switch", "-c", "nowhere", "no-such-ref"); err == nil {
		t.Errorf("gs switch -c with an unknown start point succeeded:\n%s", out)
	}
	if out, _ := runGS(clone, "branch"); strings.Contains(out, "nowhere") {
		t.Errorf("a refused switch created the branch:\n%s", out)
	}

	out, err := runGS(clone, "switch", "feat", "origin/main")
	if err == nil || !strings.Contains(out, "-c") {
		t.Errorf("gs switch <branch> <start-point> without -c = %v; want a refusal naming -c\n%s", err, out)
	}
	if branch := strings.TrimSpace(mustGitIn(t, clone, "branch", "--show-current")); branch != "fresh" {
		t.Errorf("a refused switch moved to %q", branch)
	}
}
