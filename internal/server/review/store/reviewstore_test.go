package store_test

import (
	"context"
	"errors"
	"os/exec"
	"sort"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

func newReview(id, status string) *store.Review {
	return &store.Review{
		ReviewID:         id,
		Repo:             "myapp",
		BranchName:       "add-auth",
		BaseBranch:       "main",
		PositionInStack:  1,
		AuthorULID:       "01HPABCDEFGHJKMNPQRSTVWXYZ",
		Title:            "demo",
		Status:           status,
		CreatedAt:        "2026-05-17T10:00:00Z",
		DefaultMergeKind: store.MergeKindSquash,
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	r := newReview("R1", store.StatusOpen)
	if _, err := store.SaveReview(ctx, openBare(bare), r, ""); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, _, err := openBare(bare).LoadReview(ctx, "R1")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got.Title != "demo" || got.PositionInStack != 1 {
		t.Errorf("round-trip: %+v", got)
	}
}

func TestSaveLoadRoundTripOrigin(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	r := newReview("R1", store.StatusOpen)
	r.Origin = "github-pr"
	r.OriginRef = "12"
	// A pull request push records the GitHub account that made it.
	tip := strings.Repeat("a", 40)
	r.Patchsets = []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial, TipSHA: tip, CommitSHAs: []string{tip},
		BranchPushID: "P1", CreatedAt: "2026-05-17T10:00:00Z", PushedByULID: "00000000000000000000SYSTEM", PushedByGitHubID: 501}}
	if _, err := store.SaveReview(ctx, openBare(bare), r, ""); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, _, err := openBare(bare).LoadReview(ctx, "R1")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got.Origin != "github-pr" || got.OriginRef != "12" {
		t.Errorf("origin round-trip: Origin=%q OriginRef=%q", got.Origin, got.OriginRef)
	}
	if got.Patchsets[0].PushedByGitHubID != 501 {
		t.Errorf("patchset pusher round-trip: PushedByGitHubID=%d; want 501", got.Patchsets[0].PushedByGitHubID)
	}
}

// A patchset pushed with an agent's token keeps PushedByAgent through a
// save and a load, and through a save that appends a patchset to it; one
// pushed by a person reads back false.
func TestSaveLoadRoundTripPushedByAgent(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	r := newReview("R1", store.StatusOpen)
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	r.Patchsets = []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial, TipSHA: a, CommitSHAs: []string{a},
		BranchPushID: "P1", CreatedAt: "2026-12-03T10:00:00Z", PushedByULID: "01HCCCCCCCCCCCCCCCCCCCCCCC", PushedByAgent: true}}
	v, err := store.SaveReview(ctx, openBare(bare), r, "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	got, _, err := openBare(bare).LoadReview(ctx, "R1")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !got.Patchsets[0].PushedByAgent {
		t.Fatalf("PushedByAgent did not round-trip: %+v", got.Patchsets[0])
	}
	got.Patchsets = append(got.Patchsets, store.Patchset{Num: 2, Kind: store.PatchsetKindForcePush, TipSHA: b,
		CommitSHAs: []string{b}, OldTipSHA: a, BranchPushID: "P2", CreatedAt: "2026-12-03T11:00:00Z",
		PushedByULID: "01HCCCCCCCCCCCCCCCCCCCCCCC"})
	if _, err := store.SaveReview(ctx, openBare(bare), got, v); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, _, err = openBare(bare).LoadReview(ctx, "R1")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(got.Patchsets) != 2 || !got.Patchsets[0].PushedByAgent || got.Patchsets[1].PushedByAgent {
		t.Errorf("patchsets = %+v; want the first pushed by an agent and the second not", got.Patchsets)
	}
}

func TestLoadNotFound(t *testing.T) {
	bare := newBare(t)
	if _, _, err := openBare(bare).LoadReview(context.Background(), "R42"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("err = %v; want ErrNotFound", err)
	}
}

// TestLoadMalformedIDIsNotFound pins #294: a malformed id names no review, so
// it classifies as ErrNotFound (a caller's 404) rather than an opaque error
// that surfaces as a 500.
func TestLoadMalformedIDIsNotFound(t *testing.T) {
	bare := newBare(t)
	for _, id := range []string{"3", "abc", "R", "R-1", "r3", ""} {
		if _, _, err := openBare(bare).LoadReview(context.Background(), id); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("LoadReview(%q) err = %v; want ErrNotFound", id, err)
		}
	}
}

func TestSaveCASRejectsStaleOldSHA(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	r := newReview("R1", store.StatusOpen)
	sha1, err := store.SaveReview(ctx, openBare(bare), r, "")
	if err != nil {
		t.Fatal(err)
	}
	r.Title = "v2"
	if _, err := store.SaveReview(ctx, openBare(bare), r, sha1); err != nil {
		t.Fatalf("legit update: %v", err)
	}
	// Now retry with the stale sha1 — must fail
	r.Title = "v3"
	if _, err := store.SaveReview(ctx, openBare(bare), r, sha1); !errors.Is(err, store.ErrContention) {
		t.Errorf("stale CAS: err = %v; want ErrContention", err)
	}
}

func TestMutateAppendPatchset(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	r := newReview("R1", store.StatusOpen)
	if _, err := store.SaveReview(ctx, openBare(bare), r, ""); err != nil {
		t.Fatal(err)
	}
	p := store.Patchset{
		Num: 1, Kind: store.PatchsetKindInitial, TipSHA: validSHA1, TipTreeSHA: validSHA1,
		BaseSHA: validSHA256, BaseTreeSHA: validSHA256, CommitSHAs: []string{validSHA1},
		BranchPushID: "P1", CreatedAt: "2026-05-17T10:01:00Z", PushedByULID: r.AuthorULID,
	}
	if err := store.AppendPatchset(ctx, openBare(bare), "R1", p); err != nil {
		t.Fatal(err)
	}
	got, _, err := openBare(bare).LoadReview(ctx, "R1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Patchsets) != 1 || got.Patchsets[0].Num != 1 || got.Patchsets[0].Kind != store.PatchsetKindInitial {
		t.Errorf("patchsets = %+v", got.Patchsets)
	}
	// Duplicate Num should reject
	if err := store.AppendPatchset(ctx, openBare(bare), "R1", p); err == nil {
		t.Errorf("dup num accepted")
	}
}

func TestDeleteReviewClearsPins(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	r := newReview("R1", store.StatusOpen)
	if _, err := store.SaveReview(ctx, openBare(bare), r, ""); err != nil {
		t.Fatal(err)
	}
	// Manually write a patchset pin
	cmd := exec.Command("git", "--git-dir", bare, "update-ref",
		"refs/gitstack/reviews/R1/patchsets/1",
		"0000000000000000000000000000000000000000")
	_ = cmd.Run() // expected to fail because the SHA is invalid; use an actual commit instead.
	// Build a real commit to point the patchset ref at.
	wt := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"-c", "user.name=t", "-c", "user.email=t@x", "commit", "--allow-empty", "-m", "x"},
	} {
		c := exec.Command("git", append([]string{"-C", wt}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	tipBytes, _ := exec.Command("git", "-C", wt, "rev-parse", "HEAD").Output()
	tip := string(tipBytes)
	tip = tip[:40]
	// fetch into bare
	if out, err := exec.Command("git", "-C", wt, "push", bare, "main:refs/heads/main").CombinedOutput(); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "--git-dir", bare, "update-ref",
		"refs/gitstack/reviews/R1/patchsets/1", tip).CombinedOutput(); err != nil {
		t.Fatalf("write pin: %v\n%s", err, out)
	}

	if err := store.DeleteReview(ctx, openBare(bare), bare, "R1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openBare(bare).LoadReview(ctx, "R1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("after delete: %v", err)
	}
	out, _ := exec.Command("git", "--git-dir", bare, "for-each-ref",
		"refs/gitstack/reviews/R1/").Output()
	if len(out) > 0 {
		t.Errorf("pins not deleted: %s", out)
	}
}

func TestListReviewsFilters(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	// Three reviews: R1 open/branch=add-auth, R2 landed/branch=add-auth, R3 open/branch=other
	for _, spec := range []struct {
		id, branch, status string
	}{
		{"R1", "add-auth", store.StatusOpen},
		{"R2", "add-auth", store.StatusLanded},
		{"R3", "other", store.StatusOpen},
	} {
		r := newReview(spec.id, spec.status)
		r.BranchName = spec.branch
		if _, err := store.SaveReview(ctx, openBare(bare), r, ""); err != nil {
			t.Fatal(err)
		}
	}
	got, err := store.ListReviews(ctx, openBare(bare), store.Filter{Status: store.StatusOpen})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Errorf("open = %d, want 2 (%v)", len(got), ids(got))
	}
	got, _ = store.ListReviews(ctx, openBare(bare), store.Filter{Branch: "add-auth"})
	if len(got) != 2 {
		t.Errorf("branch=add-auth = %d, want 2", len(got))
	}
	got, _ = store.ListReviews(ctx, openBare(bare), store.Filter{Branch: "add-auth", Status: store.StatusOpen})
	if len(got) != 1 || got[0].ReviewID != "R1" {
		t.Errorf("filtered = %v", ids(got))
	}
	got, _ = store.ListReviews(ctx, openBare(bare), store.Filter{})
	if len(got) != 3 {
		t.Errorf("no filter = %d", len(got))
	}
}

// TestListReviewsLargeBatch lists 2,500 records, unfiltered and filtered.
func TestListReviewsLargeBatch(t *testing.T) {
	bare := newBare(t)
	const n = 2500
	openBranch := seedBenchReviews(t, bare, n)
	ctx := context.Background()
	all, err := store.ListReviews(ctx, openBare(bare), store.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != n {
		t.Fatalf("unfiltered = %d reviews; want %d", len(all), n)
	}
	open, err := store.ListReviews(ctx, openBare(bare), store.Filter{Repo: "bench/repo", Branch: openBranch, Status: store.StatusOpen})
	if err != nil {
		t.Fatal(err)
	}
	if len(open) == 0 {
		t.Fatalf("no open reviews on %s", openBranch)
	}
}

// TestListReviewsOrder verifies the documented order: by review number
// (R2 sorts before R10).
func TestListReviewsOrder(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	for _, id := range []string{"R2", "R10", "R1"} {
		if _, err := store.SaveReview(ctx, openBare(bare), newReview(id, store.StatusOpen), ""); err != nil {
			t.Fatal(err)
		}
	}
	got, err := store.ListReviews(ctx, openBare(bare), store.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, r := range got {
		order = append(order, r.ReviewID)
	}
	want := []string{"R1", "R2", "R10"}
	for i := range want {
		if i >= len(order) || order[i] != want[i] {
			t.Fatalf("order = %v; want %v", order, want)
		}
	}
}

// TestListReviewIDs verifies the body-free listing: same IDs and order as
// ListReviews, with allocator/pin refs ignored.
func TestListReviewIDs(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	for _, id := range []string{"R2", "R10", "R1"} {
		if _, err := store.SaveReview(ctx, openBare(bare), newReview(id, store.StatusOpen), ""); err != nil {
			t.Fatal(err)
		}
	}
	got, err := openBare(bare).ListReviewIDs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"R1", "R2", "R10"}
	if len(got) != len(want) {
		t.Fatalf("got %v; want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v; want %v", got, want)
		}
	}
}

func ids(rs []*store.Review) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.ReviewID
	}
	sort.Strings(out)
	return out
}

func TestMutateRetriesOnContention(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	r := newReview("R1", store.StatusOpen)
	if _, err := store.SaveReview(ctx, openBare(bare), r, ""); err != nil {
		t.Fatal(err)
	}
	// Mutate that bumps PositionInStack — runs twice if a concurrent write
	// happens between load and save.
	calls := 0
	err := store.Mutate(ctx, openBare(bare), "R1", func(r *store.Review) error {
		calls++
		if calls == 1 {
			// Sneak a concurrent write before save
			r2 := newReview("R1", store.StatusOpen)
			r2.Title = "interloper"
			r2.PositionInStack = 99
			if _, err := store.SaveReview(ctx, openBare(bare), r2, currentSHA(t, bare, "R1")); err != nil {
				t.Fatal(err)
			}
		}
		r.Title = "wanted"
		return nil
	})
	if err != nil {
		t.Fatalf("mutate: %v", err)
	}
	if calls < 2 {
		t.Errorf("mutate calls = %d; expected retry", calls)
	}
	got, _, _ := openBare(bare).LoadReview(ctx, "R1")
	if got.Title != "wanted" {
		t.Errorf("final title = %q", got.Title)
	}
}

func currentSHA(t *testing.T, bare, reviewID string) string {
	t.Helper()
	_, sha, err := openBare(bare).LoadReview(context.Background(), reviewID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return sha
}

// writeEmptyCommit creates a commit with an empty tree and returns its SHA.
func writeEmptyCommit(t *testing.T, bare string) string {
	t.Helper()
	run := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"--git-dir", bare}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	emptyTree := run("hash-object", "-w", "-t", "tree", "/dev/null")
	return run("commit-tree", emptyTree, "-m", "x")
}

func TestReviewRoundTripsNeedsRebaseFields(t *testing.T) {
	bare := newBare(t)
	in := &store.Review{
		ReviewID: "R1", Repo: "ns/n", BranchName: "b", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: store.MergeKindSquash,
		CreatedAt: "2026-05-27T00:00:00Z", AuthorULID: "01HPABCDEFGHJKMNPQRSTVWXYZ",
		NeedsRebase: true, RebaseConflictFiles: []string{"a.go"}, RebaseOntoSHA: validSHA1,
		Patchsets: []store.Patchset{},
	}
	if _, err := store.SaveReview(context.Background(), openBare(bare), in, ""); err != nil {
		t.Fatal(err)
	}
	got, _, err := openBare(bare).LoadReview(context.Background(), "R1")
	if err != nil {
		t.Fatal(err)
	}
	if !got.NeedsRebase || len(got.RebaseConflictFiles) != 1 || got.RebaseOntoSHA != validSHA1 {
		t.Fatalf("needs_rebase fields not round-tripped: %+v", got)
	}
}

func TestWritePatchsetPin(t *testing.T) {
	bare := newBare(t)
	tip := writeEmptyCommit(t, bare)
	if err := store.WritePatchsetPin(context.Background(), bare, "R1", 2, tip); err != nil {
		t.Fatal(err)
	}
	ref := "refs/gitstack/reviews/R1/patchsets/2"
	out, err := exec.CommandContext(context.Background(), "git", "--git-dir", bare, "rev-parse", ref).Output()
	if err != nil {
		t.Fatalf("pin ref missing: %v", err)
	}
	if strings.TrimSpace(string(out)) != tip {
		t.Fatalf("pin points at %q, want %q", strings.TrimSpace(string(out)), tip)
	}
}

// TestReviewRecordToleratesUnknownFields writes a record the way a newer
// server would (carrying a field this build does not know) and proves every
// reader still accepts it: a rollback past a release that added a review
// field must not fail ListReviews for the whole repository, and the audit
// must not flag the record for PruneInvalidReviews to delete.
func TestReviewRecordToleratesUnknownFields(t *testing.T) {
	ctx := context.Background()
	bare := newBare(t)
	r := realReviewWithPatchset(t, bare)
	body, err := store.MarshalReview(r)
	if err != nil {
		t.Fatal(err)
	}
	future := strings.Replace(string(body), "{\n", "{\n  \"field_from_a_newer_server\": \"x\",\n", 1)
	reviewdbtest.PlantRecord(t, bare, r.ReviewID, []byte(future))

	got, _, err := openBare(bare).LoadReview(ctx, r.ReviewID)
	if err != nil {
		t.Fatalf("LoadReview rejected a record with an unknown field: %v", err)
	}
	if got.Title != r.Title || len(got.Patchsets) != 1 {
		t.Errorf("LoadReview = %+v; want the known fields intact", got)
	}
	list, err := store.ListReviews(ctx, openBare(bare), store.Filter{})
	if err != nil {
		t.Fatalf("ListReviews rejected a record with an unknown field: %v", err)
	}
	if len(list) != 1 || list[0].ReviewID != r.ReviewID {
		t.Errorf("ListReviews = %+v; want just %s", list, r.ReviewID)
	}
	rep, err := store.AuditReviews(ctx, openBare(bare), bare)
	if err != nil {
		t.Fatalf("AuditReviews: %v", err)
	}
	if len(rep.Invalid) != 0 {
		t.Errorf("AuditReviews flagged the record: %+v", rep.Invalid)
	}
}

// realReviewWithPatchset is validReviewWithPatchset with its patchset tip at
// a commit the repository really has, so the audit's dangling-patchset scan
// has nothing to say about it.
func realReviewWithPatchset(t *testing.T, bare string) *store.Review {
	t.Helper()
	r := validReviewWithPatchset()
	c := realCommit(t, bare, "r1 tip")
	r.Patchsets[0].TipSHA = c
	r.Patchsets[0].CommitSHAs = []string{c}
	return r
}
