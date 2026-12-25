package syncop

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/gs/lane"
	"github.com/alethi-dev/gitstack/internal/gs/push"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

const (
	sha1 = "1111111111111111111111111111111111111111"
	sha2 = "2222222222222222222222222222222222222222"
	sha3 = "3333333333333333333333333333333333333333"
)

func demoManifest() *manifest.Manifest {
	return &manifest.Manifest{
		Branch:    "add-auth",
		BranchTip: sha2,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: sha1},
			{ReviewID: "R2", TipSHA: sha2},
		},
	}
}

func TestMain(m *testing.M) { os.Exit(gittest.Run(m)) }

// emptyRepo is an empty repo on main with a commit identity, built once.
var emptyRepo = gittest.NewTemplate(func(t *testing.T, dir string) struct{} {
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "test"},
	} {
		gittest.Git(t, dir, args...)
	}
	return struct{}{}
})

func initRepoWithManifest(t *testing.T, m *manifest.Manifest) string {
	t.Helper()
	wd, _ := emptyRepo.Copy(t)
	if m != nil {
		if err := manifest.Save(wd, m); err != nil {
			t.Fatal(err)
		}
	}
	return wd
}

func fakeFetcher(m *manifest.Manifest) func(context.Context) (*reviewclient.BranchManifest, error) {
	return func(ctx context.Context) (*reviewclient.BranchManifest, error) {
		return &reviewclient.BranchManifest{Manifest: m}, nil
	}
}

func fakeFetcherBM(bm *reviewclient.BranchManifest) func(context.Context) (*reviewclient.BranchManifest, error) {
	return func(ctx context.Context) (*reviewclient.BranchManifest, error) {
		return bm, nil
	}
}

func branchNotFoundFetcher(ctx context.Context) (*reviewclient.BranchManifest, error) {
	return nil, &reviewclient.APIError{
		Status:  404,
		Code:    "branch_not_found",
		Message: "no such branch on server",
		Body:    `{"error":{"code":"branch_not_found","message":"no such branch on server"}}`,
	}
}

// realRepos holds one initRealRepo template per branch name.
var realRepos sync.Map // branch -> *gittest.Template[string]

// initRealRepo creates a git repo on the given branch with one commit and
// returns (workdir, firstCommitSHA). The repo is a copy of a template built
// once per branch name.
func initRealRepo(t *testing.T, branch string) (string, string) {
	t.Helper()
	tmpl, _ := realRepos.LoadOrStore(branch, gittest.NewTemplate(func(t *testing.T, wd string) string {
		return buildRealRepo(t, wd, branch)
	}))
	return tmpl.(*gittest.Template[string]).Copy(t)
}

// buildRealRepo is initRealRepo's build: in wd, a repo on branch holding
// one commit, whose id it returns.
func buildRealRepo(t *testing.T, wd, branch string) string {
	t.Helper()
	for _, args := range [][]string{
		{"init", "-q", "-b", branch},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "test"},
	} {
		gittest.Git(t, wd, args...)
	}
	if err := os.WriteFile(filepath.Join(wd, "f.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, wd, "add", "f.txt")
	gittest.Git(t, wd, "commit", "-q", "-m", "first")
	return gittest.Git(t, wd, "rev-parse", "HEAD")
}

// setupRestackRepo builds a clean real repo on branch with a v1 local manifest
// (pinned at HEAD) and returns (workdir, oldTip). manifest.Save writes gs's
// ignore rule to .git/info/exclude, so the tree stays clean — nothing to
// commit before the sync-time dirty guard runs.
func setupRestackRepo(t *testing.T, branch string, reviewID string) (string, string) {
	t.Helper()
	wd, head := initRealRepo(t, branch)
	if err := manifest.Save(wd, &manifest.Manifest{
		Branch: branch, BranchTip: head,
		Reviews: []manifest.ManifestRow{{ReviewID: reviewID, TipSHA: head}},
	}); err != nil {
		t.Fatal(err)
	}
	return wd, head
}

// mustLoadLocal returns the on-disk local manifest, as run() would hand it to
// reconcile; nil when the workdir has none.
func mustLoadLocal(t *testing.T, wd string) *manifest.Manifest {
	t.Helper()
	m, err := manifest.Load(wd)
	if errors.Is(err, manifest.ErrNotFound) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func newCommit(t *testing.T, wd, content string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(wd, "f.txt"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, wd, "add", "f.txt")
	gittest.Git(t, wd, "commit", "-q", "-m", "next")
	return gittest.Git(t, wd, "rev-parse", "HEAD")
}

func TestSync_LocalMatchesServer(t *testing.T) {
	wd := initRepoWithManifest(t, demoManifest())
	gittest.Git(t, wd, "checkout", "-q", "-b", "add-auth")
	out, err := run(context.Background(), wd, fakeFetcher(demoManifest()))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "already in sync") {
		t.Fatalf("want 'already in sync'; got %q", out)
	}
}

// TestSync_OverwritesLocalDrift was previously a manifest-only save using fake
// SHAs. Under the new reset-on-differ model a clean restack resets the local
// branch to the server's rebased top tip, so it now exercises that path with a
// real commit (see also TestSync_CleanRestackResetsBranch).
func TestSync_OverwritesLocalDrift(t *testing.T) {
	branch := "add-auth"
	wd, oldTip := setupRestackRepo(t, branch, "R1")
	// Server restacked: a new real commit becomes the top tip, plus a 3rd review.
	newTip := newCommit(t, wd, "restacked\n")
	server := &manifest.Manifest{
		Branch:    branch,
		BranchTip: newTip,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: oldTip},
			{ReviewID: "R3", TipSHA: newTip},
		},
	}
	bm := &reviewclient.BranchManifest{
		Manifest: server,
		Reviews: []reviewclient.ReviewSummary{
			{ReviewID: "R1", Patchsets: []reviewclient.Patchset{{Num: 1}}},
			{ReviewID: "R3", Patchsets: []reviewclient.Patchset{{Num: 1}}},
		},
	}
	out, err := run(context.Background(), wd, fakeFetcherBM(bm))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "synced") {
		t.Fatalf("want 'synced'; got %q", out)
	}
	got, err := manifest.Load(wd)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Reviews) != 2 {
		t.Fatalf("want 2 reviews after sync; got %d", len(got.Reviews))
	}
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch); tip != newTip {
		t.Fatalf("want branch reset to %s; got %s", newTip, tip)
	}
}

// (a) clean restack → reset.
func TestSync_CleanRestackResetsBranch(t *testing.T) {
	branch := "add-auth"
	wd, _ := setupRestackRepo(t, branch, "R1")
	newTip := newCommit(t, wd, "restacked\n")
	server := &manifest.Manifest{
		Branch:    branch,
		BranchTip: newTip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: newTip}},
	}
	bm := &reviewclient.BranchManifest{
		Manifest: server,
		Reviews: []reviewclient.ReviewSummary{
			{ReviewID: "R1", Patchsets: []reviewclient.Patchset{{Num: 1}, {Num: 2}}},
		},
	}
	out, err := run(context.Background(), wd, fakeFetcherBM(bm))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch); tip != newTip {
		t.Fatalf("want branch reset to %s; got %s", newTip, tip)
	}
	got, err := manifest.Load(wd)
	if err != nil {
		t.Fatal(err)
	}
	if got.BranchTip != newTip {
		t.Fatalf("local manifest tip = %s; want %s", got.BranchTip, newTip)
	}
	// The fixture's branch already sits at the server tip (newCommit moved
	// it), so the honest message is "already at", not "reset" — the reconcile
	// stopped claiming a reset that never moved anything.
	if !strings.Contains(out, "synced") || !strings.Contains(out, "already at") {
		t.Fatalf("want success message; got %q", out)
	}
}

// A clean restack reset records pending-force so the author's next `gs push`
// force-updates the rewritten branch automatically (no manual --force).
func TestSync_CleanRestackRecordsPendingForce(t *testing.T) {
	branch := "add-auth"
	wd, _ := setupRestackRepo(t, branch, "R1")
	newTip := newCommit(t, wd, "restacked\n")
	server := &manifest.Manifest{
		Branch:    branch,
		BranchTip: newTip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: newTip}},
	}
	bm := &reviewclient.BranchManifest{
		Manifest: server,
		Reviews: []reviewclient.ReviewSummary{
			{ReviewID: "R1", Patchsets: []reviewclient.Patchset{{Num: 1}, {Num: 2}}},
		},
	}
	if _, err := run(context.Background(), wd, fakeFetcherBM(bm)); err != nil {
		t.Fatalf("run: %v", err)
	}
	pf, err := manifest.LoadPendingForce(wd)
	if err != nil {
		t.Fatalf("LoadPendingForce: %v", err)
	}
	if pf == nil {
		t.Fatal("want pending-force record after clean restack reset; got nil")
	}
	found := false
	for _, b := range pf.Branches {
		if b == branch {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("pending-force branches %v missing %q", pf.Branches, branch)
	}
}

// A reset may drop local commits the server has recorded as versions of this
// branch's reviews (the pre-land copies a partial land leaves behind, or an
// abandoned review's commit): the server pins every patchset, so nothing is
// lost. One unrecognized commit keeps the refusal.
func TestSync_ReconcileAdoptsServerTipOverRecordedCommits(t *testing.T) {
	branch := "add-auth"
	setup := func(t *testing.T) (wd, oldTip, extra string, bm *reviewclient.BranchManifest) {
		wd, oldTip = setupRestackRepo(t, branch, "R1")
		extra = newCommit(t, wd, "old copy of an abandoned review\n")
		bm = &reviewclient.BranchManifest{
			Manifest: &manifest.Manifest{
				Branch:    branch,
				BranchTip: oldTip,
				Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: oldTip}},
			},
			Reviews: []reviewclient.ReviewSummary{{ReviewID: "R1", Patchsets: []reviewclient.Patchset{{Num: 1}}}},
		}
		return wd, oldTip, extra, bm
	}
	recordedAs := func(m map[string]string) branchReviewsFunc {
		var list []reviewclient.ReviewSummary
		for sha, id := range m {
			list = append(list, reviewclient.ReviewSummary{ReviewID: id, Patchsets: []reviewclient.Patchset{{CommitSHAs: []string{sha}}}})
		}
		return func(context.Context) ([]reviewclient.ReviewSummary, error) { return list, nil }
	}

	t.Run("all recorded", func(t *testing.T) {
		wd, oldTip, extra, bm := setup(t)
		out, err := reconcile(context.Background(), wd, branch, mustLoadLocal(t, wd), bm,
			recordedAs(map[string]string{extra: "R2"}))
		if err != nil {
			t.Fatalf("want reset over a recorded commit; got %v", err)
		}
		if after := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch); after != oldTip {
			t.Fatalf("branch = %s; want reset to the server tip %s", after, oldTip)
		}
		if !strings.Contains(out, "dropped old local copies of R2") {
			t.Fatalf("want the dropped review named; got %q", out)
		}
	})

	// Only the commit the server has no record of is the user's to bring
	// back: picking the recorded old copy too would replay a superseded
	// version onto the server's stack.
	t.Run("pick names only the unrecorded commit", func(t *testing.T) {
		wd, _, extra, bm := setup(t)
		mine := newCommit(t, wd, "local work never pushed\n")
		_, err := reconcile(context.Background(), wd, branch, mustLoadLocal(t, wd), bm,
			recordedAs(map[string]string{extra: "R2"}))
		if err == nil {
			t.Fatal("want the orphan refusal; got nil")
		}
		msg := err.Error()
		if !strings.Contains(msg, "gs pick "+mine[:7]) {
			t.Fatalf("want gs pick %s in refusal; got %q", mine[:7], msg)
		}
		if strings.Contains(msg, extra[:7]) {
			t.Fatalf("refusal names the recorded commit %s; got %q", extra[:7], msg)
		}
		assertNoRawGitWrite(t, msg)
	})

	t.Run("take-remote names the commits to pick", func(t *testing.T) {
		wd, oldTip, extra, bm := setup(t)
		mine := newCommit(t, wd, "local work never pushed\n")
		out, err := reconcileWith(context.Background(), wd, branch, mustLoadLocal(t, wd), bm,
			recordedAs(map[string]string{extra: "R2"}), false, true)
		if err != nil {
			t.Fatalf("take-remote: %v", err)
		}
		if after := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch); after != oldTip {
			t.Fatalf("branch = %s; want the server tip %s", after, oldTip)
		}
		if !strings.Contains(out, "refs/gitstack/backup/"+branch+"/") || !strings.Contains(out, "next: gs pick "+mine[:7]+", then gs push") {
			t.Fatalf("want the backup and the pick named; got %q", out)
		}
	})

	t.Run("one unrecognized", func(t *testing.T) {
		wd, _, extra, bm := setup(t)
		before := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch)
		_, err := reconcile(context.Background(), wd, branch, mustLoadLocal(t, wd), bm,
			recordedAs(map[string]string{"0000000000000000000000000000000000000000": "R2"}))
		if err == nil || !strings.Contains(err.Error(), "refusing to reset") || !strings.Contains(err.Error(), extra[:7]) {
			t.Fatalf("want the orphan refusal naming %s; got %v", extra[:7], err)
		}
		if after := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch); after != before {
			t.Fatalf("branch moved on refusal: %s -> %s", before, after)
		}
	})
}

// Issue 1 (data loss): reconcile must refuse to reset a branch backward when
// that would orphan committed-but-uncovered local commits — work that was never
// pushed and whose content is not in the server's history. The branch ref must
// not move, nothing must be saved, and the SHA(s) + recovery must be named.
func TestSync_ReconcileRefusesToOrphanUncoveredCommits(t *testing.T) {
	branch := "add-auth"
	wd, oldTip := setupRestackRepo(t, branch, "R1")
	// A new commit on top of the pushed tip, covered by no review — exactly the
	// work the data-loss bug silently dropped.
	extra := newCommit(t, wd, "uncovered local work\n")
	// The server's view never saw `extra`: it still reports the old tip.
	server := &manifest.Manifest{
		Branch:    branch,
		BranchTip: oldTip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: oldTip}},
	}
	bm := &reviewclient.BranchManifest{
		Manifest: server,
		Reviews:  []reviewclient.ReviewSummary{{ReviewID: "R1", Patchsets: []reviewclient.Patchset{{Num: 1}}}},
	}
	before := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch)

	out, err := reconcile(context.Background(), wd, branch, mustLoadLocal(t, wd), bm, nil)
	if err == nil {
		t.Fatalf("want refusal that would orphan %s; got out=%q", extra, out)
	}
	msg := err.Error()
	if !strings.Contains(msg, extra[:7]) {
		t.Fatalf("want orphan sha %s named in error; got %q", extra[:7], msg)
	}
	for _, want := range []string{"refusing to reset", "next: gs sync --take-remote", "gs pick " + extra[:7], "gs push"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("want %q in refusal; got %q", want, msg)
		}
	}
	assertNoRawGitWrite(t, msg)
	if after := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch); after != before {
		t.Fatalf("branch moved on orphan refusal: %s -> %s", before, after)
	}
	if pf, _ := manifest.LoadPendingForce(wd); pf != nil && contains(pf.Branches, branch) {
		t.Fatalf("pending-force recorded on refusal: %+v", pf)
	}
}

// A clone whose push failed mid-flight: the LOCAL manifest covers the branch
// tip — the stack is simply ahead of the server, not drifted. Sync must not
// reset the branch (that would discard the finished work) and must not leave
// the clone wedged: it realigns the manifest mirror ref to the server's blob,
// clears the push-rejected gate, and points at gs push.
func TestSync_LocalAheadOfServerHealsWithoutReset(t *testing.T) {
	branch := "add-auth"
	wd, oldTip := setupRestackRepo(t, branch, "R1")
	// A commit extending R1 whose push never reached the server.
	extra := newCommit(t, wd, "extended, push failed\n")
	local := &manifest.Manifest{
		Branch:    branch,
		BranchTip: extra,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: extra}},
	}
	if err := manifest.Save(wd, local); err != nil {
		t.Fatal(err)
	}
	// The wedged clone also carries the sidecar a rejected retry left behind.
	if err := manifest.SavePushRejected(wd, &manifest.PushRejected{Reason: "local manifest diverged from server"}); err != nil {
		t.Fatal(err)
	}
	server := &manifest.Manifest{
		Branch:    branch,
		BranchTip: oldTip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: oldTip}},
	}
	bm := &reviewclient.BranchManifest{
		Manifest: server,
		Reviews:  []reviewclient.ReviewSummary{{ReviewID: "R1", Patchsets: []reviewclient.Patchset{{Num: 1}}}},
	}

	out, err := run(context.Background(), wd, fakeFetcherBM(bm))
	if err != nil {
		t.Fatalf("sync should heal an ahead-of-server clone, not error: %v", err)
	}
	if !strings.Contains(out, "ahead of the server") || !strings.Contains(out, "gs push") {
		t.Fatalf("want ahead-of-server note pointing at gs push; got %q", out)
	}
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch); tip != extra {
		t.Fatalf("branch must not be reset: want %s, got %s", extra, tip)
	}
	after, err := manifest.Load(wd)
	if err != nil {
		t.Fatal(err)
	}
	if after.BranchTip != extra {
		t.Fatalf("local manifest must keep the unpushed tip %s; got %s", extra, after.BranchTip)
	}
	// The mirror ref now records the server's manifest, so the next gs push
	// passes the divergence guard and retries.
	serverBlob, err := manifest.MarshalBlob(server)
	if err != nil {
		t.Fatal(err)
	}
	hash := exec.Command("git", "-C", wd, "hash-object", "-w", "--stdin")
	hash.Stdin = strings.NewReader(string(serverBlob))
	wantSHA, err := hash.Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := gittest.Git(t, wd, "rev-parse", "refs/gitstack/branches/"+branch+"/manifest"); got != strings.TrimSpace(string(wantSHA)) {
		t.Fatalf("mirror ref should record the server manifest: want %s, got %s", strings.TrimSpace(string(wantSHA)), got)
	}
	if pr, _ := manifest.LoadPushRejected(wd); pr != nil {
		t.Fatal("push-rejected sidecar should be cleared so gs push can retry")
	}
}

// The heal must NOT fire when the server moved on a review this clone already
// tracks (e.g. the same user pushed patchset 2 from another clone): the server
// tip is neither an ancestor of HEAD nor is a local history rewrite pending,
// so this is genuine drift and the orphan refusal stays. Without the ancestor
// / pending-force requirement the heal would fire here and bounce the user
// between gs push (non-fast-forward) and gs sync forever.
func TestSync_LocalAheadDoesNotHealOverRevisedReviews(t *testing.T) {
	branch := "add-auth"
	wd, oldTip := setupRestackRepo(t, branch, "R1")
	extra := newCommit(t, wd, "local work\n")
	if err := manifest.Save(wd, &manifest.Manifest{
		Branch:    branch,
		BranchTip: extra,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: extra}},
	}); err != nil {
		t.Fatal(err)
	}
	// Another clone revised R1: the server tip is a commit that exists locally
	// (reconcile fetches it) but is on no local branch history.
	serverTip := gittest.Git(t, wd, "commit-tree", oldTip+"^{tree}", "-p", oldTip, "-m", "revised elsewhere")
	server := &manifest.Manifest{
		Branch:    branch,
		BranchTip: serverTip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: serverTip}},
	}
	bm := &reviewclient.BranchManifest{
		Manifest: server,
		Reviews:  []reviewclient.ReviewSummary{{ReviewID: "R1", Patchsets: []reviewclient.Patchset{{Num: 2}}}},
	}
	_, err := run(context.Background(), wd, fakeFetcherBM(bm))
	if err == nil || !strings.Contains(err.Error(), "refusing to reset") {
		t.Fatalf("want orphan refusal when the server revised a tracked review; got %v", err)
	}
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch); tip != extra {
		t.Fatalf("branch must be untouched on refusal: want %s, got %s", extra, tip)
	}
}

// The rebase-shaped failed-push wedge: the local stack was rewritten (sync
// restack / amend — pending-force is recorded) and the finishing push failed.
// The server tip is NOT an ancestor of the rebased HEAD, so pending-force is
// what authorizes the heal.
func TestSync_HealsRebaseWedgeViaPendingForce(t *testing.T) {
	branch := "add-auth"
	wd, oldTip := setupRestackRepo(t, branch, "R1")
	// Rewrite history the way a restack does: changed content, new SHA, old
	// tip no longer reachable from HEAD (a tree change is needed so the
	// orphan check cannot classify the old tip as already containing HEAD).
	if err := os.WriteFile(filepath.Join(wd, "f.txt"), []byte("one, rebased\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, wd, "add", "f.txt")
	gittest.Git(t, wd, "commit", "--amend", "-q", "-m", "rebased equivalent")
	newTip := gittest.Git(t, wd, "rev-parse", "HEAD")
	if newTip == oldTip {
		t.Fatal("amend did not rewrite the tip")
	}
	if err := manifest.Save(wd, &manifest.Manifest{
		Branch:    branch,
		BranchTip: newTip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: newTip}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := manifest.AddPendingForce(wd, branch); err != nil {
		t.Fatal(err)
	}
	server := &manifest.Manifest{
		Branch:    branch,
		BranchTip: oldTip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: oldTip}},
	}
	bm := &reviewclient.BranchManifest{
		Manifest: server,
		Reviews:  []reviewclient.ReviewSummary{{ReviewID: "R1", Patchsets: []reviewclient.Patchset{{Num: 1}}}},
	}
	out, err := run(context.Background(), wd, fakeFetcherBM(bm))
	if err != nil {
		t.Fatalf("sync should heal the rebase wedge via pending-force: %v", err)
	}
	if !strings.Contains(out, "ahead of the server") || !strings.Contains(out, "gs push") {
		t.Fatalf("want ahead-of-server note pointing at gs push; got %q", out)
	}
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch); tip != newTip {
		t.Fatalf("branch must keep the rewritten tip: want %s, got %s", newTip, tip)
	}
	// pending-force must survive the heal — the retry push still needs it.
	if pf, _ := manifest.LoadPendingForce(wd); pf == nil || !contains(pf.Branches, branch) {
		t.Fatal("pending-force must survive the heal for the retry push")
	}
}

// The abandon-of-top wedge: refs/remotes/origin/<branch> still names the
// abandoned tip while the real remote branch moved down, and pending-force is
// recorded. gs push arms --force-with-lease off the stale tracking ref and is
// rejected ("remote ref changed") even though the local branch is a plain
// descendant of the actual remote; the heal's "next: gs push" cannot converge
// unless it refreshes the tracking ref so the retry's lease is armed with
// reality.
func TestSync_HealRefreshesStaleTrackingRef(t *testing.T) {
	branch := "add-auth"
	wd, serverTip := setupRestackRepo(t, branch, "R1")

	// A real origin whose branch sits at the post-abandon tip.
	origin := t.TempDir()
	gittest.Git(t, origin, "init", "-q", "--bare")
	gittest.Git(t, wd, "remote", "add", "origin", origin)
	gittest.Git(t, wd, "push", "-q", "origin", branch)

	// The abandoned review's commit: a real object, no longer on any branch,
	// that the tracking ref was left naming.
	abandoned := gittest.Git(t, wd, "commit-tree", serverTip+"^{tree}", "-p", serverTip, "-m", "abandoned")
	gittest.Git(t, wd, "update-ref", "refs/remotes/origin/"+branch, abandoned)

	// Work committed after the abandon reset; the local manifest covers it.
	extra := newCommit(t, wd, "post-abandon work\n")
	if err := manifest.Save(wd, &manifest.Manifest{
		Branch:    branch,
		BranchTip: extra,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: extra}},
	}); err != nil {
		t.Fatal(err)
	}
	// The wedge's sidecars: a rewrite still awaiting its forced push, and the
	// rejection the first stale-lease push left behind.
	if err := manifest.AddPendingForce(wd, branch); err != nil {
		t.Fatal(err)
	}
	if err := manifest.SavePushRejected(wd, &manifest.PushRejected{Reason: "force-with-lease rejected: remote ref changed"}); err != nil {
		t.Fatal(err)
	}

	server := &manifest.Manifest{
		Branch:    branch,
		BranchTip: serverTip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: serverTip}},
	}
	bm := &reviewclient.BranchManifest{
		Manifest: server,
		Reviews:  []reviewclient.ReviewSummary{{ReviewID: "R1", Patchsets: []reviewclient.Patchset{{Num: 1}}}},
	}

	out, err := run(context.Background(), wd, fakeFetcherBM(bm))
	if err != nil {
		t.Fatalf("sync should heal the ahead-of-server clone: %v", err)
	}
	if !strings.Contains(out, "ahead of the server") || !strings.Contains(out, "gs push") {
		t.Fatalf("want ahead-of-server note pointing at gs push; got %q", out)
	}
	if got := gittest.Git(t, wd, "rev-parse", "refs/remotes/origin/"+branch); got != serverTip {
		t.Fatalf("tracking ref must be refreshed to the real remote tip %s; still %s (the abandoned tip), so the retry push's lease is armed stale and the sync/push loop never converges", serverTip, got)
	}
	// The push the heal points at must now succeed: the lease matches the
	// remote and the local branch is a descendant of it.
	if _, err := push.Push(context.Background(), push.Opts{Workdir: wd}); err != nil {
		t.Fatalf("gs push after the heal must succeed, or the user is looped back to gs sync: %v", err)
	}
}

// The heal must NOT fire when the server carries reviews the local manifest
// has never seen — that is genuine drift from another client, and pushing
// over it would be wrong. The orphan refusal stays.
func TestSync_LocalAheadDoesNotHealOverForeignReviews(t *testing.T) {
	branch := "add-auth"
	wd, oldTip := setupRestackRepo(t, branch, "R1")
	extra := newCommit(t, wd, "local work\n")
	local := &manifest.Manifest{
		Branch:    branch,
		BranchTip: extra,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: extra}},
	}
	if err := manifest.Save(wd, local); err != nil {
		t.Fatal(err)
	}
	// Server has a review this clone has never seen.
	server := &manifest.Manifest{
		Branch:    branch,
		BranchTip: oldTip,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: oldTip},
			{ReviewID: "R7", TipSHA: oldTip},
		},
	}
	bm := &reviewclient.BranchManifest{
		Manifest: server,
		Reviews:  []reviewclient.ReviewSummary{{ReviewID: "R1", Patchsets: []reviewclient.Patchset{{Num: 1}}}},
	}
	_, err := run(context.Background(), wd, fakeFetcherBM(bm))
	if err == nil || !strings.Contains(err.Error(), "refusing to reset") {
		t.Fatalf("want orphan refusal when server has foreign reviews; got %v", err)
	}
}

// Counterpart: a reset that only drops pre-rebase duplicates (the server tip
// already contains their content, e.g. after a clean server-side restack) must
// still proceed. The guard targets genuinely uncovered work, not rebased
// history, so it must not over-refuse.
func TestSync_ReconcileResetsWhenContentAlreadyOnTarget(t *testing.T) {
	branch := "add-auth"
	wd, oldTip := setupRestackRepo(t, branch, "R1")
	// Local HEAD: a commit carrying content X.
	newCommit(t, wd, "feature content\n")
	// Server tip: a DIFFERENT commit (distinct message → distinct SHA) carrying
	// the SAME content X on top of oldTip — the rebased/squashed equivalent.
	tree := gittest.Git(t, wd, "rev-parse", branch+"^{tree}")
	serverTip := gittest.Git(t, wd, "commit-tree", tree, "-p", oldTip, "-m", "rebased equivalent")
	server := &manifest.Manifest{
		Branch:    branch,
		BranchTip: serverTip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: serverTip}},
	}
	bm := &reviewclient.BranchManifest{
		Manifest: server,
		Reviews:  []reviewclient.ReviewSummary{{ReviewID: "R1", Patchsets: []reviewclient.Patchset{{Num: 1}}}},
	}
	out, err := reconcile(context.Background(), wd, branch, mustLoadLocal(t, wd), bm, nil)
	if err != nil {
		t.Fatalf("reconcile should proceed for rebased duplicate content; got %v", err)
	}
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch); tip != serverTip {
		t.Fatalf("want branch reset to server tip %s; got %s", serverTip, tip)
	}
	if !strings.Contains(out, "synced") || !strings.Contains(out, "reset") {
		t.Fatalf("want synced/reset message; got %q", out)
	}
}

// (b) dirty tree → refuse.
func TestSync_DirtyTreeRefuses(t *testing.T) {
	branch := "add-auth"
	wd, oldTip := setupRestackRepo(t, branch, "R1")
	newTip := newCommit(t, wd, "restacked\n")
	server := &manifest.Manifest{
		Branch:    branch,
		BranchTip: newTip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: newTip}},
	}
	bm := &reviewclient.BranchManifest{
		Manifest: server,
		Reviews:  []reviewclient.ReviewSummary{{ReviewID: "R1", Patchsets: []reviewclient.Patchset{{Num: 1}}}},
	}
	// Move branch back to oldTip so a (wrongful) reset to newTip would be visible.
	gittest.Git(t, wd, "reset", "--hard", oldTip)
	// Dirty the tree (uncommitted modification of a tracked file).
	if err := os.WriteFile(filepath.Join(wd, "f.txt"), []byte("dirty edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	before := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch)
	beforeManifest, _ := manifest.Load(wd)

	_, err := run(context.Background(), wd, fakeFetcherBM(bm))
	if err == nil {
		t.Fatal("want error for dirty tree; got nil")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "uncommitted") {
		t.Fatalf("want 'uncommitted' in error; got %q", err.Error())
	}
	if after := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch); after != before {
		t.Fatalf("branch moved on dirty refusal: %s -> %s", before, after)
	}
	afterManifest, _ := manifest.Load(wd)
	if beforeManifest.BranchTip != afterManifest.BranchTip {
		t.Fatalf("manifest changed on dirty refusal: %s -> %s", beforeManifest.BranchTip, afterManifest.BranchTip)
	}
}

// (c) needs_rebase present → name it, no reset past it.
func TestSync_NeedsRebaseNamedNoReset(t *testing.T) {
	branch := "add-auth"
	wd, oldTip := setupRestackRepo(t, branch, "R1")
	// A clean lower review got a new tip, but R5 is flagged needs_rebase and
	// keeps its old tip; server manifest still differs from local.
	newLowerTip := newCommit(t, wd, "restacked-lower\n")
	// Reset branch back so we can observe whether sync moves it.
	gittest.Git(t, wd, "reset", "--hard", oldTip)
	ontoSHA := newLowerTip
	server := &manifest.Manifest{
		Branch:    branch,
		BranchTip: oldTip, // R5 (flagged) keeps old tip per spec
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R5", TipSHA: oldTip},
		},
	}
	bm := &reviewclient.BranchManifest{
		Manifest: server,
		Reviews: []reviewclient.ReviewSummary{
			{ReviewID: "R5", NeedsRebase: true, RebaseOntoSHA: ontoSHA, Patchsets: []reviewclient.Patchset{{Num: 1}}},
		},
	}
	before := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch)
	out, err := run(context.Background(), wd, fakeFetcherBM(bm))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, "R5") || !strings.Contains(strings.ToLower(out), "rebase") {
		t.Fatalf("want message naming R5 and rebase; got %q", out)
	}
	if !strings.Contains(out, ontoSHA[:7]) && !strings.Contains(out, ontoSHA) {
		t.Fatalf("want onto-sha in message; got %q", out)
	}
	if after := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch); after != before {
		t.Fatalf("branch moved despite needs_rebase: %s -> %s", before, after)
	}
}

// Fix 2: clean restack but HEAD is detached (not on the manifest branch) →
// refuse rather than reset the wrong ref. The branch ref must NOT move.
func TestSync_DetachedHeadRefusesReset(t *testing.T) {
	branch := "add-auth"
	wd, oldTip := setupRestackRepo(t, branch, "R1")
	newTip := newCommit(t, wd, "restacked\n")
	server := &manifest.Manifest{
		Branch:    branch,
		BranchTip: newTip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: newTip}},
	}
	bm := &reviewclient.BranchManifest{
		Manifest: server,
		Reviews:  []reviewclient.ReviewSummary{{ReviewID: "R1", Patchsets: []reviewclient.Patchset{{Num: 1}}}},
	}
	// Record the last gs branch so currentBranch's detached-HEAD fallback to
	// LoadLastBranch yields "add-auth" — the exact scenario Fix 2 guards: the
	// reconcile branch name is "add-auth" even though HEAD is detached.
	if err := manifest.SaveLastBranch(wd, branch); err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, wd, "checkout", "-q", "--detach", oldTip)

	before := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch)

	_, err := run(context.Background(), wd, fakeFetcherBM(bm))
	if err == nil {
		t.Fatal("want error for detached HEAD; got nil")
	}
	low := strings.ToLower(err.Error())
	if !strings.Contains(low, "head") || !strings.Contains(err.Error(), branch) {
		t.Fatalf("want error mentioning HEAD and %s; got %q", branch, err.Error())
	}
	if after := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch); after != before {
		t.Fatalf("branch ref moved on detached-HEAD refusal: %s -> %s", before, after)
	}
}

// Fix 2: HEAD is on a DIFFERENT branch than the manifest's branch → refuse.
func TestSync_WrongBranchRefusesReset(t *testing.T) {
	branch := "add-auth"
	wd, _ := setupRestackRepo(t, branch, "R1")
	newTip := newCommit(t, wd, "restacked\n")
	server := &manifest.Manifest{
		Branch:    branch,
		BranchTip: newTip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: newTip}},
	}
	bm := &reviewclient.BranchManifest{
		Manifest: server,
		Reviews:  []reviewclient.ReviewSummary{{ReviewID: "R1", Patchsets: []reviewclient.Patchset{{Num: 1}}}},
	}
	// Check out a different branch; HEAD now != manifest branch. Note the
	// manifest branch is taken from currentBranch (live HEAD), so to keep the
	// reconcile target = "add-auth" we instead force reconcile via headBranch
	// mismatch: switch to "other" pinned at the same commit. Since run() derives
	// branch from currentBranch, drive reconcile directly with branch fixed.
	gittest.Git(t, wd, "checkout", "-q", "-b", "other")

	before := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch)

	// Call reconcile directly with the manifest's branch so we exercise the
	// HEAD-mismatch guard regardless of which branch HEAD is on.
	_, err := reconcile(context.Background(), wd, branch, mustLoadLocal(t, wd), bm, nil)
	if err == nil {
		t.Fatal("want error when HEAD is on a different branch; got nil")
	}
	if !strings.Contains(err.Error(), branch) || !strings.Contains(strings.ToLower(err.Error()), "head") {
		t.Fatalf("want error mentioning HEAD and %s; got %q", branch, err.Error())
	}
	if after := gittest.Git(t, wd, "rev-parse", "refs/heads/"+branch); after != before {
		t.Fatalf("target branch ref moved on wrong-branch refusal: %s -> %s", before, after)
	}
}

// Fix 1: a failed `git status` (workdir is not a git repo) must surface as an
// error from reconcile rather than being treated as a clean tree.
func TestSync_StatusErrorSurfaces(t *testing.T) {
	wd := t.TempDir() // not a git repo
	bm := &reviewclient.BranchManifest{
		Manifest: &manifest.Manifest{
			Branch:    "add-auth",
			BranchTip: sha2,
			Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: sha2}},
		},
		Reviews: []reviewclient.ReviewSummary{{ReviewID: "R1", Patchsets: []reviewclient.Patchset{{Num: 1}}}},
	}
	_, err := reconcile(context.Background(), wd, "add-auth", nil, bm, nil)
	if err == nil {
		t.Fatal("want error when status check fails; got nil")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "working tree") {
		t.Fatalf("want 'working tree' in error; got %q", err.Error())
	}
}

func TestSync_ClearsPushRejectedSidecar(t *testing.T) {
	wd := initRepoWithManifest(t, demoManifest())
	gittest.Git(t, wd, "checkout", "-q", "-b", "add-auth")
	if err := manifest.SavePushRejected(wd, &manifest.PushRejected{Reason: "non-fast-forward"}); err != nil {
		t.Fatal(err)
	}
	if _, err := run(context.Background(), wd, fakeFetcher(demoManifest())); err != nil {
		t.Fatal(err)
	}
	if pr, _ := manifest.LoadPushRejected(wd); pr != nil {
		t.Fatal("expected push-rejected sidecar to be cleared after sync")
	}
}

func TestSync_BranchNotFoundNoLocalReviewsClearsPushRejected(t *testing.T) {
	wd := initRepoWithManifest(t, nil)
	if err := manifest.SavePushRejected(wd, &manifest.PushRejected{Reason: "non-fast-forward"}); err != nil {
		t.Fatal(err)
	}
	out, err := run(context.Background(), wd, branchNotFoundFetcher)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "cleared last-push recovery marker") {
		t.Fatalf("want cleared recovery marker message; got %q", out)
	}
	if !strings.Contains(out, "next: gs push") {
		t.Fatalf("want next push hint; got %q", out)
	}
	if strings.Contains(out, "branch_not_found") {
		t.Fatalf("should not surface raw API code in friendly recovery; got %q", out)
	}
	if pr, _ := manifest.LoadPushRejected(wd); pr != nil {
		t.Fatal("expected push-rejected sidecar to be cleared")
	}
}

// When a lane's whole stack has landed, the server retired the lane:
// sync drops the lease gs held on its manifest, so the branch's next
// stack push leases on what the server has (none) instead of failing on a
// manifest that is gone.
func TestSync_RetiredLaneDropsTheLease(t *testing.T) {
	ctx := context.Background()
	wd := initRepoWithManifest(t, demoManifest())
	gittest.Git(t, wd, "checkout", "-q", "-b", "add-auth")
	const owner = "01HPABCDEFGHJKMNPQRSTVWXYZ"
	if err := lane.SetContributor(ctx, wd, "origin", owner); err != nil {
		t.Fatal(err)
	}
	target := lane.For(ctx, wd, "add-auth")
	if !target.IsLane() {
		t.Fatalf("add-auth = %+v; want a lane", target)
	}
	hash := exec.Command("git", "-C", wd, "hash-object", "-w", "--stdin")
	hash.Stdin = strings.NewReader("{}")
	blob, err := hash.Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := lane.SetLease(ctx, wd, target, strings.TrimSpace(string(blob))); err != nil {
		t.Fatal(err)
	}
	landed := reviewsWithStatus(map[string]string{"R1": "landed", "R2": "landed"})
	if _, err := runWith(ctx, wd, branchNotFoundFetcher, landed, Opts{}); err != nil {
		t.Fatal(err)
	}
	if lease := lane.Lease(ctx, wd, target); lease != "" {
		t.Fatalf("lease after sync of a retired lane = %q; want none", lease)
	}
}

// A blocked contributor's lanes are dropped, so their branch is gone on
// the server: sync repeats the block rather than calling the stack
// landed and pointing at gs cleanup.
func TestSync_BlockedRepeatsTheBlock(t *testing.T) {
	wd := initRepoWithManifest(t, demoManifest())
	gittest.Git(t, wd, "checkout", "-q", "-b", "add-auth")
	if err := manifest.SavePushRejected(wd, &manifest.PushRejected{Reason: "the maintainers of acme/site blocked you", Code: "blocked"}); err != nil {
		t.Fatal(err)
	}
	abandoned := reviewsWithStatus(map[string]string{"R1": "abandoned", "R2": "abandoned"})
	out, err := runWith(context.Background(), wd, branchNotFoundFetcher, abandoned, Opts{})
	if err == nil || !strings.Contains(err.Error(), "the maintainers of acme/site blocked you") || strings.Contains(err.Error()+out, "gs cleanup") {
		t.Fatalf("sync of a blocked contributor = %q, %v; want the block repeated, no cleanup", out, err)
	}
	if m, _ := manifest.Load(wd); m == nil {
		t.Fatal("sync retired the manifest of a blocked contributor")
	}
}

// A branch the server deleted after its stack landed (a web land that
// deleted it, gs repo prune) has nothing to push: sync retires the manifest
// and points at gs cleanup.
func TestSync_BranchNotFoundAfterLandPointsAtCleanup(t *testing.T) {
	wd := initRepoWithManifest(t, demoManifest())
	gittest.Git(t, wd, "checkout", "-q", "-b", "add-auth")
	landed := reviewsWithStatus(map[string]string{"R1": "landed", "R2": "landed"})
	out, err := runWith(context.Background(), wd, branchNotFoundFetcher, landed, Opts{})
	if err != nil {
		t.Fatal(err)
	}
	if want := "add-auth was deleted on the server after its stack landed\nnext: gs cleanup\n"; out != want {
		t.Fatalf("out = %q; want %q", out, want)
	}
	if m, _ := manifest.Load(wd); m != nil {
		t.Fatalf("landed manifest kept: %+v", m)
	}
}

func TestSync_BranchNotFoundWithLocalReviewsClearsRecoveryForCreatePush(t *testing.T) {
	wd := initRepoWithManifest(t, demoManifest())
	gittest.Git(t, wd, "checkout", "-q", "-b", "add-auth")
	if err := manifest.SavePushRejected(wd, &manifest.PushRejected{Reason: "force-with-lease rejected: remote ref changed"}); err != nil {
		t.Fatal(err)
	}
	if err := manifest.AddPendingForce(wd, "add-auth"); err != nil {
		t.Fatal(err)
	}
	if err := manifest.AddPendingForce(wd, "other"); err != nil {
		t.Fatal(err)
	}
	out, err := run(context.Background(), wd, branchNotFoundFetcher)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "server has no branch state") {
		t.Fatalf("want friendly missing-branch message; got %q", out)
	}
	if !strings.Contains(out, "cleared last-push recovery marker") {
		t.Fatalf("want cleared recovery marker message; got %q", out)
	}
	if !strings.Contains(out, "next: gs push") {
		t.Fatalf("want next push hint; got %q", out)
	}
	if strings.Contains(out, "branch_not_found") {
		t.Fatalf("should not surface raw API code; got %q", out)
	}
	if pr, _ := manifest.LoadPushRejected(wd); pr != nil {
		t.Fatal("expected push-rejected sidecar to be cleared")
	}
	pf, err := manifest.LoadPendingForce(wd)
	if err != nil {
		t.Fatal(err)
	}
	if pf == nil || len(pf.Branches) != 1 || pf.Branches[0] != "other" {
		t.Fatalf("pending-force = %+v; want only other branch left", pf)
	}
	if m, err := manifest.Load(wd); err != nil || len(m.Reviews) != 2 {
		t.Fatalf("local manifest = %+v, %v; want reviews preserved for create push", m, err)
	}
}

// initRepoWithBareOrigin creates a real repo on main with one pushed commit
// and a local bare "origin" remote. Returns (workdir, firstCommitSHA).
func initRepoWithBareOrigin(t *testing.T) (string, string) {
	t.Helper()
	root, first := repoWithBareOrigin.Copy(t)
	return filepath.Join(root, "work"), first
}

// repoWithBareOrigin is initRepoWithBareOrigin's state, built once: work/
// holds the repo and origin/ its bare remote.
var repoWithBareOrigin = gittest.NewTemplate(func(t *testing.T, root string) string {
	wd, bare := filepath.Join(root, "work"), filepath.Join(root, "origin")
	for _, dir := range []string{wd, bare} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	first := buildRealRepo(t, wd, "main")
	gittest.Git(t, bare, "init", "-q", "--bare", "-b", "main")
	gittest.Git(t, wd, "remote", "add", "origin", bare)
	gittest.Git(t, wd, "push", "-q", "origin", "main")
	return first
})

// advanceOrigin lands a new commit on origin/main and rewinds local main back
// to `back`, so local main is strictly behind origin. Returns the new tip.
func advanceOrigin(t *testing.T, wd, back, content string) string {
	t.Helper()
	tip := newCommit(t, wd, content)
	gittest.Git(t, wd, "push", "-q", "origin", "main")
	gittest.Git(t, wd, "reset", "--hard", "-q", back)
	return tip
}

func emptyManifestFetcher(ctx context.Context) (*reviewclient.BranchManifest, error) {
	return &reviewclient.BranchManifest{Manifest: nil}, nil
}

func TestSync_TrunkFastForwardsToOrigin(t *testing.T) {
	wd, first := initRepoWithBareOrigin(t)
	newTip := advanceOrigin(t, wd, first, "landed\n")

	out, err := run(context.Background(), wd, emptyManifestFetcher)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, "fast-forwarded main to origin/main") {
		t.Fatalf("want fast-forward message; got %q", out)
	}
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/main"); tip != newTip {
		t.Fatalf("want main at %s; got %s", newTip, tip)
	}
}

func TestSync_TrunkBranchNotFoundAlsoFastForwards(t *testing.T) {
	wd, first := initRepoWithBareOrigin(t)
	newTip := advanceOrigin(t, wd, first, "landed\n")

	out, err := run(context.Background(), wd, branchNotFoundFetcher)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, "fast-forwarded main to origin/main") {
		t.Fatalf("want fast-forward message; got %q", out)
	}
	if strings.Contains(out, "next: gs push") {
		t.Fatalf("push hint is wrong advice on trunk; got %q", out)
	}
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/main"); tip != newTip {
		t.Fatalf("want main at %s; got %s", newTip, tip)
	}
}

func TestSync_TrunkUpToDate(t *testing.T) {
	wd, _ := initRepoWithBareOrigin(t)

	out, err := run(context.Background(), wd, emptyManifestFetcher)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, "main is up to date with origin/main") {
		t.Fatalf("want up-to-date message; got %q", out)
	}
}

// Post-squash-land: local main carries a commit whose content was rewritten
// into a different commit upstream. Sync proves the content already landed and
// reconciles main onto origin instead of refusing.
func TestSync_TrunkSquashLandedReconciles(t *testing.T) {
	wd, first := initRepoWithBareOrigin(t)
	// Local main: commit C2 with the final content.
	newCommit(t, wd, "landed content\n")
	// Origin main: a different commit (distinct message → distinct SHA) with
	// the same content, simulating the server's squash-land.
	gittest.Git(t, wd, "checkout", "-q", "--detach", first)
	if err := os.WriteFile(filepath.Join(wd, "f.txt"), []byte("landed content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, wd, "add", "f.txt")
	gittest.Git(t, wd, "commit", "-q", "-m", "squash-landed")
	squashed := gittest.Git(t, wd, "rev-parse", "HEAD")
	gittest.Git(t, wd, "push", "-q", "origin", "HEAD:main")
	gittest.Git(t, wd, "checkout", "-q", "main")

	out, err := run(context.Background(), wd, emptyManifestFetcher)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, "reconciled main to origin/main") {
		t.Fatalf("want reconcile message; got %q", out)
	}
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/main"); tip != squashed {
		t.Fatalf("want main reconciled to %s; got %s", squashed, tip)
	}
}

func TestSync_TrunkDivergedUnlandedRefuses(t *testing.T) {
	wd, first := initRepoWithBareOrigin(t)
	// Origin advances with one change; local main holds a different one.
	advanceOrigin(t, wd, first, "remote change\n")
	localTip := newCommit(t, wd, "local-only change\n")

	_, err := run(context.Background(), wd, emptyManifestFetcher)
	if err == nil {
		t.Fatal("want refusal for diverged trunk with unlanded commits; got nil")
	}
	for _, want := range []string{"diverged", "next: gs switch -c <branch>", "gs review create", "gs cleanup"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("want %q in diverged refusal; got %q", want, err.Error())
		}
	}
	assertNoRawGitWrite(t, err.Error())
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/main"); tip != localTip {
		t.Fatalf("main moved on refusal: want %s; got %s", localTip, tip)
	}
}

func TestSync_TrunkDirtyTreeRefuses(t *testing.T) {
	wd, first := initRepoWithBareOrigin(t)
	advanceOrigin(t, wd, first, "landed\n")
	if err := os.WriteFile(filepath.Join(wd, "f.txt"), []byte("dirty edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := run(context.Background(), wd, emptyManifestFetcher)
	if err == nil {
		t.Fatal("want error for dirty tree on trunk update; got nil")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "uncommitted") {
		t.Fatalf("want 'uncommitted' in error; got %q", err.Error())
	}
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/main"); tip != first {
		t.Fatalf("main moved on dirty refusal: want %s; got %s", first, tip)
	}
}

// On a feature branch the trunk update must not kick in even when origin/main
// is ahead — the branch_not_found message keeps its push hint.
func TestSync_FeatureBranchSkipsTrunkUpdate(t *testing.T) {
	wd, first := initRepoWithBareOrigin(t)
	advanceOrigin(t, wd, first, "landed\n")
	gittest.Git(t, wd, "checkout", "-q", "-b", "add-auth")

	out, err := run(context.Background(), wd, branchNotFoundFetcher)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, "server has no branch state") || !strings.Contains(out, "next: gs push") {
		t.Fatalf("want unchanged feature-branch message; got %q", out)
	}
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/main"); tip != first {
		t.Fatalf("main moved while on a feature branch: want %s; got %s", first, tip)
	}
}

// Detached HEAD: there is no checked-out trunk to move, even if the recorded
// last branch is main.
func TestSync_DetachedHeadSkipsTrunkUpdate(t *testing.T) {
	wd, first := initRepoWithBareOrigin(t)
	advanceOrigin(t, wd, first, "landed\n")
	if err := manifest.SaveLastBranch(wd, "main"); err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, wd, "checkout", "-q", "--detach", first)

	out, err := run(context.Background(), wd, branchNotFoundFetcher)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, "server has no branch state") {
		t.Fatalf("want unchanged no-state message; got %q", out)
	}
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/main"); tip != first {
		t.Fatalf("main moved with detached HEAD: want %s; got %s", first, tip)
	}
}

// setupLandedStackRepo builds the canonical post-terminal-land state: a
// feature branch whose single review commit was squash-landed onto
// origin/main as a NEW commit (different SHA, same content), with the local
// manifest still holding the review row the server is about to report gone.
// Returns (workdir, squashedSHA, oldFeatureTip).
func setupLandedStackRepo(t *testing.T) (string, string, string) {
	t.Helper()
	wd, first := initRepoWithBareOrigin(t)
	gittest.Git(t, wd, "checkout", "-q", "-b", "add-auth")
	featTip := newCommit(t, wd, "landed content\n")
	featTree := gittest.Git(t, wd, "rev-parse", "add-auth^{tree}")
	squashed := gittest.Git(t, wd, "commit-tree", featTree, "-p", first, "-m", "squash: land add-auth")
	gittest.Git(t, wd, "push", "-q", "origin", squashed+":refs/heads/main")
	m := &manifest.Manifest{
		Branch: "add-auth", BranchTip: featTip,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: featTip}},
	}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}
	// The stack was pushed before it landed, so the mirror ref matches the
	// local manifest — without it, sync would (correctly) treat the manifest
	// as an unpushed carve and refuse to clear it.
	blob, err := manifest.MarshalBlob(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := repostate.UpdateManifestMirrorRef(context.Background(), wd, "add-auth", blob); err != nil {
		t.Fatal(err)
	}
	return wd, squashed, featTip
}

// After the FINAL review lands, the server reports no manifest. Sync must
// not leave the feature branch at its pre-squash tips (where ancestry tools
// like `git branch --merged` call it unmerged) — it resets the branch to the
// base tip and records pending-force for the stale remote branch ref.
func TestSync_StackLandedReconcilesFeatureBranch(t *testing.T) {
	wd, squashed, _ := setupLandedStackRepo(t)

	out, err := run(context.Background(), wd, emptyManifestFetcher)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, want := range []string{"cleared local manifest", "reconciled add-auth to origin/main"} {
		if !strings.Contains(out, want) {
			t.Fatalf("want %q in output; got %q", want, out)
		}
	}
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/add-auth"); tip != squashed {
		t.Fatalf("want add-auth reset to %s; got %s", squashed, tip)
	}
	pf, _ := manifest.LoadPendingForce(wd)
	if pf == nil || !contains(pf.Branches, "add-auth") {
		t.Fatalf("want pending-force for add-auth; got %+v", pf)
	}
}

// Unpushed commits on top of the landed stack must NOT be discarded: the
// branch stays put and sync says why, without failing the sync.
func TestSync_StackLandedUnpushedCommitsNotReset(t *testing.T) {
	wd, _, _ := setupLandedStackRepo(t)
	extra := newCommit(t, wd, "unlanded extra work\n")

	out, err := run(context.Background(), wd, emptyManifestFetcher)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, "not reset") {
		t.Fatalf("want a not-reset note; got %q", out)
	}
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/add-auth"); tip != extra {
		t.Fatalf("branch moved despite unlanded commits: want %s; got %s", extra, tip)
	}
}

// A cleared manifest that never had reviews is no proof of a landed stack —
// the branch must be left alone even when its content happens to be on base.
func TestSync_ServerEmptyNoReviewsDoesNotReconcile(t *testing.T) {
	wd, first := initRepoWithBareOrigin(t)
	gittest.Git(t, wd, "checkout", "-q", "-b", "scratch")
	if err := manifest.Save(wd, &manifest.Manifest{Branch: "scratch"}); err != nil {
		t.Fatal(err)
	}

	out, err := run(context.Background(), wd, emptyManifestFetcher)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if strings.Contains(out, "reconciled") {
		t.Fatalf("review-less branch must not be reconciled; got %q", out)
	}
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/scratch"); tip != first {
		t.Fatalf("scratch moved: want %s; got %s", first, tip)
	}
}

// A dirty tree blocks the reset (reset --hard would clobber it) but must not
// fail the sync — the manifest clearing already happened.
func TestSync_StackLandedDirtyTreeSkipsReset(t *testing.T) {
	wd, _, featTip := setupLandedStackRepo(t)
	if err := os.WriteFile(filepath.Join(wd, "f.txt"), []byte("dirty edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := run(context.Background(), wd, emptyManifestFetcher)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, "not reset") {
		t.Fatalf("want a not-reset note; got %q", out)
	}
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/add-auth"); tip != featTip {
		t.Fatalf("branch moved with dirty tree: want %s; got %s", featTip, tip)
	}
}

func contains(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}

func TestSync_NoLocalNoServerNoOp(t *testing.T) {
	wd := initRepoWithManifest(t, nil)
	emptyFetcher := func(ctx context.Context) (*reviewclient.BranchManifest, error) {
		return &reviewclient.BranchManifest{Manifest: nil}, nil
	}
	out, err := run(context.Background(), wd, emptyFetcher)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "already in sync") {
		t.Fatalf("want 'already in sync'; got %q", out)
	}
}

func TestSync_ServerEmptyClearsLocalManifest(t *testing.T) {
	wd := initRepoWithManifest(t, demoManifest())
	gittest.Git(t, wd, "checkout", "-q", "-b", "add-auth")
	// The manifest was pushed at some point (mirror ref matches); the server
	// clearing its state means the stack landed, so sync may clear the copy.
	// Without the mirror ref this fixture would read as an unpushed carve,
	// which sync now preserves.
	blob, berr := manifest.MarshalBlob(demoManifest())
	if berr != nil {
		t.Fatal(berr)
	}
	if err := repostate.UpdateManifestMirrorRef(context.Background(), wd, "add-auth", blob); err != nil {
		t.Fatal(err)
	}
	out, err := run(context.Background(), wd, emptyManifestFetcher)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "cleared local manifest") {
		t.Fatalf("want 'cleared local manifest'; got %q", out)
	}
	if m, _ := manifest.Load(wd); m != nil {
		t.Fatalf("expected local manifest absent; got %+v", m)
	}
}

// Ownership guard: a manifest belonging to another branch must survive a sync
// run from a different branch — between `gs review create` and the next
// `gs push` it is the only copy of the new review's stack row.
func TestSync_ForeignManifestSurvivesSyncFromOtherBranch(t *testing.T) {
	wd := initRepoWithManifest(t, demoManifest()) // manifest is add-auth's; HEAD is main
	out, err := run(context.Background(), wd, emptyManifestFetcher)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "cleared local manifest") {
		t.Fatalf("foreign manifest must not be cleared; got %q", out)
	}
	if !strings.Contains(out, "leaving manifest for add-auth in place") {
		t.Fatalf("want foreign-manifest note; got %q", out)
	}
	m, err := manifest.Load(wd)
	if err != nil || m == nil || m.Branch != "add-auth" || len(m.Reviews) != 2 {
		t.Fatalf("foreign manifest damaged: %+v, %v", m, err)
	}
}

func TestSync_ForeignManifestSurvivesBranchNotFound(t *testing.T) {
	wd := initRepoWithManifest(t, &manifest.Manifest{Branch: "add-auth", BranchTip: sha1})
	// HEAD is main; the empty-reviews manifest would previously be cleared by
	// the branch_not_found path.
	out, err := run(context.Background(), wd, branchNotFoundFetcher)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "leaving manifest for add-auth in place") {
		t.Fatalf("want foreign-manifest note; got %q", out)
	}
	if !strings.Contains(out, "server has no branch state") {
		t.Fatalf("want no-state message; got %q", out)
	}
	if m, err := manifest.Load(wd); err != nil || m == nil || m.Branch != "add-auth" {
		t.Fatalf("foreign manifest damaged: %+v, %v", m, err)
	}
}

// On trunk with a leftover feature manifest, sync keeps the manifest AND still
// reports the trunk state.
func TestSync_TrunkKeepsForeignManifestAndReportsTrunk(t *testing.T) {
	wd, first := initRepoWithBareOrigin(t)
	newTip := advanceOrigin(t, wd, first, "landed\n")
	if err := manifest.Save(wd, demoManifest()); err != nil {
		t.Fatal(err)
	}

	out, err := run(context.Background(), wd, emptyManifestFetcher)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, "leaving manifest for add-auth in place") {
		t.Fatalf("want foreign-manifest note; got %q", out)
	}
	if !strings.Contains(out, "fast-forwarded main to origin/main") {
		t.Fatalf("want fast-forward message; got %q", out)
	}
	if tip := gittest.Git(t, wd, "rev-parse", "refs/heads/main"); tip != newTip {
		t.Fatalf("want main at %s; got %s", newTip, tip)
	}
	if m, err := manifest.Load(wd); err != nil || m == nil || m.Branch != "add-auth" {
		t.Fatalf("foreign manifest damaged: %+v, %v", m, err)
	}
}

// TestSync_EqualManifestsRemoteRefDivergedArmsForce guards the trap-closer:
// local and server manifests can agree byte-for-byte while the BRANCH REF
// disagrees with the branch_tip both manifests record (an interrupted
// server-side rebase or a pre-fix abandon left the ref behind). The old
// byte-equal short-circuit reported "already in sync" and the branch stayed
// wedged — push rejected on the tip mismatch, sync claiming nothing to do.
// When a resolvable branch ref disagrees with branch_tip, sync must run the
// reconcile (reset + pending-force) so the next push repairs the ref.
func TestSync_EqualManifestsRemoteRefDivergedArmsForce(t *testing.T) {
	wd, c1 := initRealRepo(t, "feat")
	newCommit(t, wd, "two\n")
	// The remote branch ref is stuck on the stale tip (pushed while the branch
	// still carried it); the local branch sits at the manifest's branch_tip.
	// The check refreshes the tracking ref with a real fetch, so the stale tip
	// must live on an actual origin, not just a hand-written tracking ref.
	origin := t.TempDir()
	gittest.Git(t, origin, "init", "-q", "--bare", "-b", "feat")
	gittest.Git(t, wd, "remote", "add", "origin", origin)
	gittest.Git(t, wd, "push", "-q", "origin", "feat")
	gittest.Git(t, wd, "reset", "-q", "--hard", c1)
	m := &manifest.Manifest{
		Branch: "feat", BranchTip: c1,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}},
	}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}
	// The remote comparison (a network fetch) runs only behind the
	// push-rejected latch — the wedge this closes is always entered through a
	// rejected push, and a healthy no-op sync must stay fetch-free.
	if err := manifest.SavePushRejected(wd, &manifest.PushRejected{Reason: "tip mismatch"}); err != nil {
		t.Fatal(err)
	}
	out, err := run(context.Background(), wd, fakeFetcher(m))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "already in sync") {
		t.Fatalf("sync ignored a diverged branch ref: %q", out)
	}
	pf, _ := manifest.LoadPendingForce(wd)
	if pf == nil || !slices.Contains(pf.Branches, "feat") {
		t.Fatalf("pending-force not armed for feat; next push cannot repair the remote ref (pf=%+v)", pf)
	}
}

// TestSync_EqualManifestsLocalRefAheadRefusesWithRecovery: same byte-equal
// manifests, but the LOCAL branch carries a commit above branch_tip that no
// review covers (the abandoned-carve shape). Sync must not say "already in
// sync" — and must not silently discard the commit either: the reconcile's
// orphan guard refuses and names the commit and the way out.
func TestSync_EqualManifestsLocalRefAheadRefusesWithRecovery(t *testing.T) {
	wd, c1 := initRealRepo(t, "feat")
	newCommit(t, wd, "uncovered\n") // branch tip moves above branch_tip
	m := &manifest.Manifest{
		Branch: "feat", BranchTip: c1,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}},
	}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}
	out, err := run(context.Background(), wd, fakeFetcher(m))
	if err == nil {
		t.Fatalf("want the orphan-guard refusal, got success: %q", out)
	}
	if !strings.Contains(err.Error(), "discard") {
		t.Fatalf("refusal should name the data-loss risk; got: %v", err)
	}
}

// assertNoRawGitWrite fails when a hint tells the user to run a raw git
// write: only gs writes in a GitStack clone.
func assertNoRawGitWrite(t *testing.T, msg string) {
	t.Helper()
	for _, verb := range []string{"git reset", "git branch", "git checkout", "git rebase", "git push", "git commit", "git cherry-pick"} {
		if strings.Contains(msg, verb) {
			t.Fatalf("hint tells the user to run %q: %q", verb, msg)
		}
	}
}
