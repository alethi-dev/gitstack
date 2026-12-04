package server_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	reviewagg "github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

func TestResolveReviewDiffTargetDefaultsToParentReview(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bare, mainTip, r1Tip, r1Tree, r2Tip, r2Tree := seedStackForReviewBase(t)

	m := &manifest.Manifest{
		Branch:    "stack",
		BranchTip: r2Tip,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: r1Tip},
			{ReviewID: "R2", TipSHA: r2Tip},
		},
	}
	body, err := manifest.MarshalBlob(m)
	if err != nil {
		t.Fatalf("MarshalBlob: %v", err)
	}
	blob := gitStdin(t, bare, body, "hash-object", "-w", "--stdin")
	ref, _ := refs.ManifestRef("stack")
	gitRunBare(t, bare, "update-ref", ref, blob)

	if _, err := storetest.SaveReview(ctx, bare, &store.Review{
		ReviewID:        "R1",
		Repo:            "tester/demo",
		BranchName:      "stack",
		BaseBranch:      "main",
		PositionInStack: 1,
		AuthorULID:      "01HX0000000000000000000000",
		Title:           "bottom",
		Status:          store.StatusOpen,
		CreatedAt:       "2026-06-03T10:00:00Z",
		Patchsets: []store.Patchset{{
			Num: 1, Kind: store.PatchsetKindInitial,
			BaseSHA: "", TipSHA: r1Tip, TipTreeSHA: r1Tree,
		}},
	}, ""); err != nil {
		t.Fatalf("SaveReview R1: %v", err)
	}
	if _, err := storetest.SaveReview(ctx, bare, &store.Review{
		ReviewID:        "R2",
		Repo:            "tester/demo",
		BranchName:      "stack",
		BaseBranch:      "main",
		PositionInStack: 2,
		AuthorULID:      "01HX0000000000000000000000",
		Title:           "top",
		Status:          store.StatusOpen,
		CreatedAt:       "2026-06-03T10:00:00Z",
		Patchsets: []store.Patchset{{
			Num: 1, Kind: store.PatchsetKindInitial,
			BaseSHA: r1Tip, BaseTreeSHA: r1Tree, TipSHA: r2Tip, TipTreeSHA: r2Tree,
		}},
	}, ""); err != nil {
		t.Fatalf("SaveReview R2: %v", err)
	}

	refs, selected, _, err := uiserver.ResolveReviewDiffTarget(ctx, fixtures.LocalAt(t, bare), fixtures.RepoAt(t, bare), "R2", 1, "")
	if err != nil {
		t.Fatalf("ResolveReviewDiffTarget default: %v", err)
	}
	if selected.Key != "parent" || selected.Label != "R1" {
		t.Fatalf("selected = %+v, want parent R1", selected)
	}
	if refs.BaseSHA != r1Tip || refs.BaseTreeSHA != r1Tree || refs.TipSHA != r2Tip {
		t.Fatalf("refs = %+v, want base R1 tip and tip R2", refs)
	}

	refs, selected, _, err = uiserver.ResolveReviewDiffTarget(ctx, fixtures.LocalAt(t, bare), fixtures.RepoAt(t, bare), "R2", 1, "branch")
	if err != nil {
		t.Fatalf("ResolveReviewDiffTarget branch: %v", err)
	}
	if selected.Key != "branch" || refs.BaseSHA != mainTip {
		t.Fatalf("branch selected=%+v refs=%+v, want main base %s", selected, refs, mainTip)
	}
}

// A landed stack's branch deletion leaves the manifest ref behind (the push
// hook only retires the stack description on a pure branch delete). The diff
// resolver must treat that stale manifest as absent — matching the aggregate
// path, which gates on refs/heads — so the "recorded" base the review page
// selects for a landed review stays resolvable instead of 400ing.
func TestResolveReviewDiffTargetDeletedBranchIgnoresStaleManifest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bare, _, r1Tip, r1Tree, r2Tip, r2Tree := seedStackForReviewBase(t)

	m := &manifest.Manifest{
		Branch:    "stack",
		BranchTip: r2Tip,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: r1Tip},
			{ReviewID: "R2", TipSHA: r2Tip},
		},
	}
	body, err := manifest.MarshalBlob(m)
	if err != nil {
		t.Fatalf("MarshalBlob: %v", err)
	}
	blob := gitStdin(t, bare, body, "hash-object", "-w", "--stdin")
	ref, _ := refs.ManifestRef("stack")
	gitRunBare(t, bare, "update-ref", ref, blob)

	if _, err := storetest.SaveReview(ctx, bare, &store.Review{
		ReviewID:        "R2",
		Repo:            "tester/demo",
		BranchName:      "stack",
		BaseBranch:      "main",
		PositionInStack: 2,
		AuthorULID:      "01HX0000000000000000000000",
		Title:           "top",
		Status:          store.StatusLanded,
		CreatedAt:       "2026-06-03T10:00:00Z",
		Patchsets: []store.Patchset{{
			Num: 1, Kind: store.PatchsetKindInitial,
			BaseSHA: r1Tip, BaseTreeSHA: r1Tree, TipSHA: r2Tip, TipTreeSHA: r2Tree,
		}},
	}, ""); err != nil {
		t.Fatalf("SaveReview R2: %v", err)
	}

	// Land-time pins keep the patchset objects reachable, then cleanup deletes
	// the branch head; the manifest ref survives both.
	gitRunBare(t, bare, "update-ref", "refs/gitstack/reviews/R2/patchsets/1", r2Tip)
	gitRunBare(t, bare, "update-ref", "-d", "refs/heads/stack")

	gotRefs, selected, _, err := uiserver.ResolveReviewDiffTarget(ctx, fixtures.LocalAt(t, bare), fixtures.RepoAt(t, bare), "R2", 1, "recorded")
	if err != nil {
		t.Fatalf("ResolveReviewDiffTarget recorded: %v", err)
	}
	if selected.Key != "recorded" || gotRefs.BaseSHA != r1Tip || gotRefs.TipSHA != r2Tip {
		t.Fatalf("selected=%+v refs=%+v, want recorded base %s", selected, gotRefs, r1Tip)
	}

	// The default must agree with the page (aggregate path): recorded, not the
	// stale manifest's parent.
	_, selected, _, err = uiserver.ResolveReviewDiffTarget(ctx, fixtures.LocalAt(t, bare), fixtures.RepoAt(t, bare), "R2", 1, "")
	if err != nil {
		t.Fatalf("ResolveReviewDiffTarget default: %v", err)
	}
	if selected.Key != "recorded" {
		t.Fatalf("default selected.Key = %q, want recorded", selected.Key)
	}

	// A page opened before the delete still asks for the parent review; the
	// recorded base (the parent's tip at push time) answers it.
	gotRefs, selected, _, err = uiserver.ResolveReviewDiffTarget(ctx, fixtures.LocalAt(t, bare), fixtures.RepoAt(t, bare), "R2", 1, "parent")
	if err != nil {
		t.Fatalf("ResolveReviewDiffTarget parent: %v", err)
	}
	if selected.Key != "recorded" || gotRefs.BaseSHA != r1Tip {
		t.Fatalf("parent after delete: selected=%+v refs=%+v, want recorded base %s", selected, gotRefs, r1Tip)
	}
}

func TestResolveReviewDiffTargetFromAggregateDefaultsToParentReview(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bare, _, r1Tip, r1Tree, r2Tip, r2Tree := seedStackForReviewBase(t)

	m := &manifest.Manifest{
		Branch:    "stack",
		BranchTip: r2Tip,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: r1Tip},
			{ReviewID: "R2", TipSHA: r2Tip},
		},
	}
	agg := &reviewagg.Aggregate{
		ReviewID:        "R2",
		Repo:            "tester/demo",
		BranchName:      "stack",
		BaseBranch:      "main",
		PositionInStack: 2,
		Manifest:        m,
		Patchsets: []reviewagg.Patchset{{
			Num: 1, Kind: store.PatchsetKindInitial,
			BaseSHA: r1Tip, BaseTreeSHA: r1Tree, TipSHA: r2Tip, TipTreeSHA: r2Tree,
		}},
	}

	refs, selected, _, err := uiserver.ResolveReviewDiffTargetFromAggregate(ctx, fixtures.LocalAt(t, bare), fixtures.RepoAt(t, bare), agg, 1, "")
	if err != nil {
		t.Fatalf("ResolveReviewDiffTargetFromAggregate default: %v", err)
	}
	if selected.Key != "parent" || selected.Label != "R1" {
		t.Fatalf("selected = %+v, want parent R1", selected)
	}
	if refs.BaseSHA != r1Tip || refs.BaseTreeSHA != r1Tree || refs.TipSHA != r2Tip {
		t.Fatalf("refs = %+v, want base R1 tip and tip R2", refs)
	}
}

// TestResolveReviewDiffTargetPRSyncedUsesMergeBase covers a PR-synced review
// whose base branch advanced past the PR's branch point (the GitHub "diverged"
// state). The patchset records BaseSHA = the base *branch tip* (pr.base.sha);
// the diff must resolve to merge-base(base, head) so it matches GitHub's
// three-dot PR view instead of a two-dot diff against the moved tip — which,
// when the base also touched the PR's files, renders an empty delta.
func TestResolveReviewDiffTargetPRSyncedUsesMergeBase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	bare := filepath.Join(dir, "repo.git")
	gitRun(t, "", "init", "--bare", "--initial-branch=main", bare)
	fixtures.RepoAt(t, bare) // placed before the test seeds its records
	gitRun(t, "", "init", "--initial-branch=main", work)
	gitRun(t, work, "config", "user.email", "test@example.com")
	gitRun(t, work, "config", "user.name", "Test")
	gitRun(t, work, "config", "commit.gpgsign", "false")

	// Branch point on main.
	writeFile(t, work, "README.md", "# demo\n\nintro\n")
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-m", "base")
	branchPoint := gitCap(t, work, "rev-parse", "HEAD")

	// PR branch: README gets the PR's change.
	gitRun(t, work, "checkout", "-b", "gh-pr/7")
	writeFile(t, work, "README.md", "# demo\n\nintro\n\nPR adds a section\n")
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-m", "pr change")
	head := gitCap(t, work, "rev-parse", "HEAD")
	headTree := gitCap(t, work, "rev-parse", "HEAD^{tree}")
	gitRun(t, work, "push", bare, "HEAD:refs/heads/gh-pr/7")

	// main advances past the branch point, also touching README (diverged base).
	gitRun(t, work, "checkout", "main")
	writeFile(t, work, "README.md", "# demo\n\nintro\n\nmain moves on\n")
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-m", "main advance 1")
	writeFile(t, work, "CHANGELOG.md", "v2\n")
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-m", "main advance 2")
	mainTip := gitCap(t, work, "rev-parse", "HEAD")
	mainTree := gitCap(t, work, "rev-parse", "HEAD^{tree}")
	gitRun(t, work, "push", bare, "HEAD:refs/heads/main")

	mergeBase := gitCap(t, work, "merge-base", mainTip, head)
	if mergeBase != branchPoint {
		t.Fatalf("merge-base = %s, want branch point %s", mergeBase, branchPoint)
	}

	m := &manifest.Manifest{
		Branch:    "gh-pr/7",
		BranchTip: head,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R7", TipSHA: head}},
	}
	body, err := manifest.MarshalBlob(m)
	if err != nil {
		t.Fatalf("MarshalBlob: %v", err)
	}
	blob := gitStdin(t, bare, body, "hash-object", "-w", "--stdin")
	ref, _ := refs.ManifestRef("gh-pr/7")
	gitRunBare(t, bare, "update-ref", ref, blob)

	if _, err := storetest.SaveReview(ctx, bare, &store.Review{
		ReviewID:        "R7",
		Repo:            "tester/demo",
		BranchName:      "gh-pr/7",
		BaseBranch:      "main",
		PositionInStack: 1,
		AuthorULID:      "01HX0000000000000000000000",
		Title:           "synced pr",
		Status:          store.StatusOpen,
		CreatedAt:       "2026-06-03T10:00:00Z",
		Origin:          "github-pr",
		OriginRef:       "7",
		Patchsets: []store.Patchset{{
			Num: 1, Kind: store.PatchsetKindInitial,
			BaseSHA: mainTip, BaseTreeSHA: mainTree, TipSHA: head, TipTreeSHA: headTree,
		}},
	}, ""); err != nil {
		t.Fatalf("SaveReview R7: %v", err)
	}

	gotRefs, selected, _, err := uiserver.ResolveReviewDiffTarget(ctx, fixtures.LocalAt(t, bare), fixtures.RepoAt(t, bare), "R7", 1, "")
	if err != nil {
		t.Fatalf("ResolveReviewDiffTarget: %v", err)
	}
	if selected.Key != "branch" {
		t.Fatalf("selected.Key = %q, want branch", selected.Key)
	}
	if gotRefs.BaseSHA != mergeBase {
		t.Fatalf("BaseSHA = %s, want merge-base %s (not diverged base tip %s)", gotRefs.BaseSHA, mergeBase, mainTip)
	}
	// The PR's README change must appear in the resolved base→tip diff (the bug
	// was an empty delta); main-only files (CHANGELOG.md) must not.
	names := diffNames(t, bare, gotRefs.BaseSHA, gotRefs.TipSHA)
	if !strings.Contains(names, "README.md") || strings.Contains(names, "CHANGELOG.md") {
		t.Fatalf("diff %s..%s names = %q, want README.md only", gotRefs.BaseSHA, gotRefs.TipSHA, names)
	}
}

// TestResolveReviewDiffTargetPriorPatchsetIsolatesReviewDelta covers the
// stacked-review base selector (issue #107): comparing patchset 2 of a
// mid-stack review against its own patchset 1 must show how *this review's*
// change evolved, not the base drift from the reviews below. The seed mimics a
// revise of the bottom review (R1) that rebases the top review (R2) untouched:
// a naive two-dot diff of R2's patchset tips would render exactly R1's
// revision and none of R2's own delta.
func TestResolveReviewDiffTargetPriorPatchsetIsolatesReviewDelta(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bare, shas := seedRebasedStackForReviewBase(t, "r2 change\n", "r2 change\n")

	gotRefs, selected, _, err := uiserver.ResolveReviewDiffTarget(ctx, fixtures.LocalAt(t, bare), fixtures.RepoAt(t, bare), "R2", 2, "patchset:1")
	if err != nil {
		t.Fatalf("ResolveReviewDiffTarget patchset:1: %v", err)
	}
	if selected.Key != "patchset:1" {
		t.Fatalf("selected.Key = %q, want patchset:1", selected.Key)
	}
	if gotRefs.TipSHA != shas.r2ps2Tip {
		t.Fatalf("TipSHA = %s, want R2 ps2 tip %s", gotRefs.TipSHA, shas.r2ps2Tip)
	}
	names := diffNames(t, bare, gotRefs.BaseSHA, gotRefs.TipSHA)
	if strings.Contains(names, "a.txt") {
		t.Fatalf("patchset compare leaked the lower review's delta: diff %s..%s names = %q, want no a.txt", gotRefs.BaseSHA, gotRefs.TipSHA, names)
	}
	if names != "" {
		t.Fatalf("pure-rebase patchset compare should be empty, got %q", names)
	}
}

// Same stack shape, but R2's own file also changed between its patchsets: the
// compare must show b.txt (the review's own evolution) and still exclude the
// lower review's a.txt drift.
func TestResolveReviewDiffTargetPriorPatchsetShowsOwnDelta(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bare, shas := seedRebasedStackForReviewBase(t, "r2 change\n", "r2 change v2\n")

	gotRefs, _, _, err := uiserver.ResolveReviewDiffTarget(ctx, fixtures.LocalAt(t, bare), fixtures.RepoAt(t, bare), "R2", 2, "patchset:1")
	if err != nil {
		t.Fatalf("ResolveReviewDiffTarget patchset:1: %v", err)
	}
	names := diffNames(t, bare, gotRefs.BaseSHA, gotRefs.TipSHA)
	if strings.Contains(names, "a.txt") {
		t.Fatalf("patchset compare leaked the lower review's delta: names = %q", names)
	}
	if !strings.Contains(names, "b.txt") {
		t.Fatalf("patchset compare lost the review's own delta: names = %q, want b.txt", names)
	}
	if gotRefs.TipSHA != shas.r2ps2Tip {
		t.Fatalf("TipSHA = %s, want R2 ps2 tip %s", gotRefs.TipSHA, shas.r2ps2Tip)
	}
}

// When the drift overlaps the prior patchset's own changes the replay
// conflicts (add/add on b.txt here) and the compare must keep the old
// tip-vs-tip behavior instead of erroring or hiding the delta.
func TestResolveReviewDiffTargetPriorPatchsetConflictFallsBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bare, shas := seedRebasedStackForReviewBase(t, "r2 change\n", "r2 change\n", withR1PS2AddingB("r1 also adds b\n"))

	gotRefs, _, _, err := uiserver.ResolveReviewDiffTarget(ctx, fixtures.LocalAt(t, bare), fixtures.RepoAt(t, bare), "R2", 2, "patchset:1")
	if err != nil {
		t.Fatalf("ResolveReviewDiffTarget patchset:1: %v", err)
	}
	if gotRefs.BaseSHA != shas.r2ps1Tip {
		t.Fatalf("BaseSHA = %s, want naive prior tip %s on conflicting replay", gotRefs.BaseSHA, shas.r2ps1Tip)
	}
	// A conflicting apply --3way must not spill conflict-marker files into the
	// process working directory (git treats cwd as the work tree of a bare
	// --git-dir invocation unless GIT_WORK_TREE says otherwise).
	if _, err := os.Stat("b.txt"); !os.IsNotExist(err) {
		t.Fatalf("conflicting replay spilled b.txt into the working directory")
	}
}

type rebasedStackSHAs struct {
	r1ps1Tip, r1ps2Tip string
	r2ps1Tip, r2ps2Tip string
}

type rebasedStackOption func(*rebasedStackSeed)

type rebasedStackSeed struct {
	r1PS2BBody string
}

// withR1PS2AddingB makes R1's push-2 revision also add b.txt (the file R2
// owns), so replaying R2's patchset-1 delta onto R1's new tip conflicts.
func withR1PS2AddingB(body string) rebasedStackOption {
	return func(s *rebasedStackSeed) { s.r1PS2BBody = body }
}

// seedRebasedStackForReviewBase builds a two-review stack pushed twice: push 1
// carves R1 (a.txt) + R2 (b.txt, content r2PS1Body); push 2 revises R1's a.txt
// and rebases R2 on top (content r2PS2Body). Patchset rows record the same
// Base/Tip SHAs the push hook would.
func seedRebasedStackForReviewBase(t *testing.T, r2PS1Body, r2PS2Body string, opts ...rebasedStackOption) (string, rebasedStackSHAs) {
	t.Helper()
	var seed rebasedStackSeed
	for _, opt := range opts {
		opt(&seed)
	}
	ctx := context.Background()
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	bare := filepath.Join(dir, "repo.git")
	gitRun(t, "", "init", "--bare", "--initial-branch=main", bare)
	fixtures.RepoAt(t, bare) // placed before the test seeds its records
	gitRun(t, "", "init", "--initial-branch=main", work)
	gitRun(t, work, "config", "user.email", "test@example.com")
	gitRun(t, work, "config", "user.name", "Test")
	gitRun(t, work, "config", "commit.gpgsign", "false")

	writeFile(t, work, "README.md", "# demo\n")
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-m", "base")
	gitRun(t, work, "push", bare, "HEAD:refs/heads/main")

	// Push 1: R1 adds a.txt, R2 adds b.txt.
	gitRun(t, work, "checkout", "-b", "stack")
	writeFile(t, work, "a.txt", "r1 v1\n")
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-m", "r1")
	var shas rebasedStackSHAs
	shas.r1ps1Tip = gitCap(t, work, "rev-parse", "HEAD")
	r1ps1Tree := gitCap(t, work, "rev-parse", "HEAD^{tree}")
	writeFile(t, work, "b.txt", r2PS1Body)
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-m", "r2")
	shas.r2ps1Tip = gitCap(t, work, "rev-parse", "HEAD")
	r2ps1Tree := gitCap(t, work, "rev-parse", "HEAD^{tree}")
	gitRun(t, work, "push", bare, "HEAD:refs/heads/stack")

	// Pin the ps1 tips like the push hook does so the objects stay reachable.
	gitRunBare(t, bare, "update-ref", "refs/gitstack/reviews/R1/patchsets/1", shas.r1ps1Tip)
	gitRunBare(t, bare, "update-ref", "refs/gitstack/reviews/R2/patchsets/1", shas.r2ps1Tip)

	// Push 2: R1's a.txt revised; R2 rebased on top with r2PS2Body.
	gitRun(t, work, "checkout", "-B", "stack", "main")
	writeFile(t, work, "a.txt", "r1 v2\n")
	if seed.r1PS2BBody != "" {
		writeFile(t, work, "b.txt", seed.r1PS2BBody)
	}
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-m", "r1 v2")
	shas.r1ps2Tip = gitCap(t, work, "rev-parse", "HEAD")
	r1ps2Tree := gitCap(t, work, "rev-parse", "HEAD^{tree}")
	writeFile(t, work, "b.txt", r2PS2Body)
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-m", "r2")
	shas.r2ps2Tip = gitCap(t, work, "rev-parse", "HEAD")
	r2ps2Tree := gitCap(t, work, "rev-parse", "HEAD^{tree}")
	gitRun(t, work, "push", "-f", bare, "HEAD:refs/heads/stack")

	m := &manifest.Manifest{
		Branch:    "stack",
		BranchTip: shas.r2ps2Tip,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: shas.r1ps2Tip},
			{ReviewID: "R2", TipSHA: shas.r2ps2Tip},
		},
	}
	body, err := manifest.MarshalBlob(m)
	if err != nil {
		t.Fatalf("MarshalBlob: %v", err)
	}
	blob := gitStdin(t, bare, body, "hash-object", "-w", "--stdin")
	ref, _ := refs.ManifestRef("stack")
	gitRunBare(t, bare, "update-ref", ref, blob)

	if _, err := storetest.SaveReview(ctx, bare, &store.Review{
		ReviewID:        "R1",
		Repo:            "tester/demo",
		BranchName:      "stack",
		BaseBranch:      "main",
		PositionInStack: 1,
		AuthorULID:      "01HX0000000000000000000000",
		Title:           "bottom",
		Status:          store.StatusOpen,
		CreatedAt:       "2026-06-03T10:00:00Z",
		Patchsets: []store.Patchset{
			{Num: 1, Kind: store.PatchsetKindInitial, BaseSHA: "", TipSHA: shas.r1ps1Tip, TipTreeSHA: r1ps1Tree},
			{Num: 2, Kind: store.PatchsetKindForcePush, BaseSHA: "", TipSHA: shas.r1ps2Tip, TipTreeSHA: r1ps2Tree},
		},
	}, ""); err != nil {
		t.Fatalf("SaveReview R1: %v", err)
	}
	if _, err := storetest.SaveReview(ctx, bare, &store.Review{
		ReviewID:        "R2",
		Repo:            "tester/demo",
		BranchName:      "stack",
		BaseBranch:      "main",
		PositionInStack: 2,
		AuthorULID:      "01HX0000000000000000000000",
		Title:           "top",
		Status:          store.StatusOpen,
		CreatedAt:       "2026-06-03T10:00:00Z",
		Patchsets: []store.Patchset{
			{Num: 1, Kind: store.PatchsetKindInitial, BaseSHA: shas.r1ps1Tip, BaseTreeSHA: r1ps1Tree, TipSHA: shas.r2ps1Tip, TipTreeSHA: r2ps1Tree},
			{Num: 2, Kind: store.PatchsetKindRebase, BaseSHA: shas.r1ps2Tip, BaseTreeSHA: r1ps2Tree, TipSHA: shas.r2ps2Tip, TipTreeSHA: r2ps2Tree},
		},
	}, ""); err != nil {
		t.Fatalf("SaveReview R2: %v", err)
	}
	return bare, shas
}

func seedStackForReviewBase(t *testing.T) (bare, mainTip, r1Tip, r1Tree, r2Tip, r2Tree string) {
	t.Helper()
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	bare = filepath.Join(dir, "repo.git")
	gitRun(t, "", "init", "--bare", "--initial-branch=main", bare)
	// Placed now, so the records the test seeds by path land where the git
	// side, which serves the placed repo, reads them.
	fixtures.RepoAt(t, bare)
	gitRun(t, "", "init", "--initial-branch=main", work)
	gitRun(t, work, "config", "user.email", "test@example.com")
	gitRun(t, work, "config", "user.name", "Test")
	gitRun(t, work, "config", "commit.gpgsign", "false")

	writeFile(t, work, "main.go", "package main\n\nfunc main() {}\n")
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-m", "main")
	mainTip = gitCap(t, work, "rev-parse", "HEAD")
	gitRun(t, work, "push", bare, "HEAD:refs/heads/main")

	gitRun(t, work, "checkout", "-b", "stack")
	writeFile(t, work, "main.go", "package main\n\nfunc main() { println(\"hello\") }\n")
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-m", "r1")
	r1Tip = gitCap(t, work, "rev-parse", "HEAD")
	r1Tree = gitCap(t, work, "rev-parse", "HEAD^{tree}")

	writeFile(t, work, "pkg/greet/greet.go", "package greet\n\nfunc Message() string { return \"hi\" }\n")
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-m", "r2")
	r2Tip = gitCap(t, work, "rev-parse", "HEAD")
	r2Tree = gitCap(t, work, "rev-parse", "HEAD^{tree}")
	gitRun(t, work, "push", bare, "HEAD:refs/heads/stack")
	return bare, mainTip, r1Tip, r1Tree, r2Tip, r2Tree
}

func writeFile(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func gitRunBare(t *testing.T, bare string, args ...string) {
	t.Helper()
	gitRun(t, "", append([]string{"--git-dir", bare}, args...)...)
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// diffNames lists the files that differ from base to tip, one per line,
// read through the git side: a patchset base replayed onto a moved base is
// written where the git side serves the repo (the storage core's cache),
// which the fixture's folder does not hold.
func diffNames(t *testing.T, bare, base, tip string) string {
	t.Helper()
	fl, err := fixtures.LocalAt(t, bare).FileList(context.Background(), fixtures.RepoAt(t, bare), gitserver.DiffRange{Base: base, Tip: tip})
	if err != nil {
		t.Fatalf("file list %s..%s: %v", base, tip, err)
	}
	names := make([]string, len(fl.Files))
	for i, f := range fl.Files {
		names[i] = f.Path
	}
	return strings.Join(names, "\n")
}

func gitCap(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func gitStdin(t *testing.T, bare string, stdin []byte, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
	cmd.Stdin = bytes.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
