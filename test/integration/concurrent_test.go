//go:build integration

package integration_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// TestConcurrentAmendPushRace forces two clones of the same repo to amend
// the same mid-stack review concurrently and then push at the same instant.
// Pins the invariants that matter more than any specific error message:
//
//  1. Exactly one push exits zero — there is a winner and a loser.
//  2. The loser's push exits non-zero with a non-empty diagnostic so a human
//     can see what happened. No silent success-then-overwrite.
//  3. The server's R2 tip equals whichever amend the winner pushed.
//  4. R3 (the downstream review) was rebased onto the winning R2 tip.
//  5. After the dust settles a fresh clone fetches a coherent feat tip — no
//     dangling refs, no manifest/branch divergence on the server.
//
// The test exists because manifest updates run alongside ref writes in the
// pre-receive hook; if those two operations aren't atomic with respect to
// each other (or aren't serialized across overlapping pushes) the loser can
// "win" the ref write while the winner's manifest sticks, leaving the repo
// in a state where the next push is rejected as "review tip not reachable".
// Hard to spot, easy to ship.
func TestConcurrentAmendPushRace(t *testing.T) {
	t.Parallel()
	repo, cloneA := newRepoAndClone(t)
	build3ReviewStack(t, cloneA)

	// Mirror clone A wholesale into a second working tree so both clones
	// start from byte-identical state — same refs, same manifest, same
	// HEAD. A fresh `git clone` wouldn't have the local manifest, and
	// hydrating it from scratch would be a separate test concern. Race
	// tests want identical initial conditions; copy gives us that.
	cloneB := mirrorClone(t, cloneA)

	preR2Tip := reviewTip(t, cloneA, "R2")
	if reviewTip(t, cloneB, "R2") != preR2Tip {
		t.Fatalf("mirror clone diverged from source before amend")
	}

	// Each clone amends R2 with its own content. Local amends are
	// independent — the race is at push time.
	amendR2 := func(clone, marker string) {
		mustGS(t, clone, "checkout", "R2")
		writeFile(t, clone, "r2.txt", "r2 amended by "+marker+"\n")
		mustGS(t, clone, "add", "r2.txt")
		mustGS(t, clone, "amend", "-m", "R2 amended by "+marker)
	}
	amendR2(cloneA, "A")
	amendR2(cloneB, "B")

	// Fire both pushes from a start barrier so they reach the server as
	// close to simultaneously as scheduling allows. We're not trying to
	// prove they truly raced — if one happens to land first, the test is
	// still meaningful (it pins the stale-amend rejection path). What we're
	// preventing is the race silently producing two "winners."
	type pushResult struct {
		clone  string
		stdout string
		stderr string
		err    error
	}
	results := make([]pushResult, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, clone := range []string{cloneA, cloneB} {
		wg.Add(1)
		go func(i int, clone string) {
			defer wg.Done()
			cmd := exec.Command(binGS, "push")
			cmd.Dir = clone
			cmd.Env = append(os.Environ(), "HOME="+homeDir)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			<-start
			err := cmd.Run()
			results[i] = pushResult{clone: clone, stdout: stdout.String(), stderr: stderr.String(), err: err}
		}(i, clone)
	}
	close(start)
	wg.Wait()

	winners := 0
	losers := 0
	var winner, loser pushResult
	for _, r := range results {
		if r.err == nil {
			winners++
			winner = r
		} else {
			losers++
			loser = r
		}
	}
	if winners != 1 || losers != 1 {
		t.Fatalf("expected exactly one winner and one loser, got winners=%d losers=%d\nresult[0]: err=%v\nstdout:\n%s\nstderr:\n%s\n---\nresult[1]: err=%v\nstdout:\n%s\nstderr:\n%s",
			winners, losers,
			results[0].err, results[0].stdout, results[0].stderr,
			results[1].err, results[1].stdout, results[1].stderr)
	}

	// The loser must say *something* — a silent non-zero exit is worse than
	// a noisy one because it gives the human nothing to act on.
	loserOut := loser.stdout + loser.stderr
	if strings.TrimSpace(loserOut) == "" {
		t.Errorf("loser exited non-zero with no output; user has nothing to diagnose from")
	}
	// gs push is atomic (issue #271): a loser whose branch update is refused
	// never delivers its manifest either, so post-receive never sees a
	// manifest-only update it has to refuse to record.
	if strings.Contains(loserOut, "recording the push failed") {
		t.Errorf("loser's push reached post-receive with a partial update (non-atomic push?):\n%s", loserOut)
	}

	// Server's view of R2 must equal the winner's local R2 tip; the loser's
	// amend must not be on the server.
	winnerR2 := reviewTip(t, winner.clone, "R2")
	loserR2 := reviewTip(t, loser.clone, "R2")
	if winnerR2 == loserR2 {
		t.Fatalf("winner and loser have the same local R2 tip (%s) — amends weren't independent", winnerR2)
	}
	serverR2 := serverReviewTip(t, repo, "R2")
	if serverR2 != winnerR2 {
		t.Errorf("server R2 tip = %s; want winner's %s (loser=%s, pre-race=%s)",
			serverR2, winnerR2, loserR2, preR2Tip)
	}

	// R3 must have been rebased onto the winning R2.
	serverR3 := serverReviewTip(t, repo, "R3")
	r3Parent := strings.TrimSpace(mustGitIn(t, winner.clone, "rev-parse", serverR3+"^"))
	if r3Parent != serverR2 {
		t.Errorf("R3 parent on server = %s; expected to equal R2 tip %s after rebase", r3Parent, serverR2)
	}

	// A fresh clone must land on a coherent feat tip — same SHA the server
	// thinks R3 is at. The fresh workdir won't have a .gitstack/ manifest
	// (that's locally hydrated, not git-tracked), so this check is on git
	// refs only. Coverage of the server-side manifest is via serverReviewTip
	// above.
	fresh := cloneExistingRepo(t, repo)
	mustGitIn(t, fresh, "checkout", "-q", "feat")
	if got := strings.TrimSpace(mustGitIn(t, fresh, "rev-parse", "HEAD")); got != serverR3 {
		t.Errorf("fresh clone HEAD = %s; server R3 = %s", got, serverR3)
	}

	// The server's manifest ref describes the branch it sits beside: the
	// loser's manifest did not land without its branch (issue #271).
	mustGitIn(t, fresh, "fetch", "-q", "origin", "+refs/gitstack/branches/feat/manifest:refs/itest/manifest")
	var m manifest.Manifest
	if err := json.Unmarshal([]byte(mustGitIn(t, fresh, "cat-file", "blob", "refs/itest/manifest")), &m); err != nil {
		t.Fatalf("parse server manifest: %v", err)
	}
	if m.BranchTip != serverR3 {
		t.Errorf("server manifest branch_tip = %s; server feat tip = %s (loser's manifest landed without its branch)", m.BranchTip, serverR3)
	}

}

// cloneExistingRepo makes a second clone of an already-created repo (the one
// returned by newRepoAndClone), configured as alice. Mirrors what
// reviews_list_test.go does inline; lifted to a helper because the race
// test reaches for it for the post-race coherency check.
func cloneExistingRepo(t *testing.T, repo string) string {
	t.Helper()
	dir := t.TempDir()
	cloneURL := serverURL + "/" + repo + ".git"
	if out, err := exec.Command("git", "clone", "-q", cloneURL, dir).CombinedOutput(); err != nil {
		t.Fatalf("clone %s: %v\n%s", repo, err, out)
	}
	mustGitIn(t, dir, "config", "user.email", "alice@gitstack.test")
	mustGitIn(t, dir, "config", "user.name", "alice")
	return dir
}

// mirrorClone duplicates an existing working tree (including .git and the
// workdir-local .gitstack/branch-reviews.json manifest) into a new tempdir.
// Use when you want two independent processes to act on byte-identical
// starting state — a fresh `git clone` wouldn't carry the local manifest.
func mirrorClone(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	// cp -a preserves the directory structure plus permissions, which
	// matters for .git/hooks and friends.
	if out, err := exec.Command("cp", "-a", src+"/.", dst).CombinedOutput(); err != nil {
		t.Fatalf("mirror clone %s -> %s: %v\n%s", src, dst, err, out)
	}
	return dst
}
