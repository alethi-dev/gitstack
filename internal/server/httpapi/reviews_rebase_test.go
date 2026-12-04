package httpapi

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestServerRebaseStackOntoMovedMain drives the bottom-up rebase loop the client
// runs for `gs review rebase --stack --onto main`: main advanced after a 2-deep
// stack was pushed, so each review is rebased in turn. The bottom rebases onto
// the new main; the upper rebases onto the bottom's rewritten tip; and rebasing
// the top advances the branch ref to the fully rebased stack.
func TestServerRebaseStackOntoMovedMain(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	// Stack: R1 adds a.txt on base, R2 adds b.txt on R1.
	r1tip := commitFile(t, bare, base, "a.txt", "a\n")
	r2tip := commitFile(t, bare, r1tip, "b.txt", "b\n")
	mustUpdateRef(t, bare, "refs/heads/feat", r2tip)
	r1 := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, r1tip)
	r2 := openReviewWithPatchsetTree(t, bare, "R2", "feat", 2, r1tip, r2tip)
	_, e1 := storetest.SaveReview(context.Background(), bare, r1, "")
	must2(t, e1)
	_, e2 := storetest.SaveReview(context.Background(), bare, r2, "")
	must2(t, e2)
	// main advances with a non-conflicting change.
	newMain := commitFile(t, bare, base, "c.txt", "c\n")
	mustUpdateRef(t, bare, "refs/heads/main", newMain)

	// Rebase the bottom review onto main: branch must NOT move yet.
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/rebase", `{"onto":"main"}`)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("R1 rebase status %d, want 200", res.StatusCode)
	}
	if got := mustRevParse(t, bare, "refs/heads/feat"); got != r2tip {
		t.Fatalf("branch moved on a non-top rebase: %s", got)
	}
	r1n, _, _ := storetest.LoadReview(context.Background(), bare, "R1")
	r1new := r1n.Patchsets[len(r1n.Patchsets)-1].TipSHA
	if parent := mustRevParse(t, bare, r1new+"^"); parent != newMain {
		t.Fatalf("R1 new tip parent %s, want newMain %s", parent, newMain)
	}
	assertCommittedBlob(t, bare, r1new, "c.txt", "c\n") // carries main's new commit
	assertCommittedBlob(t, bare, r1new, "a.txt", "a\n") // and the review's change

	// Rebase the top review: its base is R1's rewritten tip, and the branch ref
	// now advances to the fully rebased stack tip.
	res = authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R2/rebase", `{"onto":"main"}`)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("R2 rebase status %d, want 200", res.StatusCode)
	}
	r2n, _, _ := storetest.LoadReview(context.Background(), bare, "R2")
	r2new := r2n.Patchsets[len(r2n.Patchsets)-1].TipSHA
	if got := mustRevParse(t, bare, "refs/heads/feat"); got != r2new {
		t.Fatalf("branch tip %s, want R2 new tip %s", got, r2new)
	}
	if parent := mustRevParse(t, bare, r2new+"^"); parent != r1new {
		t.Fatalf("R2 new tip parent %s, want R1 new tip %s", parent, r1new)
	}
	for _, f := range []string{"a.txt", "b.txt", "c.txt", "m.txt"} {
		if _, err := newGitCmd(bare, "cat-file", "-e", r2new+":"+f).Output(); err != nil {
			t.Fatalf("rebased stack tip missing %s: %v", f, err)
		}
	}
}

// TestServerRebaseConflictFlagsReview rebases a review whose slice textually
// conflicts with the moved base: the endpoint returns 409 needs_rebase, flags
// the review, and moves no refs.
func TestServerRebaseConflictFlagsReview(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "shared.txt", "orig\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	r1tip := commitFile(t, bare, base, "shared.txt", "SIDE\n")
	mustUpdateRef(t, bare, "refs/heads/feat", r1tip)
	r1 := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, r1tip)
	_, e1 := storetest.SaveReview(context.Background(), bare, r1, "")
	must2(t, e1)
	// main edits the same line differently.
	newMain := commitFile(t, bare, base, "shared.txt", "MAIN\n")
	mustUpdateRef(t, bare, "refs/heads/main", newMain)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/rebase", `{"onto":"main"}`)
	defer res.Body.Close()
	if res.StatusCode != 409 {
		t.Fatalf("status %d, want 409", res.StatusCode)
	}
	if code := errCode(t, res); code != "needs_rebase" {
		t.Fatalf("want needs_rebase, got %q", code)
	}
	if got := mustRevParse(t, bare, "refs/heads/feat"); got != r1tip {
		t.Fatalf("branch moved despite conflict: %s", got)
	}
	rn, _, _ := storetest.LoadReview(context.Background(), bare, "R1")
	if !rn.NeedsRebase || rn.RebaseOntoSHA != newMain {
		t.Fatalf("review not flagged needs_rebase onto newMain: %+v", rn)
	}
}

// TestServerRebaseTopBranchRefDivergedPersistsNothing: rebasing the TOP review
// when refs/heads/<branch> is not at the review's tip (an abandoned carve left
// the ref ahead, or a concurrent push moved it) must refuse branch_moved
// BEFORE persisting anything. The old behavior appended the rebase patchset,
// saved the record, and only then failed the branch CAS — leaving the review
// store pointing at rebased tips the branch ref never adopted, which the
// manifest GET then served to every client (issue #242).
func TestServerRebaseTopBranchRefDivergedPersistsNothing(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	r1tip := commitFile(t, bare, base, "a.txt", "a\n")
	// The branch ref sits one commit ABOVE the top review's tip (e.g. an
	// abandoned carve whose ref move never happened).
	stray := commitFile(t, bare, r1tip, "stray.txt", "s\n")
	mustUpdateRef(t, bare, "refs/heads/feat", stray)
	r1 := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, r1tip)
	_, e1 := storetest.SaveReview(context.Background(), bare, r1, "")
	must2(t, e1)
	newMain := commitFile(t, bare, base, "c.txt", "c\n")
	mustUpdateRef(t, bare, "refs/heads/main", newMain)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/rebase", `{"onto":"main"}`)
	defer res.Body.Close()
	if res.StatusCode != 409 {
		t.Fatalf("status %d, want 409", res.StatusCode)
	}
	if code := errCode(t, res); code != "branch_moved" {
		t.Fatalf("want branch_moved, got %q", code)
	}
	rn, _, _ := storetest.LoadReview(context.Background(), bare, "R1")
	if len(rn.Patchsets) != 1 {
		t.Fatalf("rebase persisted %d patchsets despite refusing; want the original 1", len(rn.Patchsets))
	}
	if got := mustRevParse(t, bare, "refs/heads/feat"); got != stray {
		t.Fatalf("branch ref moved on refusal: %s", got)
	}
}

// TestServerRebaseValidatesOntoBeforeGit covers the `onto` request field: an
// option-shaped or otherwise malformed value is refused with 400 bad_onto
// before git ever sees it (a branch literally named "-x" exists, so a bare
// name that reached git would have resolved), while a full commit SHA and a
// refs/heads/-prefixed branch name are accepted alongside the plain branch
// name the other tests use.
func TestServerRebaseValidatesOntoBeforeGit(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	r1tip := commitFile(t, bare, base, "a.txt", "a\n")
	mustUpdateRef(t, bare, "refs/heads/feat", r1tip)
	r1 := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, r1tip)
	_, e1 := storetest.SaveReview(context.Background(), bare, r1, "")
	must2(t, e1)
	newMain := commitFile(t, bare, base, "c.txt", "c\n")
	mustUpdateRef(t, bare, "refs/heads/main", newMain)
	mustUpdateRef(t, bare, "refs/heads/-x", newMain)

	for _, onto := range []string{"-x", "--output=pwned", "refs/heads/-x", "a b", "nope"} {
		res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/rebase", `{"onto":"`+onto+`"}`)
		if res.StatusCode != 400 {
			res.Body.Close()
			t.Fatalf("onto=%q: status %d, want 400", onto, res.StatusCode)
		}
		if code := errCode(t, res); code != "bad_onto" {
			t.Fatalf("onto=%q: code %q, want bad_onto", onto, code)
		}
		res.Body.Close()
	}
	if _, err := os.Stat(filepath.Join(bare, "pwned")); err == nil {
		t.Fatal("option-shaped onto reached git and wrote a file")
	}
	if got := mustRevParse(t, bare, "refs/heads/feat"); got != r1tip {
		t.Fatalf("branch moved after refused rebases: %s", got)
	}

	// A full commit SHA is accepted and is the base the slice is replayed onto.
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/rebase", `{"onto":"`+newMain+`"}`)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("onto=<sha>: status %d, want 200", res.StatusCode)
	}
	r1n, _, _ := storetest.LoadReview(context.Background(), bare, "R1")
	r1new := r1n.Patchsets[len(r1n.Patchsets)-1].TipSHA
	if parent := mustRevParse(t, bare, r1new+"^"); parent != newMain {
		t.Fatalf("R1 new tip parent %s, want newMain %s", parent, newMain)
	}

	// An explicitly prefixed branch name is accepted too (a no-op now).
	res = authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/rebase", `{"onto":"refs/heads/main"}`)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("onto=refs/heads/main: status %d, want 200", res.StatusCode)
	}
}

// TestServerRebaseStackSyncsManifest pins the rebase sibling of issue #295:
// rebasing the top review advances the branch, so the manifest must follow
// (it kept the pre-rebase branch_tip, and an abandon of the top was then
// refused branch_ref_diverged). Mid-loop, with only the bottom rebased, the
// rows do not stack on each other yet and the manifest is left alone.
func TestServerRebaseStackSyncsManifest(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	r1tip := commitFile(t, bare, base, "a.txt", "a\n")
	r2tip := commitFile(t, bare, r1tip, "b.txt", "b\n")
	mustUpdateRef(t, bare, "refs/heads/feat", r2tip)
	for _, r := range []*store.Review{
		openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, r1tip),
		openReviewWithPatchsetTree(t, bare, "R2", "feat", 2, r1tip, r2tip),
	} {
		_, err := storetest.SaveReview(context.Background(), bare, r, "")
		must2(t, err)
	}
	before := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: r2tip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: r1tip}, {ReviewID: "R2", TipSHA: r2tip}},
	}
	writeServerManifest(t, bare, before)
	mustUpdateRef(t, bare, "refs/heads/main", commitFile(t, bare, base, "c.txt", "c\n"))

	for _, id := range []string{"R1", "R2"} {
		res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/"+id+"/rebase", `{"onto":"main"}`)
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("%s rebase status %d, want 200", id, res.StatusCode)
		}
		if id == "R1" {
			if got := readServerManifest(t, bare, "feat"); !reflect.DeepEqual(got, before) {
				t.Errorf("manifest after the bottom rebase = %+v; want it unchanged", got)
			}
		}
	}
	r1new, r2new := latestTip(t, bare, "R1"), latestTip(t, bare, "R2")
	want := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: r2new,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: r1new}, {ReviewID: "R2", TipSHA: r2new}},
	}
	if got := readServerManifest(t, bare, "feat"); !reflect.DeepEqual(got, want) {
		t.Errorf("manifest after the stack rebase = %+v; want %+v", got, want)
	}
}
