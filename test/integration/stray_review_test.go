//go:build integration

package integration_test

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// serverManifestRows returns the review ids of the branch's server manifest,
// in row order (the canonical view gs sync hands out: open rows only).
func serverManifestRows(t *testing.T, repo, branch string) []string {
	t.Helper()
	var out struct {
		Manifest *struct {
			Reviews []struct {
				ReviewID string `json:"review_id"`
			} `json:"reviews"`
		} `json:"manifest"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/branches/"+branch+"/manifest", nil, &out)
	if out.Manifest == nil {
		return nil
	}
	ids := make([]string, 0, len(out.Manifest.Reviews))
	for _, r := range out.Manifest.Reviews {
		ids = append(ids, r.ReviewID)
	}
	return ids
}

// latestCommitCount returns how many commits reviewID's latest patchset
// covers.
func latestCommitCount(t *testing.T, repo, reviewID string) int {
	t.Helper()
	var out struct {
		Patchsets []struct {
			CommitSHAs []string `json:"commit_shas"`
		} `json:"patchsets"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/"+reviewID, nil, &out)
	if len(out.Patchsets) == 0 {
		t.Fatalf("%s has no patchsets", reviewID)
	}
	return len(out.Patchsets[len(out.Patchsets)-1].CommitSHAs)
}

// assertStackIntact checks the server still lists want, in order, and every
// review in it is open: no review lost its row while staying open (a stray).
func assertStackIntact(t *testing.T, repo, branch string, want ...string) {
	t.Helper()
	if got := serverManifestRows(t, repo, branch); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("server manifest rows = %v; want %v", got, want)
	}
	for _, id := range want {
		if got := reviewStatus(t, repo, id); got != "open" {
			t.Errorf("%s status = %q; want open", id, got)
		}
	}
}

// TestFreshCloneReviewCreateStacksOnServerStack pins issue #301's real-world
// stray path. A second clone that checks the branch out with plain git never
// holds the branch's manifest, so `gs review create` carved from an empty
// local stack: the new review covered the whole branch, and its auto-push
// sent a manifest naming only that review. The server accepted it, and
// R1..R3 lost their rows while staying open, strays that later land plans
// swept up and that blocked gs cleanup. The carve must go on top of the
// server's stack instead.
func TestFreshCloneReviewCreateStacksOnServerStack(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	branch := buildNReviewStack(t, clone, 3)

	fresh := cloneExistingRepo(t, repo)
	mustGitIn(t, fresh, "checkout", "-q", branch)
	commitNewFile(t, fresh, "r4.txt", "r4\n", "R4 commit")
	mustGS(t, fresh, "review", "create", "-t", "R4")

	assertStackIntact(t, repo, branch, "R1", "R2", "R3", "R4")
	if n := latestCommitCount(t, repo, "R4"); n != 1 {
		t.Errorf("R4 covers %d commits; want only its own", n)
	}
}

// TestFreshCloneCommitReviewStacksOnServerStack is the same path through the
// one-step `gs commit --review`, which carved only the new commit but still
// pushed a manifest without R1..R3.
func TestFreshCloneCommitReviewStacksOnServerStack(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	branch := buildNReviewStack(t, clone, 3)

	fresh := cloneExistingRepo(t, repo)
	mustGitIn(t, fresh, "checkout", "-q", branch)
	writeFile(t, fresh, "r4.txt", "r4\n")
	mustGitIn(t, fresh, "add", "r4.txt")
	mustGS(t, fresh, "commit", "-m", "R4 commit", "--review", "-t", "R4")

	assertStackIntact(t, repo, branch, "R1", "R2", "R3", "R4")
	if n := latestCommitCount(t, repo, "R4"); n != 1 {
		t.Errorf("R4 covers %d commits; want only its own", n)
	}
}

// TestPushLeavingOutOpenReviewRefused pins the server-side backstop for
// clients that still push a manifest without an open review's row (an old gs,
// a hand-edited manifest): the push is refused with the way out, and the
// review keeps its row.
func TestPushLeavingOutOpenReviewRefused(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	branch := buildNReviewStack(t, clone, 3)

	m := loadManifest(t, clone)
	m.Reviews = []manifest.ManifestRow{m.Reviews[0], m.Reviews[2]}
	if err := manifest.Save(clone, m); err != nil {
		t.Fatal(err)
	}
	out, err := runGS(clone, "push")
	if err == nil {
		t.Fatalf("push leaving out open R2 accepted:\n%s", out)
	}
	for _, want := range []string{"leaves out open review(s) R2", "gs sync", "gs push"} {
		if !strings.Contains(out, want) {
			t.Errorf("refusal does not mention %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "gs review abandon") {
		t.Errorf("refusal invites gs review abandon; the way out is gs sync then gs push:\n%s", out)
	}
	assertStackIntact(t, repo, branch, "R1", "R2", "R3")

	// The way out the refusal names works: sync restores R2's row, push goes
	// through.
	mustGS(t, clone, "sync")
	mustGS(t, clone, "push")
	assertStackIntact(t, repo, branch, "R1", "R2", "R3")
}

// TestOldClientFreshCloneCarveRecovers covers a checkout already stuck by a
// gs from before carves went on top of the server stack: a fresh clone
// allocated R4 over its new commit and saved a manifest naming only R4, so
// its push is refused for leaving out R1..R3. gs sync must put the server's
// rows under R4 (reusing the refused review) instead of refusing to reset
// the branch, and the stack must then push, land, and clean up normally.
func TestOldClientFreshCloneCarveRecovers(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	branch := buildNReviewStack(t, clone, 3)

	fresh := cloneExistingRepo(t, repo)
	mustGitIn(t, fresh, "checkout", "-q", branch)
	commitNewFile(t, fresh, "r4.txt", "r4\n", "R4 commit")
	head := revParse(t, fresh, "HEAD")

	// What the old client did: allocate the review, then write a manifest
	// holding only its own row.
	var created struct {
		ReviewID string `json:"review_id"`
	}
	apiPost(t, aliceToken, repoBase(repo)+"/reviews", map[string]any{
		"branch":         branch,
		"title":          "R4",
		"slice_base_sha": revParse(t, fresh, "HEAD~1"),
		"slice_tip_sha":  head,
	}, &created)
	if created.ReviewID != "R4" {
		t.Fatalf("allocated %q; want R4", created.ReviewID)
	}
	if err := manifest.Save(fresh, &manifest.Manifest{
		Branch:    branch,
		BranchTip: head,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R4", TipSHA: head}},
	}); err != nil {
		t.Fatal(err)
	}

	out, err := runGS(fresh, "push")
	if err == nil {
		t.Fatalf("push leaving out R1..R3 accepted:\n%s", out)
	}
	for _, want := range []string{"leaves out open review(s) R1, R2, R3", "gs sync", "gs push"} {
		if !strings.Contains(out, want) {
			t.Errorf("refusal does not mention %q:\n%s", want, out)
		}
	}
	if pr, _ := manifest.LoadPushRejected(fresh); pr == nil {
		t.Fatal("refused push did not set the push-rejected latch")
	}

	out = mustGS(t, fresh, "sync")
	if !strings.Contains(out, "your stack was missing the server's R1, R2, R3; added them under R4") {
		t.Errorf("sync did not report the heal:\n%s", out)
	}
	mustGS(t, fresh, "push")
	assertStackIntact(t, repo, branch, "R1", "R2", "R3", "R4")
	if n := latestCommitCount(t, repo, "R4"); n != 1 {
		t.Errorf("R4 covers %d commits; want only its own", n)
	}

	for _, id := range []string{"R1", "R2", "R3", "R4"} {
		lgtmAs(t, bobToken, repo, id)
	}
	mustGS(t, fresh, "submit", "--stack")
	for _, id := range []string{"R1", "R2", "R3", "R4"} {
		if got := reviewStatus(t, repo, id); got != "landed" {
			t.Errorf("%s status = %q; want landed", id, got)
		}
	}
	if out, err := runGS(fresh, "cleanup", "--dry-run", branch); err != nil {
		t.Errorf("gs cleanup --dry-run %s refused after the whole stack landed: %v\n%s", branch, err, out)
	}
	if code, body := apiCallRaw(t, "GET", aliceToken, repoBase(repo)+"/reviews/R5", nil); code != 404 {
		t.Errorf("GET R5 = %d %s; want 404 (the heal must reuse R4, not carve a new review)", code, body)
	}
}

// dropServerManifestRow rewrites the server's manifest for branch without
// reviewID's row, behind the server: the state a push that dropped the row
// left behind before the server refused such pushes. The server refuses
// that push now, so the fixture pushes the new manifest's blob through the
// server in a commit of its own and moves the manifest ref to it in the
// truth. Fixture only; it bypasses the hooks, so the test must not push
// afterwards.
func dropServerManifestRow(t *testing.T, repo, branch, reviewID string) {
	t.Helper()
	bare := suiteBare(t, repo)
	ref := "refs/gitstack/branches/" + branch + "/manifest"
	old := strings.TrimSpace(cacheGit(t, bare, "rev-parse", ref))
	var m manifest.Manifest
	if err := json.Unmarshal([]byte(cacheGit(t, bare, "cat-file", "-p", ref)), &m); err != nil {
		t.Fatal(err)
	}
	var kept []manifest.ManifestRow
	for _, row := range m.Reviews {
		if row.ReviewID != reviewID {
			kept = append(kept, row)
		}
	}
	m.Reviews = kept
	body, err := manifest.MarshalBlob(&m)
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	git := func(stdin string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", work}, args...)...)
		cmd.Env = bareGitEnv()
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v%s", args, err, exitStderr(err))
		}
		return strings.TrimSpace(string(out))
	}
	git("", "init", "-q")
	blob := git(string(body), "hash-object", "-w", "--stdin")
	tree := git("100644 blob "+blob+"\tmanifest.json\n", "mktree")
	pushFixtureObjects(t, work, repo, git("", "commit-tree", tree, "-m", "the manifest fixture's blob"))
	ns, name, _ := strings.Cut(repo, "/")
	truthMove(t, suiteDataDir(), serverRepoID(t, suiteDataDir(), ns, name), ref, old, blob)
}

// TestExistingStrayStaysOutOfLandAndCleanup covers a stray already on a
// server (made before pushes that drop an open row were refused): R1 is
// open with a patchset but its row is gone, so the stack is R2, R3. Landing
// the stack must leave R1 out (it has no LGTM, so sweeping it in refused the
// whole land), cleanup's refusal must name the way out, and abandoning R1
// from the CLI must work although this checkout's stack never listed it.
// R2 records its base at R1's tip, so R1's commits sit under R2 in no
// review: the land refuses (foreign_base) until gs review rebase --stack
// --onto main replays only R2 and R3 onto main.
func TestExistingStrayStaysOutOfLandAndCleanup(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	branch := buildNReviewStack(t, clone, 3)
	dropServerManifestRow(t, repo, branch, "R1")
	mustGS(t, clone, "sync")
	lgtmAs(t, bobToken, repo, "R2")
	lgtmAs(t, bobToken, repo, "R3")

	if out, err := runGS(clone, "submit", "--stack"); err == nil || !strings.Contains(out, "foreign_base") {
		t.Fatalf("submit --stack with R1's commits under R2 (err=%v); want a foreign_base refusal:\n%s", err, out)
	}
	mustGS(t, clone, "review", "rebase", "--stack", "--onto", "main")
	mustGS(t, clone, "sync")
	if out, err := runGS(clone, "submit", "--stack"); err != nil {
		t.Fatalf("submit --stack beside stray R1: %v\n%s", err, out)
	}
	for id, want := range map[string]string{"R1": "open", "R2": "landed", "R3": "landed"} {
		if got := reviewStatus(t, repo, id); got != want {
			t.Errorf("%s status = %q; want %s", id, got, want)
		}
	}

	out, err := runGS(clone, "cleanup", "--dry-run", branch)
	if err == nil || !strings.Contains(out, "gs review abandon R1") {
		t.Fatalf("cleanup --dry-run with stray R1 open (err=%v) does not point at the abandon:\n%s", err, out)
	}
	mustGS(t, clone, "review", "abandon", "R1", "--reason", "left over")
	if got := reviewStatus(t, repo, "R1"); got != "abandoned" {
		t.Errorf("R1 status = %q; want abandoned", got)
	}
	mustGS(t, clone, "cleanup", "--dry-run", branch)
}
