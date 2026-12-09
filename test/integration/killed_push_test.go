//go:build integration

package integration_test

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestPushKilledAfterPreReceiveLeavesNothingBehind is the regression guard
// for the killed-push incident. On 2026-09-23 a deploy restart killed a
// receive-pack between the pre-receive hook returning 0 and the ref commit.
// The hook had already written a patchset pin, appended a patchset row,
// applied a thread resolve and recorded the manifest gate, so the pin pointed
// at an object the server never received and every later push to the repo,
// from every client, was refused with "missing necessary objects".
//
// The test holds a real push at exactly that point (see hookwrap_test.go),
// kills the server-side receive-pack, and asserts that:
//
//  1. no ref in the repository changed: not the branch, not the manifest, no
//     pin, no push id, no review record, no op ref;
//  2. the thread the push meant to resolve is still open;
//  3. the same client's next push succeeds first time, with the patchset
//     numbered as if the killed push never happened.
func TestPushKilledAfterPreReceiveLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)
	bare := suiteBare(t, repo)

	m := loadManifest(t, clone)
	r3 := m.Reviews[2].ReviewID
	tipBefore := revParse(t, clone, "HEAD")
	if got := bareRef(t, bare, "refs/heads/feat"); got != tipBefore {
		t.Fatalf("precondition: server feat = %s, local tip = %s", got, tipBefore)
	}
	c1 := submitComment(t, bobToken, repo, r3, "please fix", map[string]any{
		"kind": "line", "commit_sha": tipBefore, "file": "r3.txt", "start_line": 1, "end_line": 1,
	})
	patchsetsBefore := len(reviewPatchsets(t, repo, r3))
	refsBefore := bareRefs(t, bare)

	// The fix that the killed push carries: an amend of the top review that
	// also resolves the thread.
	writeFile(t, clone, "r3.txt", "r3 fixed\n")
	mustGS(t, clone, "add", "r3.txt")
	mustGS(t, clone, "amend", "--no-edit", "--resolves", c1)
	tipAfter := revParse(t, clone, "HEAD")

	coord := holdPreReceiveAfterAccept(t, bare)
	type pushOut struct {
		out string
		err error
	}
	done := make(chan pushOut, 1)
	go func() {
		out, err := runGS(clone, "push")
		done <- pushOut{out, err}
	}()

	// Pre-receive accepted; receive-pack is held before the ref transaction.
	// Kill it the way the deploy restart did.
	pid := coord.waitHeld(t, 30*time.Second)
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill receive-pack %d: %v", pid, err)
	}
	coord.release(t)
	select {
	case res := <-done:
		if res.err == nil {
			t.Fatalf("gs push succeeded although receive-pack was killed:\n%s", res.out)
		}
		if strings.Contains(res.out, "patchset") {
			t.Errorf("killed push reported a patchset:\n%s", res.out)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("gs push did not return after receive-pack was killed")
	}
	restorePreReceive(t, bare)

	// 1. Nothing moved on the server.
	if got := bareRef(t, bare, "refs/heads/feat"); got != tipBefore {
		t.Errorf("feat = %s after killed push; want unchanged %s", got, tipBefore)
	}
	if after := bareRefs(t, bare); after != refsBefore {
		t.Errorf("refs changed under a killed push:\nbefore:\n%s\nafter:\n%s", refsBefore, after)
	}
	if got := len(reviewPatchsets(t, repo, r3)); got != patchsetsBefore {
		t.Errorf("%s has %d patchsets after killed push; want %d", r3, got, patchsetsBefore)
	}
	// 2. The resolve did not apply.
	if c := findComment(listComments(t, repo, r3, 0), c1); c == nil {
		t.Fatalf("comment %s missing on %s", c1, r3)
	} else if threadResolved(c) {
		t.Errorf("thread %s resolved by a push that never landed", c1)
	}

	// 3. The retry from the same clone goes through first time.
	out, err := runGS(clone, "push")
	if err != nil {
		t.Fatalf("retry push after the killed one failed: %v\n%s", err, out)
	}
	if got := bareRef(t, bare, "refs/heads/feat"); got != tipAfter {
		t.Errorf("feat = %s after retry; want %s", got, tipAfter)
	}
	ps := reviewPatchsets(t, repo, r3)
	if len(ps) != patchsetsBefore+1 || ps[len(ps)-1].Num != patchsetsBefore+1 || ps[len(ps)-1].TipSHA != tipAfter {
		t.Errorf("%s patchsets after retry = %+v; want %d patchsets ending in num %d at %s",
			r3, ps, patchsetsBefore+1, patchsetsBefore+1, tipAfter)
	}
	if !strings.Contains(out, "resolved thread "+c1) {
		t.Errorf("retry output missing 'resolved thread %s':\n%s", c1, out)
	}
	if c := findComment(listComments(t, repo, r3, 0), c1); c == nil || !threadResolved(c) {
		t.Errorf("thread %s not resolved after the retry", c1)
	}
	// A fresh client can still push to the repo: the outage was that every
	// client was refused once a dangling pin existed.
	fresh := cloneExistingRepo(t, repo)
	mustGitIn(t, fresh, "checkout", "-q", "-b", "probe")
	commitNewFile(t, fresh, "probe.txt", "probe\n", "probe")
	if out, err := runGS(fresh, "push"); err != nil {
		t.Errorf("probe push from a fresh clone refused after the killed push: %v\n%s", err, out)
	}
}

// reviewPatchset is the slice of a review's patchset the tests compare.
type reviewPatchset struct {
	Num    int    `json:"num"`
	TipSHA string `json:"tip_sha"`
}

// reviewPatchsets reads a review's patchsets from the server.
func reviewPatchsets(t *testing.T, repo, reviewID string) []reviewPatchset {
	t.Helper()
	var out struct {
		Patchsets []reviewPatchset `json:"patchsets"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/"+reviewID, nil, &out)
	return out.Patchsets
}

// bareRef reads one ref from the server's cache of the repo (serverBare),
// synced first.
func bareRef(t *testing.T, bare, ref string) string {
	t.Helper()
	syncBare(t, bare)
	out, err := exec.Command("git", "--git-dir", bare, "rev-parse", "--verify", "--quiet", ref).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// bareRefs lists every ref and its object in the server's cache of the
// repo (serverBare), synced first.
func bareRefs(t *testing.T, bare string) string {
	t.Helper()
	syncBare(t, bare)
	cmd := exec.Command("git", "--git-dir", bare, "for-each-ref", "--format=%(refname) %(objectname)")
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("for-each-ref %s: %v\n%s", bare, err, out)
	}
	return string(out)
}
