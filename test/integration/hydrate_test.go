//go:build integration

package integration_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestFreshCloneAutoHydratesOnStatus verifies that a fresh `git clone` of a
// repo with existing reviews lands a usable workdir after running `gs
// status` — no manual `gs sync` required. Today the manifest is workdir-
// local (not git-tracked), so without auto-hydration a new collaborator
// would see `manifest: not found` on most gs commands until they discovered
// the sync verb.
//
// Invariants pinned:
//  1. The fresh clone starts with no .gitstack/branch-reviews.json.
//  2. `gs status` exits zero and emits a hydration notice on stderr.
//  3. After status, the manifest exists and matches the server.
//  4. A follow-up `gs stack` does NOT re-emit the notice (idempotent).
//  5. A read command on a branch with zero server-side reviews stays
//     silent — no spurious notice and no stray manifest file.
func TestFreshCloneAutoHydratesOnStatus(t *testing.T) {
	t.Parallel()
	repo, originalClone := newRepoAndClone(t)
	build3ReviewStack(t, originalClone)

	// Fresh clone of the same repo — clean room, no .gitstack/ at all.
	fresh := cloneExistingRepo(t, repo)
	mustGitIn(t, fresh, "checkout", "-q", "feat")

	manifestPath := filepath.Join(fresh, ".gitstack", "branch-reviews.json")
	if _, err := os.Stat(manifestPath); !os.IsNotExist(err) {
		t.Fatalf("expected no manifest pre-status; stat err = %v", err)
	}

	// First gs invocation in this clone — should hydrate.
	out, err := runGSCapture(t, fresh, "status")
	if err != nil {
		t.Fatalf("gs status on fresh clone: %v\nstdout:\n%s\nstderr:\n%s", err, out.stdout, out.stderr)
	}
	if !strings.Contains(out.stderr, "hydrated 3 review(s) for branch feat") {
		t.Errorf("expected hydration notice on stderr; got stderr:\n%s", out.stderr)
	}
	if _, err := os.Stat(manifestPath); err != nil {
		t.Fatalf("manifest missing after gs status: %v", err)
	}

	// Manifest should match what the original clone has, review-for-review.
	freshM := loadManifest(t, fresh)
	origM := loadManifest(t, originalClone)
	if len(freshM.Reviews) != len(origM.Reviews) {
		t.Fatalf("fresh clone has %d reviews; original has %d", len(freshM.Reviews), len(origM.Reviews))
	}
	for i, fr := range freshM.Reviews {
		or := origM.Reviews[i]
		if fr.ReviewID != or.ReviewID || fr.TipSHA != or.TipSHA {
			t.Errorf("review[%d] mismatch: fresh=%+v original=%+v", i, fr, or)
		}
	}

	// Second invocation must not re-hydrate or re-emit the notice.
	out2, err := runGSCapture(t, fresh, "stack")
	if err != nil {
		t.Fatalf("gs stack second call: %v\nstderr:\n%s", err, out2.stderr)
	}
	if strings.Contains(out2.stderr, "hydrated") {
		t.Errorf("hydration ran twice; stderr:\n%s", out2.stderr)
	}
}

// TestFreshCloneNoReviewsStaysSilent verifies hydration doesn't print a
// notice (or create an empty manifest file) when the server has nothing to
// hydrate. A new collaborator on a fresh repo shouldn't see noise.
func TestFreshCloneNoReviewsStaysSilent(t *testing.T) {
	t.Parallel()
	repo, _ := newRepoAndClone(t)

	// Fresh clone with no branches/reviews server-side beyond main.
	fresh := cloneExistingRepo(t, repo)

	out, err := runGSCapture(t, fresh, "status")
	if err != nil {
		t.Fatalf("gs status on empty fresh clone: %v\nstderr:\n%s", err, out.stderr)
	}
	if strings.Contains(out.stderr, "hydrated") {
		t.Errorf("unexpected hydration notice on empty repo; stderr:\n%s", out.stderr)
	}
	if _, err := os.Stat(filepath.Join(fresh, ".gitstack", "branch-reviews.json")); err == nil {
		t.Errorf("manifest file created when there was nothing to hydrate")
	}
}

// runGSResult holds split stdout/stderr; the suite's runGS helper combines
// them, which masks the on-stderr hydration notice this test cares about.
type runGSResult struct {
	stdout string
	stderr string
}

func runGSCapture(t *testing.T, cwd string, args ...string) (runGSResult, error) {
	t.Helper()
	cmd := exec.Command(binGS, args...)
	cmd.Dir = gsCwd(cwd)
	cmd.Env = append(os.Environ(), "HOME="+homeDir)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return runGSResult{stdout: stdout.String(), stderr: stderr.String()}, err
}
