//go:build integration

package integration_test

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// landedLeftoverManifest lands feat's single review, then puts its pre-land
// manifest back on disk with no mirror ref: the state a sync leaves after the
// server deletes a landed branch (the mirror ref goes, the file stays). The
// file reads as an unpushed carve unless gs asks the server about its reviews.
func landedLeftoverManifest(t *testing.T) (string, *manifest.Manifest) {
	t.Helper()
	repo, clone := newSingleReviewClone(t, "a.txt", "a\n")
	stale := loadManifest(t, clone)
	mustGS(t, clone, "submit", "R1", "--squash")
	if got := reviewStatus(t, repo, "R1"); got != "landed" {
		t.Fatalf("R1 status = %q; want landed", got)
	}
	return clone, stale
}

func restoreLeftover(t *testing.T, clone string, stale *manifest.Manifest) {
	t.Helper()
	if err := manifest.Save(clone, stale); err != nil {
		t.Fatal(err)
	}
	mustGitIn(t, clone, "update-ref", "-d", "refs/gitstack/branches/feat/manifest")
}

// A landed stack's leftover manifest must not hold the slot hostage: switching
// to a new branch clears it once the server confirms every review landed.
func TestSwitchClearsLandedLeftoverManifest(t *testing.T) {
	t.Parallel()
	clone, stale := landedLeftoverManifest(t)
	restoreLeftover(t, clone, stale)

	out := mustGS(t, clone, "switch", "-c", "next")
	if strings.Contains(out, "keeping unpushed manifest") {
		t.Fatalf("landed leftover treated as an unpushed carve:\n%s", out)
	}
	if m, err := manifest.Load(clone); err == nil && m.Branch == "feat" {
		t.Fatalf("landed leftover manifest survived the switch: %+v", m)
	}
}

// The same leftover appearing while already on another branch: gs commit
// reclaims the slot instead of refusing and pointing at a manual delete.
func TestCommitReclaimsLandedLeftoverManifest(t *testing.T) {
	t.Parallel()
	clone, stale := landedLeftoverManifest(t)
	mustGS(t, clone, "switch", "-c", "next")
	restoreLeftover(t, clone, stale)

	writeFile(t, clone, "b.txt", "b\n")
	mustGS(t, clone, "add", "b.txt")
	out := mustGS(t, clone, "commit", "-m", "next step")
	if !strings.Contains(out, "cleared leftover manifest for branch feat") {
		t.Fatalf("want the reclaim note; got:\n%s", out)
	}
	if m, err := manifest.Load(clone); err == nil && m.Branch == "feat" {
		t.Fatalf("leftover manifest still in the slot: %+v", m)
	}
}

// The unpushed-carve guard still holds for write verbs: an unpushed carve on
// another branch refuses the commit and names the gs way to publish it, never
// raw git or a manual delete.
func TestCommitRefusesOverUnpushedForeignCarve(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	mustGS(t, clone, "switch", "-c", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "step one")
	mustGS(t, clone, "push")
	mustGS(t, clone, "review", "create", "-t", "unpushed carve", "--no-push")
	mustGS(t, clone, "switch", "-c", "other")

	writeFile(t, clone, "b.txt", "b\n")
	mustGS(t, clone, "add", "b.txt")
	out, err := runGS(clone, "commit", "-m", "elsewhere")
	if err == nil {
		t.Fatalf("commit over an unpushed foreign carve must refuse; got:\n%s", out)
	}
	if !strings.Contains(out, "gs switch feat && gs push") {
		t.Fatalf("refusal must name the publish path; got:\n%s", out)
	}
	if strings.Contains(out, "git checkout") || strings.Contains(out, "delete ") {
		t.Fatalf("refusal must not suggest raw git or a manual delete; got:\n%s", out)
	}
	if m, err := manifest.Load(clone); err != nil || m.Branch != "feat" || len(m.Reviews) != 1 {
		t.Fatalf("unpushed carve damaged: %+v, %v", m, err)
	}
}
