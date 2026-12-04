package githubinbound_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock/repolocktest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// setPRHead mutates the seeded PR row's HeadSHA in place (simulating a
// `synchronize` projection update) without appending a duplicate row.
func (f *fakeStore) setPRHead(ns, name string, number int, head string) {
	for i := range f.pullRequests {
		pr := &f.pullRequests[i]
		if pr.Namespace == ns && pr.Name == name && pr.Number == number {
			pr.HeadSHA = head
		}
	}
}

// setPRState mutates the seeded PR row's State/Merged in place (simulating a
// closed/merged projection update).
func (f *fakeStore) setPRState(ns, name string, number int, state string, merged bool) {
	for i := range f.pullRequests {
		pr := &f.pullRequests[i]
		if pr.Namespace == ns && pr.Name == name && pr.Number == number {
			pr.State = state
			pr.Merged = merged
		}
	}
}

// realRunGit is the production-equivalent git exec seam used in tests: it shells
// out to git against a real bare repo, so the materializer's fetch/ref/manifest
// plumbing exercises true git behavior without any network.
func realRunGit(ctx context.Context, bare string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--git-dir", bare}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return out.Bytes(), &gitError{args: args, stderr: errb.String(), err: err}
	}
	return out.Bytes(), nil
}

type gitError struct {
	args   []string
	stderr string
	err    error
}

func (e *gitError) Error() string {
	return "git " + strings.Join(e.args, " ") + ": " + e.err.Error() + "\n" + e.stderr
}

// mustGitDir runs git against an explicit --git-dir and fails the test on error.
func mustGitDir(t *testing.T, bare string, args ...string) string {
	t.Helper()
	out, err := realRunGit(context.Background(), bare, args...)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// initBareRepo creates a throwaway bare repo.
func initBareRepo(t *testing.T, dir string) string {
	t.Helper()
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v\n%s", err, out)
	}
	return dir
}

// commitInBare authors a commit object (file blob -> tree -> commit) directly in
// a bare repo and points refName at it. Returns the commit SHA. parent may be
// "".
func commitInBare(t *testing.T, bare, refName, fileName, content, parent string) string {
	t.Helper()
	blob, err := refs.HashObject(context.Background(), bare, []byte(content))
	if err != nil {
		t.Fatalf("hash-object: %v", err)
	}
	tree, err := refs.MakeTree(context.Background(), bare, []refs.TreeEntry{{Name: fileName, SHA: blob}})
	if err != nil {
		t.Fatalf("mktree: %v", err)
	}
	commit, err := refs.CommitTree(context.Background(), bare, refs.CommitTreeArgs{
		Tree:           tree,
		Parent:         parent,
		AuthorName:     "tester",
		AuthorEmail:    "tester@example.com",
		AuthorWhen:     "2026-06-13T00:00:00Z",
		CommitterName:  "tester",
		CommitterEmail: "tester@example.com",
		CommitterWhen:  "2026-06-13T00:00:00Z",
		Message:        "msg " + content,
	})
	if err != nil {
		t.Fatalf("commit-tree: %v", err)
	}
	mustGitDir(t, bare, "update-ref", refName, commit)
	return commit
}

// prMaterializer drives the git side's PR operations by ns/name, the way
// the webhook receiver and the backfill poller do.
type prMaterializer struct {
	prs *local.PullRequests
	cb  *gitcallbacks.PullRequests
}

func (m prMaterializer) Materialize(ctx context.Context, ns, name string, number int) error {
	_, err := m.prs.MaterializePR(ctx, registeredID(ns, name), number, nil)
	return err
}

func (m prMaterializer) Eject(ctx context.Context, ns, name, reviewID string) error {
	_, err := m.prs.EjectPR(ctx, registeredID(ns, name), reviewID)
	return err
}

// registeredID names ns/name as the app would after its registry lookup:
// by the repo's test id, or with no id for a name no repo could be
// registered under.
func registeredID(ns, name string) gitserver.RepoID {
	id := repotest.RepoID(ns, name)
	if gsrepo.Validate(ns, name) != nil {
		id.ID = ""
	}
	return id
}

// prFix bundles the moving parts a materializer test needs.
type prFix struct {
	m      prMaterializer
	st     *fakeStore
	bare   string // server bare
	source string // "GitHub" source bare carrying refs/pull/<n>/head
	head   string // initial PR head SHA
	base   string // base commit SHA
}

// prFixture wires up a source ("GitHub") bare repo carrying refs/pull/<n>/head
// and a server bare repo, plus a fakeStore seeded with a PR row.
func prFixture(t *testing.T, number int) prFix {
	t.Helper()
	return prFixtureWith(t, number, func(st *fakeStore) githubinbound.Store { return st })
}

// prFixtureWith is prFixture with the projection the materializer reads and
// writes wrapped by wrap. The server bare sits where the repo root layout
// puts acme/app.
func prFixtureWith(t *testing.T, number int, wrap func(*fakeStore) githubinbound.Store) prFix {
	t.Helper()
	root := t.TempDir()
	source := initBareRepo(t, filepath.Join(root, "source.git"))
	serverBare := initBareRepo(t, repotest.Path(filepath.Join(root, "repos"), "acme", "app"))

	// Base commit lives on main of both repos.
	base := commitInBare(t, source, "refs/heads/main", "README.md", "base\n", "")
	mustGitDir(t, serverBare, "fetch", source, "+refs/heads/main:refs/heads/main")

	// PR head: one commit on top of base, published under refs/pull/<n>/head in
	// the source ("GitHub") repo — the exact ref the materializer fetches.
	headRef := "refs/pull/" + itoa(number) + "/head"
	head := commitInBare(t, source, headRef, "feature.txt", "hello\n", base)

	st := &fakeStore{}
	_ = st.UpsertPullRequest(context.Background(), githubinbound.PullRequest{
		Namespace: "acme", Name: "app", Number: number,
		Title: "Add feature", State: "open",
		BaseRef: "main", BaseSHA: base, HeadSHA: head,
		HeadRef: "feature", CreatedAt: "2026-06-13T00:00:00Z",
	})

	remoteOf := func(_ context.Context, ns, name string) (string, error) {
		return source, nil
	}
	cb := gitcallbacks.NewPullRequests(wrap(st), remoteOf)
	prs := local.NewPullRequests(filepath.Join(root, "repos"), "00000000000000000000SYSTEM", cb)
	prs.SetRunGit(realRunGit)
	return prFix{m: prMaterializer{prs: prs, cb: cb}, st: st, bare: serverBare, source: source, head: head, base: base}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestMaterializeCreatesReviewAndBranch(t *testing.T) {
	f := prFixture(t, 7)
	m, st, bare, head, base := f.m, f.st, f.bare, f.head, f.base
	ctx := context.Background()
	if err := m.Materialize(ctx, "acme", "app", 7); err != nil {
		t.Fatalf("materialize: %v", err)
	}

	pr, ok, err := st.GetPullRequest(ctx, "acme", "app", 7)
	if err != nil || !ok {
		t.Fatalf("get pr: ok=%v err=%v", ok, err)
	}
	if pr.ReviewID == "" {
		t.Fatalf("review_id not set on PR row")
	}
	rev, _, err := storetest.LoadReview(ctx, bare, pr.ReviewID)
	if err != nil {
		t.Fatalf("load review %s: %v", pr.ReviewID, err)
	}
	if rev.Origin != "github-pr" || rev.OriginRef != "7" {
		t.Errorf("Origin=%q OriginRef=%q; want github-pr/7", rev.Origin, rev.OriginRef)
	}
	if rev.BranchName != "gh-pr/7" {
		t.Errorf("BranchName=%q; want gh-pr/7", rev.BranchName)
	}
	if rev.BaseBranch != "main" {
		t.Errorf("BaseBranch=%q; want main", rev.BaseBranch)
	}
	if rev.Status != store.StatusOpen {
		t.Errorf("Status=%q; want open", rev.Status)
	}
	if len(rev.Patchsets) != 1 {
		t.Fatalf("patchsets=%d; want 1", len(rev.Patchsets))
	}
	ps := rev.Patchsets[0]
	if ps.Num != 1 || ps.TipSHA != head || ps.BaseSHA != base {
		t.Errorf("ps={Num:%d Tip:%s Base:%s}; want {1 %s %s}", ps.Num, ps.TipSHA, ps.BaseSHA, head, base)
	}
	if ps.TipTreeSHA == "" || ps.BaseTreeSHA == "" {
		t.Errorf("tree SHAs unset: tip=%q base=%q", ps.TipTreeSHA, ps.BaseTreeSHA)
	}
	if len(ps.CommitSHAs) != 1 || ps.CommitSHAs[0] != head {
		t.Errorf("CommitSHAs=%v; want [%s]", ps.CommitSHAs, head)
	}
	if ps.BranchPushID == "" {
		t.Errorf("BranchPushID unset")
	}

	// Branch ref points at the head.
	if got := mustGitDir(t, bare, "rev-parse", "refs/heads/gh-pr/7"); got != head {
		t.Errorf("gh-pr/7 = %s; want %s", got, head)
	}
	// Manifest blob written at ManifestRef and decodes to a stack-of-one.
	mRef, _ := refs.ManifestRef("gh-pr/7")
	blobSHA := mustGitDir(t, bare, "rev-parse", mRef)
	body := mustGitDir(t, bare, "cat-file", "-p", blobSHA)
	man, err := manifest.UnmarshalBlob([]byte(body + "\n"))
	if err != nil {
		t.Fatalf("manifest decode: %v", err)
	}
	if man.Branch != "gh-pr/7" || man.BranchTip != head {
		t.Errorf("manifest branch=%q tip=%q", man.Branch, man.BranchTip)
	}
	if len(man.Reviews) != 1 || man.Reviews[0].ReviewID != pr.ReviewID || man.Reviews[0].TipSHA != head {
		t.Errorf("manifest reviews=%v", man.Reviews)
	}
	// GC pin written.
	pinRef, _ := refs.PatchsetRef(pr.ReviewID, 1)
	if got := mustGitDir(t, bare, "rev-parse", pinRef); got != head {
		t.Errorf("patchset pin = %s; want %s", got, head)
	}
}

// TestMaterializeFetchesBaseAfterBaseBranchAdvances reproduces the production
// failure where a repo's base branch advances on GitHub after import, so the
// PR's recorded base SHA is a commit the server bare never received. The PR head
// forks from an OLDER base, so fetching refs/pull/<n>/head does not pull the new
// base commit; buildPatchset's tree(base) lookup then fails with "unknown
// revision" and the PR never materializes. Materialize must fetch the PR's base
// branch so the base commit is present regardless of how far main has moved.
func TestMaterializeFetchesBaseAfterBaseBranchAdvances(t *testing.T) {
	root := t.TempDir()
	source := initBareRepo(t, filepath.Join(root, "source.git"))
	serverBare := initBareRepo(t, repotest.Path(filepath.Join(root, "repos"), "acme", "app"))
	ctx := context.Background()

	// Import-time snapshot: the server mirror has main at baseOld.
	baseOld := commitInBare(t, source, "refs/heads/main", "README.md", "base\n", "")
	mustGitDir(t, serverBare, "fetch", source, "+refs/heads/main:refs/heads/main")

	// PR head forks from baseOld, published under refs/pull/20/head.
	head := commitInBare(t, source, "refs/pull/20/head", "feature.txt", "hello\n", baseOld)

	// main advances on GitHub to baseNew — a sibling of the PR head off baseOld,
	// so it is NOT an ancestor of the head and is absent from the server mirror.
	baseNew := commitInBare(t, source, "refs/heads/main", "CHANGELOG.md", "v2\n", baseOld)
	if _, err := realRunGit(ctx, serverBare, "rev-parse", "--verify", "--quiet", baseNew+"^{commit}"); err == nil {
		t.Fatalf("precondition: baseNew %s should be absent from the server bare", baseNew)
	}

	st := &fakeStore{}
	// GitHub reports base.sha as the current base-branch head (baseNew).
	_ = st.UpsertPullRequest(ctx, githubinbound.PullRequest{
		Namespace: "acme", Name: "app", Number: 20,
		Title: "Add feature", State: "open",
		BaseRef: "main", BaseSHA: baseNew, HeadSHA: head,
		HeadRef: "feature", CreatedAt: "2026-06-13T00:00:00Z",
	})
	remoteOf := func(_ context.Context, _, _ string) (string, error) { return source, nil }
	prs := local.NewPullRequests(filepath.Join(root, "repos"), "00000000000000000000SYSTEM", gitcallbacks.NewPullRequests(st, remoteOf))
	prs.SetRunGit(realRunGit)
	m := prMaterializer{prs: prs}

	if err := m.Materialize(ctx, "acme", "app", 20); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	pr, ok, err := st.GetPullRequest(ctx, "acme", "app", 20)
	if err != nil || !ok || pr.ReviewID == "" {
		t.Fatalf("review not created: ok=%v err=%v reviewID=%q", ok, err, pr.ReviewID)
	}
	rev, _, err := storetest.LoadReview(ctx, serverBare, pr.ReviewID)
	if err != nil {
		t.Fatalf("load review %s: %v", pr.ReviewID, err)
	}
	if len(rev.Patchsets) != 1 {
		t.Fatalf("patchsets=%d; want 1", len(rev.Patchsets))
	}
	if ps := rev.Patchsets[0]; ps.BaseSHA != baseNew || ps.BaseTreeSHA == "" {
		t.Errorf("patchset base=%q baseTree=%q; want base %s with a resolved tree", ps.BaseSHA, ps.BaseTreeSHA, baseNew)
	}
}

func TestMaterializeIdempotent(t *testing.T) {
	f := prFixture(t, 8)
	m, st, bare := f.m, f.st, f.bare
	ctx := context.Background()
	if err := m.Materialize(ctx, "acme", "app", 8); err != nil {
		t.Fatalf("materialize #1: %v", err)
	}
	pr1, _, _ := st.GetPullRequest(ctx, "acme", "app", 8)
	if err := m.Materialize(ctx, "acme", "app", 8); err != nil {
		t.Fatalf("materialize #2: %v", err)
	}
	pr2, _, _ := st.GetPullRequest(ctx, "acme", "app", 8)
	if pr1.ReviewID != pr2.ReviewID {
		t.Fatalf("review_id changed: %s -> %s", pr1.ReviewID, pr2.ReviewID)
	}
	// Still exactly one review, still one patchset (head unchanged).
	all, err := storetest.ListReviews(ctx, bare, store.Filter{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(all) != 1 {
		t.Fatalf("reviews=%d; want 1", len(all))
	}
	if len(all[0].Patchsets) != 1 {
		t.Fatalf("patchsets=%d; want 1 (no append on unchanged head)", len(all[0].Patchsets))
	}
}

func TestMaterializeAppendsOnSynchronize(t *testing.T) {
	f := prFixture(t, 9)
	m, st, bare, firstHead := f.m, f.st, f.bare, f.head
	ctx := context.Background()
	if err := m.Materialize(ctx, "acme", "app", 9); err != nil {
		t.Fatalf("materialize #1: %v", err)
	}
	pr, _, _ := st.GetPullRequest(ctx, "acme", "app", 9)
	reviewID := pr.ReviewID

	// Advance the PR head in the source repo and update the projection row.
	newHead := commitInBare(t, f.source, "refs/pull/9/head", "feature2.txt", "more\n", firstHead)
	st.setPRHead("acme", "app", 9, newHead)

	if err := m.Materialize(ctx, "acme", "app", 9); err != nil {
		t.Fatalf("materialize #2: %v", err)
	}
	rev, _, err := storetest.LoadReview(ctx, bare, reviewID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(rev.Patchsets) != 2 {
		t.Fatalf("patchsets=%d; want 2", len(rev.Patchsets))
	}
	ps2 := rev.Patchsets[1]
	if ps2.Num != 2 || ps2.TipSHA != newHead {
		t.Errorf("ps2={Num:%d Tip:%s}; want {2 %s}", ps2.Num, ps2.TipSHA, newHead)
	}
	if ps2.OldTipSHA != firstHead {
		t.Errorf("ps2.OldTipSHA=%s; want %s", ps2.OldTipSHA, firstHead)
	}
	if got := mustGitDir(t, bare, "rev-parse", "refs/heads/gh-pr/9"); got != newHead {
		t.Errorf("branch ref=%s; want %s (re-pointed)", got, newHead)
	}
	// GC pin written for the appended patchset.
	pinRef, _ := refs.PatchsetRef(reviewID, 2)
	if got := mustGitDir(t, bare, "rev-parse", pinRef); got != newHead {
		t.Errorf("patchset pin = %s; want %s", got, newHead)
	}
}

// TestMaterializeHealsDuplicateReviews seeds a second review for one PR (as a
// lost create race would leave behind) and asserts a subsequent materialize
// collapses it back to the single canonical review the projection points at.
func TestMaterializeHealsDuplicateReviews(t *testing.T) {
	f := prFixture(t, 11)
	m, st, bare := f.m, f.st, f.bare
	ctx := context.Background()

	if err := m.Materialize(ctx, "acme", "app", 11); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	pr, _, _ := st.GetPullRequest(ctx, "acme", "app", 11)
	canonical := pr.ReviewID

	// Forge a duplicate review for the same PR/branch with a fresh id, exactly
	// as a second racing create() would — projection pointer stays at canonical.
	dupNum, err := storetest.AllocateReviewID(ctx, bare)
	if err != nil {
		t.Fatalf("allocate dup id: %v", err)
	}
	dupID := fmt.Sprintf("R%d", dupNum)
	if _, err := storetest.SaveReview(ctx, bare, &store.Review{
		ReviewID: dupID, Repo: "acme/app", BranchName: "gh-pr/11", BaseBranch: "main",
		PositionInStack: 1, AuthorULID: "00000000000000000000SYSTEM",
		Title: "dup", Status: store.StatusOpen, CreatedAt: "2026-06-13T01:00:00Z",
		Origin: "github-pr", OriginRef: "11",
		Patchsets: []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial, TipSHA: f.head}},
	}, ""); err != nil {
		t.Fatalf("save dup review: %v", err)
	}
	if all, _ := storetest.ListReviews(ctx, bare, store.Filter{}); len(all) != 2 {
		t.Fatalf("setup: reviews=%d; want 2", len(all))
	}

	if err := m.Materialize(ctx, "acme", "app", 11); err != nil {
		t.Fatalf("materialize #2: %v", err)
	}
	all, err := storetest.ListReviews(ctx, bare, store.Filter{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(all) != 1 {
		t.Fatalf("reviews=%d; want 1 after dedupe", len(all))
	}
	if all[0].ReviewID != canonical {
		t.Fatalf("survivor=%s; want canonical %s", all[0].ReviewID, canonical)
	}
	if _, _, err := storetest.LoadReview(ctx, bare, dupID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("duplicate review %s still present: err=%v", dupID, err)
	}
}

// TestMaterializeConcurrentSinglePRNoDuplicate fires Materialize for one PR from
// many goroutines (poll + webhook racing) and asserts exactly one review is
// created — the per-repo lock must serialize the create check.
func TestMaterializeConcurrentSinglePRNoDuplicate(t *testing.T) {
	f := prFixture(t, 12)
	m, bare := f.m, f.bare
	ctx := context.Background()

	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); errs[i] = m.Materialize(ctx, "acme", "app", 12) }(i)
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("materialize[%d]: %v", i, e)
		}
	}
	all, err := storetest.ListReviews(ctx, bare, store.Filter{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(all) != 1 {
		t.Fatalf("reviews=%d; want exactly 1 under concurrent materialize", len(all))
	}
}

// TestMaterializeWaitsForRepoLock: Materialize and Eject write review records,
// branch refs and manifest refs, so they must wait on the same per-repo lock
// that pushes, lands and abandons hold, not a lock of their own.
func TestMaterializeWaitsForRepoLock(t *testing.T) {
	f := prFixture(t, 14)
	ctx := context.Background()

	assertWaitsForLock(t, f.bare, "materialize", func() error {
		return f.m.Materialize(ctx, "acme", "app", 14)
	})
	pr, _, _ := f.st.GetPullRequest(ctx, "acme", "app", 14)
	if pr.ReviewID == "" {
		t.Fatal("materialize did not create a review")
	}
	assertWaitsForLock(t, f.bare, "eject", func() error {
		return f.m.Eject(ctx, "acme", "app", pr.ReviewID)
	})
}

// assertWaitsForLock runs op while the test holds repolock for bare and fails
// if op finishes before the lock is released.
func assertWaitsForLock(t *testing.T, bare, name string, op func() error) {
	t.Helper()
	unlock := repolocktest.HoldWrite(bare)
	done := make(chan error, 1)
	go func() { done <- op() }()
	select {
	case err := <-done:
		unlock()
		t.Fatalf("%s finished (err=%v) while the repo lock was held", name, err)
	case <-time.After(300 * time.Millisecond):
	}
	unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not finish after the repo lock was released", name)
	}
}

// TestMaterializeClosedBeforeFirstSyncCreatesNoReview covers a PR first seen
// already closed (no synthetic review yet): it must not mint a live open review
// or gh-pr branch for a dead PR — the bug where the terminal check was gated
// behind an existing review, so create() ran instead.
func TestMaterializeClosedBeforeFirstSyncCreatesNoReview(t *testing.T) {
	f := prFixture(t, 13)
	f.st.setPRState("acme", "app", 13, "closed", false)
	ctx := context.Background()

	if err := f.m.Materialize(ctx, "acme", "app", 13); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	all, err := storetest.ListReviews(ctx, f.bare, store.Filter{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(all) != 0 {
		t.Fatalf("reviews=%d; want 0 for an already-closed PR", len(all))
	}
	if _, err := realRunGit(ctx, f.bare, "rev-parse", "--verify", "--quiet", "refs/heads/gh-pr/13"); err == nil {
		t.Fatalf("gh-pr/13 branch created for an already-closed PR")
	}
	if pr, _, _ := f.st.GetPullRequest(ctx, "acme", "app", 13); pr.ReviewID != "" {
		t.Fatalf("pr.ReviewID=%q; want empty", pr.ReviewID)
	}
}

// TestMaterializeMergedBeforeFirstSyncCreatesNoReview is the merged analogue.
func TestMaterializeMergedBeforeFirstSyncCreatesNoReview(t *testing.T) {
	f := prFixture(t, 14)
	f.st.setPRState("acme", "app", 14, "closed", true)
	ctx := context.Background()

	if err := f.m.Materialize(ctx, "acme", "app", 14); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	if all, _ := storetest.ListReviews(ctx, f.bare, store.Filter{}); len(all) != 0 {
		t.Fatalf("reviews=%d; want 0 for an already-merged PR", len(all))
	}
	if _, err := realRunGit(ctx, f.bare, "rev-parse", "--verify", "--quiet", "refs/heads/gh-pr/14"); err == nil {
		t.Fatalf("gh-pr/14 branch created for an already-merged PR")
	}
}

// TestMaterializeClosesExistingReview is the still-working path: a review
// created while the PR was open is abandoned and its branch pruned on close.
func TestMaterializeClosesExistingReview(t *testing.T) {
	f := prFixture(t, 15)
	ctx := context.Background()

	if err := f.m.Materialize(ctx, "acme", "app", 15); err != nil {
		t.Fatalf("materialize open: %v", err)
	}
	pr, _, _ := f.st.GetPullRequest(ctx, "acme", "app", 15)
	reviewID := pr.ReviewID
	if reviewID == "" {
		t.Fatal("no review created while open")
	}

	f.st.setPRState("acme", "app", 15, "closed", false)
	if err := f.m.Materialize(ctx, "acme", "app", 15); err != nil {
		t.Fatalf("materialize closed: %v", err)
	}
	rev, _, err := storetest.LoadReview(ctx, f.bare, reviewID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if rev.Status != store.StatusAbandoned {
		t.Fatalf("status=%q; want abandoned", rev.Status)
	}
	if _, err := realRunGit(ctx, f.bare, "rev-parse", "--verify", "--quiet", "refs/heads/gh-pr/15"); err == nil {
		t.Fatalf("gh-pr/15 branch not pruned after close")
	}
}

func TestMaterializeEjectDetachesAndIsIrreversible(t *testing.T) {
	f := prFixture(t, 10)
	m, st, bare := f.m, f.st, f.bare
	ctx := context.Background()
	if err := m.Materialize(ctx, "acme", "app", 10); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	pr, _, _ := st.GetPullRequest(ctx, "acme", "app", 10)
	reviewID := pr.ReviewID

	if err := m.Eject(ctx, "acme", "app", reviewID); err != nil {
		t.Fatalf("eject: %v", err)
	}
	rev, _, err := storetest.LoadReview(ctx, bare, reviewID)
	if err != nil {
		t.Fatalf("load after eject: %v", err)
	}
	if rev.Origin != "" || rev.OriginRef != "" {
		t.Errorf("origin not cleared: Origin=%q OriginRef=%q", rev.Origin, rev.OriginRef)
	}
	if strings.HasPrefix(rev.BranchName, "gh-pr/") {
		t.Errorf("branch still gh-pr/*: %q", rev.BranchName)
	}
	prAfter, _, _ := st.GetPullRequest(ctx, "acme", "app", 10)
	if prAfter.ReviewID != "" {
		t.Errorf("pr.ReviewID not cleared: %q", prAfter.ReviewID)
	}
	// Idempotent: ejecting again is a no-op (already native).
	if err := m.Eject(ctx, "acme", "app", reviewID); err != nil {
		t.Fatalf("eject #2 (idempotent): %v", err)
	}
	revID2 := rev.ReviewID

	// Irreversible: a subsequent materialize for that PR does NOT re-adopt the
	// ejected review — the PR row stays detached (no review_id) because the
	// projection pointer was cleared and never repaired by eject.
	if err := m.Materialize(ctx, "acme", "app", 10); err != nil {
		t.Fatalf("materialize after eject: %v", err)
	}
	prReadopt, _, _ := st.GetPullRequest(ctx, "acme", "app", 10)
	if prReadopt.ReviewID == revID2 {
		t.Errorf("eject was reversible: PR re-adopted ejected review %s", revID2)
	}
}

// TestMaterializeRejectsNonHexBaseSHA: a projection row whose base_sha is
// not a full hex object id is refused before anything is fetched or
// persisted. pr.BaseSHA is stored verbatim as Patchset.BaseSHA and later
// fed to git positionally, so the boundary applies the store's rule (#253).
func TestMaterializeRejectsNonHexBaseSHA(t *testing.T) {
	for _, tc := range []struct{ name, base, head string }{
		{"option-shaped base", "--exec=touch pwned", ""},
		{"abbreviated base", "abc123", ""},
		{"option-shaped head", "", "--onto=main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := prFixture(t, 9)
			for i := range f.st.pullRequests {
				pr := &f.st.pullRequests[i]
				if tc.base != "" {
					pr.BaseSHA = tc.base
				}
				if tc.head != "" {
					pr.HeadSHA = tc.head
				}
			}
			err := f.m.Materialize(context.Background(), "acme", "app", 9)
			if err == nil {
				t.Fatal("Materialize accepted a non-hex sha")
			}
			if !strings.Contains(err.Error(), "not a full hex object id") {
				t.Errorf("err = %v; want the sha validation error", err)
			}
			pr, _, _ := f.st.GetPullRequest(context.Background(), "acme", "app", 9)
			if pr.ReviewID != "" {
				t.Errorf("review %s was created for a refused row", pr.ReviewID)
			}
			if _, err := realRunGit(context.Background(), f.bare, "rev-parse", "--verify", "refs/heads/gh-pr/9"); err == nil {
				t.Errorf("gh-pr/9 branch was fetched for a refused row")
			}
		})
	}
}

// A GitHub PR title holding text review data cannot store (a NUL
// character, invalid UTF-8) is scrubbed to U+FFFD, never refused: the PR
// still syncs and its review keeps the rest of the title.
func TestMaterializeScrubsUnstorableTitle(t *testing.T) {
	f := prFixture(t, 9)
	ctx := context.Background()
	f.st.pullRequests[0].Title = "fix\x00 the \xff thing"
	if err := f.m.Materialize(ctx, "acme", "app", 9); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	pr, _, err := f.st.GetPullRequest(ctx, "acme", "app", 9)
	if err != nil || pr.ReviewID == "" {
		t.Fatalf("no review for the PR: %+v, %v", pr, err)
	}
	rev, _, err := storetest.LoadReview(ctx, f.bare, pr.ReviewID)
	if err != nil {
		t.Fatal(err)
	}
	if want := "fix� the � thing"; rev.Title != want {
		t.Errorf("title = %q, want %q", rev.Title, want)
	}
}
