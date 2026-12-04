package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	gsmanifest "github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// buildDeltaBare creates a bare repo with `main` and a `feature` branch that is
// one commit ahead of main, and returns the bare path plus the two tip SHAs.
func buildDeltaBare(t *testing.T) (bare, mainTip, featureTip string) {
	t.Helper()
	dir := repocachetest.Root(t)
	bare = repotest.Path(dir, "alice", "site")
	work := filepath.Join(dir, "work")
	gitRun(t, dir, "init", "--bare", bare)
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, work, "init", "--initial-branch=main")
	gitRun(t, work, "config", "user.name", "Alice")
	gitRun(t, work, "config", "user.email", "alice@example.com")
	if err := os.WriteFile(filepath.Join(work, "f.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, work, "add", "f.txt")
	gitRun(t, work, "commit", "-m", "initial")
	gitRun(t, work, "branch", "feature")
	gitRun(t, work, "checkout", "feature")
	if err := os.WriteFile(filepath.Join(work, "f.txt"), []byte("base\nfeature change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, work, "add", "f.txt")
	gitRun(t, work, "commit", "-m", "feature work")
	gitRun(t, work, "push", bare, "main", "feature")
	mainTip = gitCap(t, work, "rev-parse", "main")
	featureTip = gitCap(t, work, "rev-parse", "feature")
	return bare, mainTip, featureTip
}

// createBranchDeltaReview opens a branch-delta review on bare (a repo
// buildDeltaBare made, alice/site under its root) through the git side, as
// the web form does, with a refusal mapped back to the form's errors.
func createBranchDeltaReview(ctx context.Context, bare, _, defaultBranch, base, compare, title string, author *users.User) (struct{ ReviewID string }, error) {
	s := &Server{opts: Options{Stacks: local.NewStacks(filepath.Dir(filepath.Dir(filepath.Dir(bare))), local.StacksConfig{}, nil)}}
	authorULID := ""
	if author != nil {
		authorULID = author.ULID
	}
	if base == "" || compare == "" {
		return struct{ ReviewID string }{}, errSameBranch
	}
	change, err := s.opts.Stacks.CreateReview(ctx, gitserver.CreateReviewRequest{
		Repo: repotest.RepoID("alice", "site"), Branch: compare, CompareTo: base,
		DefaultBranch: defaultBranch, Title: title, AuthorULID: authorULID,
	})
	if err != nil {
		return struct{ ReviewID string }{}, stackCreateErr(err, compare)
	}
	return struct{ ReviewID string }{change.Reviews[0].Review.ReviewID}, nil
}

func TestCreateBranchDeltaReview(t *testing.T) {
	t.Parallel()
	bare, mainTip, featureTip := buildDeltaBare(t)
	ctx := context.Background()

	out, err := createBranchDeltaReview(ctx, bare, "alice/site", "main", "main", "feature", "", nil)
	if err != nil {
		t.Fatalf("createBranchDeltaReview: %v", err)
	}
	rec, _, err := storetest.LoadReview(ctx, bare, out.ReviewID)
	if err != nil {
		t.Fatalf("LoadReview: %v", err)
	}
	if rec.BranchName != "feature" {
		t.Errorf("BranchName = %q, want feature", rec.BranchName)
	}
	if rec.BaseBranch != "main" {
		t.Errorf("BaseBranch = %q, want main", rec.BaseBranch)
	}
	if rec.PositionInStack != 1 {
		t.Errorf("PositionInStack = %d, want 1", rec.PositionInStack)
	}
	if rec.Origin != "" {
		t.Errorf("Origin = %q, want empty (native)", rec.Origin)
	}
	if rec.DefaultMergeKind != store.MergeKindSquash {
		t.Errorf("DefaultMergeKind = %q, want squash", rec.DefaultMergeKind)
	}
	if len(rec.Patchsets) != 1 {
		t.Fatalf("patchsets = %d, want 1", len(rec.Patchsets))
	}
	ps := rec.Patchsets[0]
	if ps.TipSHA != featureTip {
		t.Errorf("TipSHA = %q, want %q", ps.TipSHA, featureTip)
	}
	if ps.BaseSHA != mainTip {
		t.Errorf("BaseSHA = %q, want merge-base %q", ps.BaseSHA, mainTip)
	}
	if len(ps.CommitSHAs) != 1 || ps.CommitSHAs[0] != featureTip {
		t.Errorf("CommitSHAs = %v, want [%s]", ps.CommitSHAs, featureTip)
	}

	ref, err := refs.ManifestRef("feature")
	if err != nil {
		t.Fatal(err)
	}
	blob, err := refs.ReadTip(ctx, bare, ref)
	if err != nil {
		t.Fatalf("manifest ReadTip: %v", err)
	}
	body, err := gitBytes(ctx, bare, "cat-file", "-p", blob)
	if err != nil {
		t.Fatal(err)
	}
	man, err := gsmanifest.UnmarshalBlob(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(man.Reviews) != 1 || man.Reviews[0].ReviewID != out.ReviewID {
		t.Errorf("manifest reviews = %+v, want one row %s", man.Reviews, out.ReviewID)
	}
	if man.BranchTip != featureTip {
		t.Errorf("manifest BranchTip = %q, want %q", man.BranchTip, featureTip)
	}
}

func TestCreateBranchDeltaReviewSameBranch(t *testing.T) {
	t.Parallel()
	bare, _, _ := buildDeltaBare(t)
	_, err := createBranchDeltaReview(context.Background(), bare, "alice/site", "main", "main", "main", "", nil)
	if !errors.Is(err, errSameBranch) {
		t.Fatalf("err = %v, want errSameBranch", err)
	}
}

func TestCreateBranchDeltaReviewEmptyDelta(t *testing.T) {
	t.Parallel()
	bare, _, _ := buildDeltaBare(t)
	// base=feature, compare=main: merge-base(feature,main)=main tip, so
	// main-tip..main is empty.
	_, err := createBranchDeltaReview(context.Background(), bare, "alice/site", "main", "feature", "main", "", nil)
	if !errors.Is(err, errNoDeltaCommits) {
		t.Fatalf("err = %v, want errNoDeltaCommits", err)
	}
}

func TestCreateBranchDeltaReviewRefusesExistingStack(t *testing.T) {
	t.Parallel()
	bare, _, _ := buildDeltaBare(t)
	ctx := context.Background()
	if _, err := storetest.SaveReview(ctx, bare, &store.Review{
		ReviewID:        "R1",
		Repo:            "alice/site",
		BranchName:      "feature",
		BaseBranch:      "main",
		PositionInStack: 1,
		Status:          store.StatusOpen,
		CreatedAt:       "2026-05-22T00:00:00Z",
		Patchsets: []store.Patchset{{
			Num:          1,
			Kind:         store.PatchsetKindInitial,
			TipSHA:       strings.Repeat("2", 40),
			BranchPushID: "p1",
			CreatedAt:    "2026-05-22T00:00:00Z",
		}},
	}, ""); err != nil {
		t.Fatal(err)
	}
	_, err := createBranchDeltaReview(ctx, bare, "alice/site", "main", "main", "feature", "", nil)
	if !errors.Is(err, errCompareHasReviews) {
		t.Fatalf("err = %v, want errCompareHasReviews", err)
	}
}

func TestBranchDeltaReviewIsLandable(t *testing.T) {
	t.Parallel()
	bare, _, featureTip := buildDeltaBare(t)
	ctx := context.Background()

	out, err := createBranchDeltaReview(ctx, bare, "alice/site", "main", "main", "feature", "merge feature", nil)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	plan, lerr := landing.BuildPlan(ctx, storetest.MustOpen(t, bare), bare, "alice/site", "feature", out.ReviewID)
	if lerr != nil {
		t.Fatalf("BuildPlan rejected a single-review delta: %v", lerr)
	}

	newMain, _, err := landing.BuildLandedHistoryWithOptions(ctx, bare, plan, store.MergeKindSquash, "", gitcmd.CommitOptions{})
	if err != nil {
		t.Fatalf("BuildLandedHistory: %v", err)
	}

	// A squash land places the compare tree on top of base, so the landed
	// commit's tree must equal the feature tip's tree.
	wantTree, err := commitTreeSHA(ctx, bare, featureTip)
	if err != nil {
		t.Fatal(err)
	}
	gotTree, err := commitTreeSHA(ctx, bare, newMain)
	if err != nil {
		t.Fatal(err)
	}
	if gotTree != wantTree {
		t.Errorf("landed tree = %s, want feature tree %s", gotTree, wantTree)
	}
}

// A dash-leading branch name is refused before it reaches git, with the same
// error a nonexistent branch gets. The refs/heads/-x ref really exists here,
// so the test also proves the bare name never resolves it.
func TestCreateBranchDeltaReviewRejectsOptionShapedBranchNames(t *testing.T) {
	t.Parallel()
	bare, _, featureTip := buildDeltaBare(t)
	gitRun(t, bare, "update-ref", "refs/heads/-x", featureTip)
	ctx := context.Background()
	for _, name := range []string{"-x", "--output=pwned", "nope"} {
		if _, err := createBranchDeltaReview(ctx, bare, "alice/site", "main", "main", name, "", nil); !errors.Is(err, errBranchNotFound) {
			t.Errorf("compare=%q: err = %v, want errBranchNotFound", name, err)
		}
		if _, err := createBranchDeltaReview(ctx, bare, "alice/site", "main", name, "feature", "", nil); !errors.Is(err, errBranchNotFound) {
			t.Errorf("base=%q: err = %v, want errBranchNotFound", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(bare, "pwned")); err == nil {
		t.Fatal("option-shaped branch name reached git and wrote a file")
	}
}

// TestCreateBranchDeltaReviewOffDefaultBase pins that a web-created review
// into a branch other than the default carries that base the way the CLI's
// --base does (in the manifest), and that a base carrying an open stack of
// its own is refused.
func TestCreateBranchDeltaReviewOffDefaultBase(t *testing.T) {
	t.Parallel()
	bare, mainTip, _ := buildDeltaBare(t)
	ctx := context.Background()
	gitRun(t, filepath.Dir(bare), "--git-dir", bare, "update-ref", "refs/heads/release", mainTip)

	out, err := createBranchDeltaReview(ctx, bare, "alice/site", "main", "release", "feature", "", nil)
	if err != nil {
		t.Fatalf("createBranchDeltaReview: %v", err)
	}
	rec, _, err := storetest.LoadReview(ctx, bare, out.ReviewID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.BaseBranch != "release" {
		t.Errorf("BaseBranch = %q, want release", rec.BaseBranch)
	}
	blob, err := refs.ReadTip(ctx, bare, "refs/gitstack/branches/feature/manifest")
	if err != nil {
		t.Fatal(err)
	}
	body, err := gitBytes(ctx, bare, "cat-file", "-p", blob)
	if err != nil {
		t.Fatal(err)
	}
	man, err := gsmanifest.UnmarshalBlob(body)
	if err != nil {
		t.Fatal(err)
	}
	if man.Base != "release" {
		t.Errorf("manifest base = %q, want release", man.Base)
	}

	// feature now carries a stack: it cannot be another review's base.
	gitRun(t, filepath.Dir(bare), "--git-dir", bare, "update-ref", "refs/heads/other", mainTip)
	if _, err := previewBranchDelta(ctx, deltaLocal(bare), deltaRepo, "main", "feature", "other"); err != nil {
		t.Fatalf("preview: %v", err)
	}
	var refused *baseRefusedError
	if _, err := createBranchDeltaReview(ctx, bare, "alice/site", "main", "feature", "other", "", nil); !errors.As(err, &refused) || refused.Code != store.BaseStacked {
		t.Fatalf("create into a stack branch: err = %v, want the stacked-base refusal", err)
	}
	if got, err := previewBranchDelta(ctx, deltaLocal(bare), deltaRepo, "main", "feature", "other"); err != nil || got.Problem != "That base has open reviews of its own. Pick another base." {
		t.Fatalf("preview into a stack branch = %+v, %v", got, err)
	}
	// release is what feature's stack lands into: no stack of its own.
	gitRun(t, filepath.Dir(bare), "--git-dir", bare, "update-ref", "refs/heads/release", featureTipOf(t, bare))
	if _, err := createBranchDeltaReview(ctx, bare, "alice/site", "main", "main", "release", "", nil); !errors.As(err, &refused) || refused.Code != store.BaseOfStack {
		t.Fatalf("create on another stack's base: err = %v, want the stack-home refusal", err)
	}
	if got, _ := previewBranchDelta(ctx, deltaLocal(bare), deltaRepo, "main", "main", "release"); !strings.Contains(got.Problem, "Other reviews land into release") {
		t.Fatalf("preview on another stack's base = %+v", got)
	}
}

func featureTipOf(t *testing.T, bare string) string {
	t.Helper()
	return strings.TrimSpace(gitCap(t, filepath.Dir(bare), "--git-dir", bare, "rev-parse", "refs/heads/feature"))
}
