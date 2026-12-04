package socket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock/repolocktest"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// testRepo holds a bare repo with a working checkout pre-seeded with the
// branch tip. Helpers manipulate it via the real `git` binary so the hook
// runs against a realistic substrate.
type testRepo struct {
	t    *testing.T
	bare string
	work string
}

// TestMain removes the fixture templates after the run, and wires review
// data to a Postgres database of the package's own, as
// the server wires it (reviewdbtest).
// TestMain runs the hook logic's tests over plain bare repos, each write
// under a lock per folder (repolocktest.Folders), with review data and
// app tables on Postgres.
func TestMain(m *testing.M) {
	os.Exit(reviewdbtest.Run(func() int {
		return dbtest.Run(func() int { return repolocktest.MainFolders(func() int { return gittest.Run(m) }) })
	}))
}

// seededRepo is newTestRepo's starting state, built once and copied per
// test: a bare repo and a checkout of it whose main holds one seed commit,
// pushed.
var seededRepo = gittest.NewTemplate(func(t *testing.T, root string) struct{} {
	bare := filepath.Join(root, testRepoBase)
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v\n%s", err, out)
	}
	work := filepath.Join(root, "wt")
	if out, err := exec.Command("git", "init", "--initial-branch=main", work).CombinedOutput(); err != nil {
		t.Fatalf("init wt: %v\n%s", err, out)
	}
	for _, kv := range [][]string{{"user.name", "t"}, {"user.email", "t@x"}, {"commit.gpgsign", "false"}} {
		if out, err := exec.Command("git", "-C", work, "config", kv[0], kv[1]).CombinedOutput(); err != nil {
			t.Fatalf("config %v: %v\n%s", kv, err, out)
		}
	}
	tr := &testRepo{t: t, bare: bare, work: work}
	tr.commit("seed", "0")
	tr.git("remote", "add", "origin", bare)
	tr.git("push", "origin", "main")
	return struct{}{}
})

// testRepoID is the repo a testRepo is: its bare directory is named for
// the id, as the server names a repo's, and the hook calls a test makes
// against it carry its RepoEnv (withRepoEnv), so the hooks open its review
// data with the id and the package's records are on Postgres
// (reviewdbtest).
var testRepoID = repotest.RepoID("acme", "hooks")

// testRepoBase is a testRepo's bare directory name.
var testRepoBase = testRepoID.ID + ".git"

func newTestRepo(t *testing.T) *testRepo {
	t.Helper()
	root, _ := seededRepo.Copy(t)
	bare := filepath.Join(root, testRepoBase)
	testRepoIDs.Store(bare, testRepoID)
	t.Cleanup(func() { testRepoIDs.Delete(bare) })
	return &testRepo{t: t, bare: bare, work: filepath.Join(root, "wt")}
}

func (r *testRepo) git(args ...string) string {
	r.t.Helper()
	out, err := exec.Command("git", append([]string{"-C", r.work}, args...)...).CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *testRepo) commit(file, content string) string {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.work, file), []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
	r.git("add", file)
	r.git("commit", "-m", file)
	return r.git("rev-parse", "HEAD")
}

func (r *testRepo) revParse(rev string) string {
	r.t.Helper()
	out, err := exec.Command("git", "-C", r.work, "rev-parse", rev).Output()
	if err != nil {
		r.t.Fatalf("rev-parse %s: %v", rev, err)
	}
	return strings.TrimSpace(string(out))
}

// hashManifestBlob writes a manifest as a blob into the bare repo and returns
// the blob SHA. Real pushes do this via send-pack; tests simulate the
// resulting state. It also hands out the review numbers the manifest names
// (storetest.HandOut), as the gs review create calls before a real push
// would have.
func (r *testRepo) hashManifestBlob(m *manifest.Manifest) string {
	r.t.Helper()
	ids := make([]string, 0, len(m.Reviews))
	for _, row := range m.Reviews {
		ids = append(ids, row.ReviewID)
	}
	storetest.HandOut(r.t, r.bare, ids...)
	return r.rawManifestBlob(m)
}

// rawManifestBlob is hashManifestBlob without handing out the numbers.
func (r *testRepo) rawManifestBlob(m *manifest.Manifest) string {
	r.t.Helper()
	body, err := json.Marshal(m)
	if err != nil {
		r.t.Fatal(err)
	}
	cmd := exec.Command("git", "--git-dir", r.bare, "hash-object", "-w", "--stdin")
	cmd.Stdin = strings.NewReader(string(body))
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("hash-object: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *testRepo) updateRef(ref, sha string) {
	r.t.Helper()
	if out, err := exec.Command("git", "--git-dir", r.bare, "update-ref", ref, sha).CombinedOutput(); err != nil {
		r.t.Fatalf("update-ref %s: %v\n%s", ref, err, out)
	}
}

func (r *testRepo) refExists(ref string) bool {
	cmd := exec.Command("git", "--git-dir", r.bare, "rev-parse", "--verify", "--quiet", ref)
	return cmd.Run() == nil
}

// pushBranch pushes the working-tree branch to the bare repo without invoking
// the hook (the hook phases run separately via runReviewPush in the test).
func (r *testRepo) pushBranch(localRef, remoteRef string) {
	r.t.Helper()
	r.git("push", "--force", "origin", localRef+":"+remoteRef)
}

// runReviewPush drives a manifest push through both hook phases the way
// receive-pack sequences them: ValidateReviewPush (pre-receive), then the
// ref commit, then the recording (post-receive). A validation error is
// returned as-is with nothing committed, which is exactly what a rejected
// push leaves behind.
//
// The recording is the server's: the push's row is written in pre-receive
// and post-receive catches the branch up and returns the push's own
// output.
func runReviewPush(t *testing.T, bare string, b Batch, baseBranch, pusher string) (PushResult, error) {
	t.Helper()
	ctx := context.Background()
	if err := ValidateReviewPush(ctx, storetest.MustOpen(t, bare), bare, b, baseBranch, nil); err != nil {
		return PushResult{}, err
	}
	h := storetest.MustOpen(t, bare)
	if _, err := CatchUpBranch(ctx, h, bare, b.BranchOf, baseBranch, ""); err != nil {
		return PushResult{}, err
	}
	token := newPushToken(t)
	if b.Manifest.New != zeroSHA {
		if err := RecordPusher(ctx, h, token, b.BranchOf, b.Manifest.New, pusher, false); err != nil {
			t.Fatal(err)
		}
	}
	applyBatchRefs(t, bare, b)
	if b.Manifest.New == zeroSHA {
		if err := store.DeleteBranchDescription(ctx, h, b.BranchOf); err != nil {
			t.Fatal(err)
		}
		RecordServerManifest(ctx, h, bare, b.BranchOf, b.Manifest.Old, "")
		return PushResult{}, nil
	}
	cu, err := CatchUpBranch(ctx, h, bare, b.BranchOf, baseBranch, "")
	if err != nil {
		return PushResult{}, err
	}
	res := cu.Result
	own, err := h.Push(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	// A push whose manifest the records already reflect (the same manifest
	// pushed again) records nothing, and its row keeps no output.
	res.Stdout = own.Output
	return res, nil
}

// newPushToken is a receive-pack's push id, as the transport mints one.
func newPushToken(t *testing.T) string {
	t.Helper()
	id, err := ulid.New()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// applyBatchRefs commits the ref updates in b the way receive-pack does
// between the two hooks: every non-nil update moves its ref to New, and a
// zero New deletes it.
func applyBatchRefs(t *testing.T, bare string, b Batch) {
	t.Helper()
	for _, u := range []*Update{b.Branch, b.Manifest} {
		if u == nil {
			continue
		}
		var args []string
		if u.New == zeroSHA {
			args = []string{"--git-dir", bare, "update-ref", "-d", u.Ref}
		} else {
			args = []string{"--git-dir", bare, "update-ref", u.Ref, u.New}
		}
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func TestProcessReviewPushInitial3Reviews(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	b := tr.commit("b.txt", "b")
	c := tr.commit("c.txt", "c")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")

	m := &manifest.Manifest{
		Branch:    "feature",
		BranchTip: c,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: a},
			{ReviewID: "R2", TipSHA: b},
			{ReviewID: "R3", TipSHA: c},
		},
	}
	blobSHA := tr.hashManifestBlob(m)

	batch := Batch{
		Branch:   &Update{Old: zeroSHA, New: c, Ref: "refs/heads/feature"},
		Manifest: &Update{Old: zeroSHA, New: blobSHA, Ref: "refs/gitstack/branches/feature/manifest"},
		BranchOf: "feature",
	}
	result, err := runReviewPush(t, tr.bare, batch, "", "")
	if err != nil {
		t.Fatalf("ProcessReviewPush: %v\nstderr: %s", err, result.Stderr)
	}
	if len(result.Patchsets) != 3 {
		t.Fatalf("patchsets = %d (want 3): %+v", len(result.Patchsets), result.Patchsets)
	}
	for _, p := range result.Patchsets {
		if p.Kind != store.PatchsetKindInitial {
			t.Errorf("review %s kind = %s, want initial", p.ReviewID, p.Kind)
		}
		// GC pin must exist
		pin, _ := refs.PatchsetRef(p.ReviewID, p.Num)
		if !tr.refExists(pin) {
			t.Errorf("GC pin %s missing", pin)
		}
	}
	for id, want := range map[string][]string{
		"R1": {a},
		"R2": {b},
		"R3": {c},
	} {
		got, _, err := storetest.LoadReview(context.Background(), tr.bare, id)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Patchsets) != 1 {
			t.Fatalf("%s patchsets = %d, want 1", id, len(got.Patchsets))
		}
		if !slices.Equal(got.Patchsets[0].CommitSHAs, want) {
			t.Errorf("%s commit_shas = %v, want %v", id, got.Patchsets[0].CommitSHAs, want)
		}
	}
}

// TestProcessReviewPushRejectsNonOpenReviewRows pins the content-level
// validation from issue #167: a pushed manifest row referencing an abandoned
// or landed review is rejected with an actionable error naming the review and
// suggesting gs sync, before any patchset is allocated. A row with no meta
// record (fresh carve, first push) must not trip the check.
func TestProcessReviewPushRejectsNonOpenReviewRows(t *testing.T) {
	for _, status := range []string{store.StatusAbandoned, store.StatusLanded} {
		t.Run(status, func(t *testing.T) {
			tr := newTestRepo(t)
			a := tr.commit("a.txt", "a")
			b := tr.commit("b.txt", "b")
			tr.git("checkout", "-b", "feature")
			tr.pushBranch("feature", "refs/heads/feature")

			if _, err := storetest.SaveReview(context.Background(), tr.bare, &store.Review{
				ReviewID: "R1", BranchName: "feature", BaseBranch: "main",
				PositionInStack: 1, Status: status, DefaultMergeKind: store.MergeKindSquash,
				CreatedAt: "2026-07-16T10:00:00Z",
			}, ""); err != nil {
				t.Fatal(err)
			}

			m := &manifest.Manifest{
				Branch:    "feature",
				BranchTip: b,
				Reviews: []manifest.ManifestRow{
					{ReviewID: "R1", TipSHA: a},
					{ReviewID: "R2", TipSHA: b}, // no meta yet: must not trip the check
				},
			}
			blobSHA := tr.hashManifestBlob(m)
			_, err := runReviewPush(t, tr.bare, Batch{
				Branch:   &Update{Old: zeroSHA, New: b, Ref: "refs/heads/feature"},
				Manifest: &Update{Old: zeroSHA, New: blobSHA, Ref: "refs/gitstack/branches/feature/manifest"},
				BranchOf: "feature",
			}, "", "")
			if err == nil {
				t.Fatalf("push with %s R1 row accepted; want rejection", status)
			}
			for _, want := range []string{"R1", status, "gs sync"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not mention %q", err, want)
				}
			}
			// The rejection must precede allocation: no patchset on the dead
			// review, no auto-created meta for the fresh one.
			rec, _, err := storetest.LoadReview(context.Background(), tr.bare, "R1")
			if err != nil {
				t.Fatal(err)
			}
			if len(rec.Patchsets) != 0 {
				t.Errorf("R1 gained %d patchset(s) from a rejected push", len(rec.Patchsets))
			}
			if _, _, err := storetest.LoadReview(context.Background(), tr.bare, "R2"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("R2 meta after rejected push: err = %v, want ErrNotFound", err)
			}
		})
	}
}

// TestProcessReviewPushRejectsDroppedOpenRows pins issue #301's guard: a push
// whose manifest leaves out a review the replaced manifest listed is refused
// while that review is open (it would stay open with no row, a stray), and
// accepted once the review is closed, which is how abandon, fold and land
// take a review out of the stack.
func TestProcessReviewPushRejectsDroppedOpenRows(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	b := tr.commit("b.txt", "b")
	c := tr.commit("c.txt", "c")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")
	ref := "refs/gitstack/branches/feature/manifest"

	first := tr.hashManifestBlob(&manifest.Manifest{Branch: "feature", BranchTip: b, Reviews: []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: a}, {ReviewID: "R2", TipSHA: b},
	}})
	if _, err := runReviewPush(t, tr.bare, Batch{
		Branch:   &Update{Old: zeroSHA, New: b, Ref: "refs/heads/feature"},
		Manifest: &Update{Old: zeroSHA, New: first, Ref: ref},
		BranchOf: "feature",
	}, "", ""); err != nil {
		t.Fatalf("initial push: %v", err)
	}

	// A client that never held R2's row carves R3 over the whole branch.
	dropping := tr.hashManifestBlob(&manifest.Manifest{Branch: "feature", BranchTip: c, Reviews: []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: a}, {ReviewID: "R3", TipSHA: c},
	}})
	push := Batch{
		Branch:   &Update{Old: b, New: c, Ref: "refs/heads/feature"},
		Manifest: &Update{Old: first, New: dropping, Ref: ref},
		BranchOf: "feature",
	}
	_, err := runReviewPush(t, tr.bare, push, "", "")
	if err == nil {
		t.Fatal("push dropping open R2 accepted; want rejection")
	}
	for _, want := range []string{"R2", "gs sync", "gs push"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "gs review abandon") {
		t.Errorf("error %q invites gs review abandon; the way out is gs sync then gs push", err)
	}
	if strings.Contains(err.Error(), "R1") {
		t.Errorf("error %q names R1, which the push kept", err)
	}
	if _, _, err := storetest.LoadReview(context.Background(), tr.bare, "R3"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("R3 meta after rejected push: err = %v, want ErrNotFound", err)
	}

	// Closing R2 on the server is the sanctioned way out of the stack.
	if err := storetest.Mutate(context.Background(), tr.bare, "R2", func(rec *store.Review) error {
		rec.Status = store.StatusAbandoned
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := runReviewPush(t, tr.bare, push, "", ""); err != nil {
		t.Fatalf("push dropping abandoned R2: %v", err)
	}
}

func TestProcessReviewPushAutoCreateUsesRepoBaseBranch(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")

	m := &manifest.Manifest{
		Branch:    "feature",
		BranchTip: a,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}},
	}
	blobSHA := tr.hashManifestBlob(m)
	batch := Batch{
		Branch:   &Update{Old: zeroSHA, New: a, Ref: "refs/heads/feature"},
		Manifest: &Update{Old: zeroSHA, New: blobSHA, Ref: "refs/gitstack/branches/feature/manifest"},
		BranchOf: "feature",
	}
	result, err := runReviewPush(t, tr.bare, batch, "trunk", "")
	if err != nil {
		t.Fatalf("ProcessReviewPushWithBaseBranch: %v\nstderr: %s", err, result.Stderr)
	}
	got, _, err := storetest.LoadReview(context.Background(), tr.bare, "R1")
	if err != nil {
		t.Fatal(err)
	}
	if got.BaseBranch != "trunk" {
		t.Errorf("BaseBranch = %q; want trunk", got.BaseBranch)
	}
}

func TestProcessReviewPushFastForwardTop(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")

	m1 := &manifest.Manifest{
		Branch: "feature", BranchTip: a,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}},
	}
	blob1 := tr.hashManifestBlob(m1)
	_, err := runReviewPush(t, tr.bare,
		Batch{
			Branch:   &Update{Old: zeroSHA, New: a, Ref: "refs/heads/feature"},
			Manifest: &Update{Old: zeroSHA, New: blob1, Ref: "refs/gitstack/branches/feature/manifest"},
			BranchOf: "feature",
		}, "", "")
	if err != nil {
		t.Fatalf("initial: %v", err)
	}
	tr.updateRef("refs/heads/feature", a)
	tr.updateRef("refs/gitstack/branches/feature/manifest", blob1)

	// Append a commit; fast-forward push
	b := tr.commit("b.txt", "b")
	tr.pushBranch("feature", "refs/heads/feature")
	m2 := &manifest.Manifest{
		Branch: "feature", BranchTip: b,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: b}},
	}
	blob2 := tr.hashManifestBlob(m2)
	result, err := runReviewPush(t, tr.bare,
		Batch{
			Branch:   &Update{Old: a, New: b, Ref: "refs/heads/feature"},
			Manifest: &Update{Old: blob1, New: blob2, Ref: "refs/gitstack/branches/feature/manifest"},
			BranchOf: "feature",
		}, "", "")
	if err != nil {
		t.Fatalf("ff: %v\n%s", err, result.Stderr)
	}
	if len(result.Patchsets) != 1 || result.Patchsets[0].Kind != store.PatchsetKindFastForward {
		t.Errorf("patchsets = %+v", result.Patchsets)
	}
}

func TestProcessReviewPushReorderOnlyNoPatchsets(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	b := tr.commit("b.txt", "b")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")

	m1 := &manifest.Manifest{
		Branch: "feature", BranchTip: b,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: a},
			{ReviewID: "R2", TipSHA: b},
		},
	}
	blob1 := tr.hashManifestBlob(m1)
	if _, err := runReviewPush(t, tr.bare,
		Batch{
			Branch:   &Update{Old: zeroSHA, New: b, Ref: "refs/heads/feature"},
			Manifest: &Update{Old: zeroSHA, New: blob1, Ref: "refs/gitstack/branches/feature/manifest"},
			BranchOf: "feature",
		}, "", ""); err != nil {
		t.Fatalf("initial: %v", err)
	}
	tr.updateRef("refs/heads/feature", b)
	tr.updateRef("refs/gitstack/branches/feature/manifest", blob1)

	// Same manifest pushed again — no patchsets, no error
	blob2 := tr.hashManifestBlob(m1)
	result, err := runReviewPush(t, tr.bare,
		Batch{
			Manifest: &Update{Old: blob1, New: blob2, Ref: "refs/gitstack/branches/feature/manifest"},
			BranchOf: "feature",
		}, "", "")
	if err != nil {
		t.Fatalf("reorder: %v", err)
	}
	if len(result.Patchsets) != 0 {
		t.Errorf("patchsets = %+v (want 0)", result.Patchsets)
	}
}

func TestProcessReviewPushManifestStructuralInvalid(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")

	// Manifest with branch_tip != actual tip
	bad := &manifest.Manifest{
		Branch: "feature", BranchTip: "1111111111111111111111111111111111111111",
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: "1111111111111111111111111111111111111111"}},
	}
	blob := tr.hashManifestBlob(bad)
	_, err := runReviewPush(t, tr.bare,
		Batch{
			Branch:   &Update{Old: zeroSHA, New: a, Ref: "refs/heads/feature"},
			Manifest: &Update{Old: zeroSHA, New: blob, Ref: "refs/gitstack/branches/feature/manifest"},
			BranchOf: "feature",
		}, "", "")
	if err == nil {
		t.Errorf("accepted manifest with branch_tip mismatch")
	}
}

// TestProcessReviewPushReportsResolveOutcomes pins the structured resolve
// outcome lines (issue #169): a manifest-borne resolve that succeeds emits
// `gs-resolved <id>`, a failing one emits `gs-resolve-failed <id> <reason>`
// without rejecting the push, and the resolved thread actually carries a
// thread_resolved op afterwards.
func TestProcessReviewPushReportsResolveOutcomes(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")

	// Plant a root comment on R1 so one resolve can succeed.
	authorULID := "01HPABCDEFGHJKMNPQRSTVWXYZ"
	threadID := "01HV0000000000000000000THD"
	appendTestOps(t, tr.bare, "R1", authorULID, fmt.Sprintf(
		`{"op":"comment_created","op_id":"01HV0000000000000000000001","author":"%s","created_at":"2026-05-17T10:00:00Z","comment_id":"%s","body":"needs fix","anchor":{"kind":"change"}}`,
		authorULID, threadID))

	// A well-formed ULID (the emission gate lets it through) that no comment
	// carries, so the failure comes from emitThreadOp's not-found path.
	missingID := "01HV0000000000000000M155NG"
	m := &manifest.Manifest{
		Branch: "feature", BranchTip: a,
		Reviews:  []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}},
		Resolves: []string{threadID, missingID},
	}
	blob := tr.hashManifestBlob(m)
	pusherULID := "01HPZZZZZZZZZZZZZZZZZZZZZZ"
	result, err := runReviewPush(t, tr.bare,
		Batch{
			Branch:   &Update{Old: zeroSHA, New: a, Ref: "refs/heads/feature"},
			Manifest: &Update{Old: zeroSHA, New: blob, Ref: "refs/gitstack/branches/feature/manifest"},
			BranchOf: "feature",
		}, "", pusherULID)
	if err != nil {
		t.Fatalf("ProcessReviewPush: %v\nstderr: %s", err, result.Stderr)
	}
	if want := "remote: gs-resolved " + threadID + "\n"; !strings.Contains(result.Stdout, want) {
		t.Errorf("stdout missing %q:\n%s", want, result.Stdout)
	}
	if want := "remote: gs-resolve-failed " + missingID + " "; !strings.Contains(result.Stdout, want) {
		t.Errorf("stdout missing %q:\n%s", want, result.Stdout)
	}
	// The successful resolve landed as a thread_resolved op on the pusher's ref.
	state, err := projection.ResolutionState(context.Background(), storetest.MustOpen(t, tr.bare), "R1")
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := state[threadID]; !ok || !r.Resolved {
		t.Errorf("thread %s not resolved after push: %+v", threadID, state)
	}
}

// TestProcessReviewPushResolveRejectsForgedLine pins the emission gate for
// client-controlled resolve ids (issue #169 follow-up): a non-ULID id — here
// one carrying an embedded newline that tries to forge a `remote: gs-resolved`
// line — must be reported as gs-resolve-failed with the id sanitized, and must
// never produce a gs-resolved line.
func TestProcessReviewPushResolveRejectsForgedLine(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")
	m := &manifest.Manifest{
		Branch: "feature", BranchTip: a,
		Reviews:  []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}},
		Resolves: []string{"evil\nremote: gs-resolved 01HV0000000000000000000THD"},
	}
	blob := tr.hashManifestBlob(m)
	result, err := runReviewPush(t, tr.bare,
		Batch{
			Branch:   &Update{Old: zeroSHA, New: a, Ref: "refs/heads/feature"},
			Manifest: &Update{Old: zeroSHA, New: blob, Ref: "refs/gitstack/branches/feature/manifest"},
			BranchOf: "feature",
		}, "", "01HPZZZZZZZZZZZZZZZZZZZZZZ")
	if err != nil {
		t.Fatalf("ProcessReviewPush: %v", err)
	}
	if !strings.Contains(result.Stdout, "remote: gs-resolve-failed invalid-id not a valid thread id: ") {
		t.Errorf("stdout missing sanitized gs-resolve-failed line:\n%s", result.Stdout)
	}
	if strings.Contains(result.Stdout, "remote: gs-resolved 01HV0000000000000000000THD") {
		t.Errorf("forged gs-resolved line leaked into stdout:\n%s", result.Stdout)
	}
	for _, line := range strings.Split(result.Stdout, "\n") {
		if strings.HasPrefix(line, "remote: gs-resolved") {
			t.Errorf("unexpected gs-resolved line %q in stdout:\n%s", line, result.Stdout)
		}
	}
}

// TestProcessReviewPushResolveWithoutPusherReportsFailure pins the
// unattributable-pusher case: resolves cannot be applied without an
// authenticated pusher, and that must be reported (not silently skipped).
func TestProcessReviewPushResolveWithoutPusherReportsFailure(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")
	m := &manifest.Manifest{
		Branch: "feature", BranchTip: a,
		Reviews:  []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}},
		Resolves: []string{"01HV0000000000000000000THD"},
	}
	blob := tr.hashManifestBlob(m)
	result, err := runReviewPush(t, tr.bare,
		Batch{
			Branch:   &Update{Old: zeroSHA, New: a, Ref: "refs/heads/feature"},
			Manifest: &Update{Old: zeroSHA, New: blob, Ref: "refs/gitstack/branches/feature/manifest"},
			BranchOf: "feature",
		}, "", "")
	if err != nil {
		t.Fatalf("ProcessReviewPush: %v", err)
	}
	if !strings.Contains(result.Stdout, "remote: gs-resolve-failed 01HV0000000000000000000THD ") {
		t.Errorf("stdout missing gs-resolve-failed line:\n%s", result.Stdout)
	}
}

func TestProcessReviewPushLGTMResetOnForcePush(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")
	m1 := &manifest.Manifest{
		Branch: "feature", BranchTip: a,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}},
	}
	blob1 := tr.hashManifestBlob(m1)
	if _, err := runReviewPush(t, tr.bare,
		Batch{
			Branch:   &Update{Old: zeroSHA, New: a, Ref: "refs/heads/feature"},
			Manifest: &Update{Old: zeroSHA, New: blob1, Ref: "refs/gitstack/branches/feature/manifest"},
			BranchOf: "feature",
		}, "", ""); err != nil {
		t.Fatalf("initial: %v", err)
	}
	tr.updateRef("refs/heads/feature", a)
	tr.updateRef("refs/gitstack/branches/feature/manifest", blob1)

	// Plant an active LGTM on R1 by writing an op on a reviewer's user ref.
	reviewerULID := "01HPABCDEFGHJKMNPQRSTVWXYZ"
	appendTestOps(t, tr.bare, "R1", reviewerULID, fmt.Sprintf(
		`{"op":"lgtm_given","op_id":"01HV0000000000000000000001","author":"%s","created_at":"2026-05-17T10:00:00Z","patchset":1}`, reviewerULID))

	// Force-push: amend a's content (must change the tree, not just message,
	// or the classifier sees the same slice-diff and labels it as rebase).
	if err := os.WriteFile(filepath.Join(tr.work, "a.txt"), []byte("a-amended"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr.git("add", "a.txt")
	tr.git("commit", "--amend", "-m", "a-amended")
	a2 := tr.revParse("HEAD")
	tr.pushBranch("feature", "refs/heads/feature")
	m2 := &manifest.Manifest{
		Branch: "feature", BranchTip: a2,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a2}},
	}
	blob2 := tr.hashManifestBlob(m2)
	result, err := runReviewPush(t, tr.bare,
		Batch{
			Branch:   &Update{Old: a, New: a2, Ref: "refs/heads/feature"},
			Manifest: &Update{Old: blob1, New: blob2, Ref: "refs/gitstack/branches/feature/manifest"},
			BranchOf: "feature",
		}, "", "")
	if err != nil {
		t.Fatalf("force-push: %v", err)
	}
	if len(result.Patchsets) != 1 || result.Patchsets[0].Kind != store.PatchsetKindForcePush {
		t.Errorf("patchsets = %+v", result.Patchsets)
	}

	// The reviewer's LGTM should now be withdrawn by the system actor.
	state, err := projection.LGTMState(context.Background(), storetest.MustOpen(t, tr.bare), "R1")
	if err != nil {
		t.Fatal(err)
	}
	if l, ok := state[reviewerULID]; !ok || l.Status != "withdrawn" {
		t.Errorf("LGTM not withdrawn: %+v", state)
	}
}

func TestProcessReviewPushManifestDeletionWithBranchDelete(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")
	m := &manifest.Manifest{
		Branch: "feature", BranchTip: a,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}},
	}
	blob := tr.hashManifestBlob(m)
	tr.updateRef("refs/heads/feature", a)
	tr.updateRef("refs/gitstack/branches/feature/manifest", blob)

	// Manifest-only deletion
	_, err := runReviewPush(t, tr.bare,
		Batch{
			Manifest: &Update{Old: blob, New: zeroSHA, Ref: "refs/gitstack/branches/feature/manifest"},
			BranchOf: "feature",
		}, "", "")
	if err != nil {
		t.Errorf("manifest deletion rejected: %v", err)
	}
}

// TestProcessReviewPushManifestDeletionClearsDescription pins that retiring a
// stack (--clear-manifest) also retires its stack description, so a later
// stack that reuses the branch name does not inherit stale text.
func TestProcessReviewPushManifestDeletionClearsDescription(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")
	m := &manifest.Manifest{
		Branch: "feature", BranchTip: a,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}},
	}
	blob := tr.hashManifestBlob(m)
	tr.updateRef("refs/heads/feature", a)
	tr.updateRef("refs/gitstack/branches/feature/manifest", blob)
	if err := storetest.SetBranchDescription(context.Background(), tr.bare, "feature", "stack overview", ""); err != nil {
		t.Fatalf("set description: %v", err)
	}

	_, err := runReviewPush(t, tr.bare,
		Batch{
			Manifest: &Update{Old: blob, New: zeroSHA, Ref: "refs/gitstack/branches/feature/manifest"},
			BranchOf: "feature",
		}, "", "")
	if err != nil {
		t.Fatalf("manifest deletion rejected: %v", err)
	}
	if hasDescription(t, tr.bare, "feature") {
		t.Error("description still exists after manifest deletion")
	}
}

func TestProcessReviewPushPushIDMonotonic(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")
	m1 := &manifest.Manifest{
		Branch: "feature", BranchTip: a,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}},
	}
	blob1 := tr.hashManifestBlob(m1)
	r1, err := runReviewPush(t, tr.bare,
		Batch{
			Branch:   &Update{Old: zeroSHA, New: a, Ref: "refs/heads/feature"},
			Manifest: &Update{Old: zeroSHA, New: blob1, Ref: "refs/gitstack/branches/feature/manifest"},
			BranchOf: "feature",
		}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if r1.PushID != 1 {
		t.Errorf("push 1 = %d", r1.PushID)
	}
	tr.updateRef("refs/heads/feature", a)
	tr.updateRef("refs/gitstack/branches/feature/manifest", blob1)

	b := tr.commit("b.txt", "b")
	tr.pushBranch("feature", "refs/heads/feature")
	m2 := &manifest.Manifest{Branch: "feature", BranchTip: b, Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: b}}}
	blob2 := tr.hashManifestBlob(m2)
	r2, err := runReviewPush(t, tr.bare,
		Batch{
			Branch:   &Update{Old: a, New: b, Ref: "refs/heads/feature"},
			Manifest: &Update{Old: blob1, New: blob2, Ref: "refs/gitstack/branches/feature/manifest"},
			BranchOf: "feature",
		}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if r2.PushID != 2 {
		t.Errorf("push 2 = %d", r2.PushID)
	}
}

// Smoke that the dispatcher accepts a vanilla branch push.
func TestPreReceiveAcceptsVanillaBranchPush(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")
	_ = a

	b, msg := preprocess([]Update{{Old: zeroSHA, New: a, Ref: "refs/heads/feature"}})
	if msg != "" {
		t.Fatalf("rejected: %s", msg)
	}
	if b.Manifest != nil {
		t.Errorf("unexpected manifest")
	}
}

func TestProcessReviewPushReportsContention(t *testing.T) {
	// Trivial smoke: the validate phase surfaces lower-layer errors as
	// non-nil. Triggered by passing a malformed batch.
	tr := newTestRepo(t)
	_, err := runReviewPush(t, tr.bare,
		Batch{
			Manifest: &Update{Old: zeroSHA, New: "deadbeef", Ref: "refs/gitstack/branches/feature/manifest"},
			BranchOf: "feature",
		}, "", "")
	if err == nil {
		t.Errorf("accepted bogus manifest sha")
	}
	if errors.Is(err, errors.New("never")) {
		t.Fatal("unreachable")
	}
}

// TestValidateReviewPushWritesNothing pins the #263 invariant: pre-receive's
// half of a review push leaves no durable trace. A receive-pack killed after
// the hook returned 0 must leave no pin, no review record, no push id and
// no resolve behind, so nothing can point at objects the server never
// received.
func TestValidateReviewPushWritesNothing(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	b := tr.commit("b.txt", "b")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")

	// A planted thread so the manifest can carry a resolve that would
	// otherwise be applied.
	authorULID := "01HPABCDEFGHJKMNPQRSTVWXYZ"
	threadID := "01HV0000000000000000000THD"
	appendTestOps(t, tr.bare, "R1", authorULID, fmt.Sprintf(
		`{"op":"comment_created","op_id":"01HV0000000000000000000001","author":"%s","created_at":"2026-05-17T10:00:00Z","comment_id":"%s","body":"needs fix","anchor":{"kind":"change"}}`,
		authorULID, threadID))

	m := &manifest.Manifest{
		Branch: "feature", BranchTip: b,
		Reviews:  []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}, {ReviewID: "R2", TipSHA: b}},
		Resolves: []string{threadID},
	}
	blob := tr.hashManifestBlob(m)
	before := gitBareForHookTest(t, tr.bare, "for-each-ref", "--format=%(refname) %(objectname)")

	err := ValidateReviewPush(context.Background(), storetest.MustOpen(t, tr.bare), tr.bare, Batch{
		Branch:   &Update{Old: zeroSHA, New: b, Ref: "refs/heads/feature"},
		Manifest: &Update{Old: zeroSHA, New: blob, Ref: "refs/gitstack/branches/feature/manifest"},
		BranchOf: "feature",
	}, "main", nil)
	if err != nil {
		t.Fatalf("ValidateReviewPush: %v", err)
	}

	if after := gitBareForHookTest(t, tr.bare, "for-each-ref", "--format=%(refname) %(objectname)"); after != before {
		t.Errorf("pre-receive changed the ref namespace:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	for _, id := range []string{"R1", "R2"} {
		if _, _, err := storetest.LoadReview(context.Background(), tr.bare, id); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s meta after pre-receive: err = %v, want ErrNotFound", id, err)
		}
	}
	state, err := projection.ResolutionState(context.Background(), storetest.MustOpen(t, tr.bare), "R1")
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := state[threadID]; ok && r.Resolved {
		t.Errorf("thread %s resolved by pre-receive; resolves must wait for post-receive", threadID)
	}
}

// TestPushClassifiesAgainstTheRecordedManifest pins where the recording
// finds the previous manifest: the one the records reflect, not the
// current ref (which already holds the new blob by the time post-receive
// runs). Reading the current ref instead would classify every push as
// initial.
func TestPushClassifiesAgainstTheRecordedManifest(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")
	const mRef = "refs/gitstack/branches/feature/manifest"

	blob1 := tr.hashManifestBlob(&manifest.Manifest{Branch: "feature", BranchTip: a, Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}}})
	if _, err := runReviewPush(t, tr.bare, Batch{
		Branch:   &Update{Old: zeroSHA, New: a, Ref: "refs/heads/feature"},
		Manifest: &Update{Old: zeroSHA, New: blob1, Ref: mRef},
		BranchOf: "feature",
	}, "", ""); err != nil {
		t.Fatalf("initial: %v", err)
	}

	b := tr.commit("b.txt", "b")
	tr.pushBranch("feature", "refs/heads/feature")
	blob2 := tr.hashManifestBlob(&manifest.Manifest{Branch: "feature", BranchTip: b, Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: b}}})
	// Receive-pack has committed both refs; the manifest ref reads blob2.
	result, err := runReviewPush(t, tr.bare, Batch{
		Branch:   &Update{Old: a, New: b, Ref: "refs/heads/feature"},
		Manifest: &Update{Old: blob1, New: blob2, Ref: mRef},
		BranchOf: "feature",
	}, "", "")
	if err != nil {
		t.Fatalf("second push: %v", err)
	}
	if len(result.Patchsets) != 1 || result.Patchsets[0].Kind != store.PatchsetKindFastForward || result.Patchsets[0].Num != 2 {
		t.Errorf("patchsets = %+v; want one fast_forward patchset numbered 2", result.Patchsets)
	}
	rec, _, err := storetest.LoadReview(context.Background(), tr.bare, "R1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Patchsets) != 2 || rec.Patchsets[1].OldTipSHA != a {
		t.Errorf("R1 patchsets = %+v; want patchset 2 with old_tip %s", rec.Patchsets, a)
	}
}

// appendTestOps appends ops, one bundle, to author's op log on reviewID in
// the repo at bare, through the review store as the server writes them.
func appendTestOps(t *testing.T, bare, reviewID, author string, ops ...string) {
	t.Helper()
	ctx := context.Background()
	bundle := make([]json.RawMessage, len(ops))
	for i, op := range ops {
		bundle[i] = json.RawMessage(op)
	}
	if err := store.Apply(ctx, storetest.MustOpen(t, bare), func(w store.Writer) error {
		return w.AppendOps(ctx, store.OpBundle{
			ReviewID: reviewID, AuthorULID: author, Ops: bundle,
			At: time.Date(2026, 5, 17, 10, 0, 0, 0, time.UTC), Message: "test ops",
		})
	}); err != nil {
		t.Fatal(err)
	}
}
