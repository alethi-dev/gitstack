package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// landedStack lands a two-review stack on main as squash commits: R1 adds
// one.txt, R2 adds two.txt, in one land. It returns main's tip before them.
func (f *approvalFixture) landedStack(t *testing.T) string {
	t.Helper()
	before := f.base
	c1 := commitFile(t, f.bare, before, "one.txt", "one\n")
	c2 := commitFile(t, f.bare, c1, "two.txt", "two\n")
	mustUpdateRef(t, f.bare, "refs/heads/main", c2)
	for i, landed := range []string{c1, c2} {
		id := []string{"R1", "R2"}[i]
		r := openReviewWithPatchsetTree(t, f.bare, id, "feat", i+1, before, landed)
		r.Repo = "alice/demo"
		r.Title = "add " + []string{"one", "two"}[i]
		r.AuthorULID = f.bob.ULID
		r.Status = store.StatusLanded
		r.LandedCommitSHA = landed
		r.LandedMergeKind = store.MergeKindSquash
		r.LandedAt = "2026-10-16T10:00:00Z"
		r.LandID = "L1"
		if _, err := storetest.SaveReview(context.Background(), f.bare, r, ""); err != nil {
			t.Fatal(err)
		}
	}
	// Keep the id allocator ahead of the seeded records, as real creates do.
	f.reviewSeq = 2
	return before
}

func (f *approvalFixture) do(t *testing.T, method, path, token, body string, out any) int {
	t.Helper()
	req, err := http.NewRequest(method, f.url+"/api/v1/repos/alice/demo"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if out != nil {
		_ = json.NewDecoder(res.Body).Decode(out)
	}
	return res.StatusCode
}

func TestRevertGetListsTheLandedStack(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	f.landedStack(t)
	var got struct {
		BaseBranch string             `json:"base_branch"`
		Stack      []revertStackEntry `json:"stack"`
	}
	if code := f.do(t, "GET", "/reviews/R2/revert", eveToken, "", &got); code != 200 {
		t.Fatalf("status %d", code)
	}
	want := []revertStackEntry{{"R1", "add one", "squash"}, {"R2", "add two", "squash"}}
	if got.BaseBranch != "main" || !reflect.DeepEqual(got.Stack, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestRevertStackUpToTheTop(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	before := f.landedStack(t)
	var got struct {
		Branch    string   `json:"branch"`
		ReviewIDs []string `json:"review_ids"`
		Top       string   `json:"top_review_id"`
	}
	if code := f.do(t, "POST", "/reviews/R2/revert", eveToken, `{"branch":""}`, &got); code != 200 {
		t.Fatalf("status %d", code)
	}
	if got.Branch != "revert-r1-r2" || !reflect.DeepEqual(got.ReviewIDs, []string{"R3", "R4"}) || got.Top != "R4" {
		t.Fatalf("got %+v", got)
	}
	// Newest landed commit comes off first: R3 reverts R2, R4 reverts R1.
	for id, title := range map[string]string{"R3": "Revert: add two", "R4": "Revert: add one"} {
		rev, _, err := storetest.LoadReview(context.Background(), f.bare, id)
		if err != nil {
			t.Fatal(err)
		}
		if rev.Title != title || rev.Status != store.StatusOpen || rev.BranchName != got.Branch || rev.AuthorULID != f.eve.ULID {
			t.Fatalf("%s = %+v", id, rev)
		}
	}
	m := readServerManifest(t, f.bare, got.Branch)
	if len(m.Reviews) != 2 || m.Reviews[0].ReviewID != "R3" || m.Reviews[1].ReviewID != "R4" || m.BranchTip != m.Reviews[1].TipSHA {
		t.Fatalf("manifest = %+v", m)
	}
	// The revert stack's tip has main's tree from before the stack landed.
	if a, b := mustRevParse(t, f.bare, m.BranchTip+"^{tree}"), mustRevParse(t, f.bare, before+"^{tree}"); a != b {
		t.Fatalf("revert tip tree %s, want %s", a, b)
	}
}

func TestRevertUpToALowerReviewLeavesTheUpperOnes(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	f.landedStack(t)
	var got struct {
		Branch    string   `json:"branch"`
		ReviewIDs []string `json:"review_ids"`
	}
	if code := f.do(t, "POST", "/reviews/R1/revert", aliceToken, `{"branch":"undo-one"}`, &got); code != 200 {
		t.Fatalf("status %d", code)
	}
	if got.Branch != "undo-one" || len(got.ReviewIDs) != 1 {
		t.Fatalf("got %+v", got)
	}
	m := readServerManifest(t, f.bare, "undo-one")
	if out, err := newGitCmd(f.bare, "ls-tree", "--name-only", m.BranchTip).Output(); err != nil || strings.Contains(string(out), "one.txt") || !strings.Contains(string(out), "two.txt") {
		t.Fatalf("tree after reverting R1 = %q (%v)", out, err)
	}
	// The branch exists now: a second revert onto it refuses.
	if code := f.do(t, "POST", "/reviews/R1/revert", aliceToken, `{"branch":"undo-one"}`, nil); code != 409 {
		t.Fatalf("revert onto an existing branch: status %d, want 409", code)
	}
}

func TestRevertRefusesAnOpenReview(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	id := f.review(t, f.bob)
	if code := f.do(t, "POST", "/reviews/"+id+"/revert", aliceToken, `{}`, nil); code != 409 {
		t.Fatalf("status %d, want 409", code)
	}
}

func TestRevertConflictRefusesAndWritesNothing(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	f.landedStack(t)
	// Later work on main edits the file R1 added.
	tip := mustRevParse(t, f.bare, "refs/heads/main")
	mustUpdateRef(t, f.bare, "refs/heads/main", commitFile(t, f.bare, tip, "one.txt", "changed\n"))
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if code := f.do(t, "POST", "/reviews/R1/revert", aliceToken, `{"branch":"undo-one"}`, &env); code != 409 || env.Error.Code != "revert_conflict" {
		t.Fatalf("status %d code %q, want 409 revert_conflict", code, env.Error.Code)
	}
	if _, err := newGitCmd(f.bare, "rev-parse", "--verify", "--quiet", "refs/heads/undo-one").Output(); err == nil {
		t.Fatal("a refused revert created its branch")
	}
}

// TestRevertRefusesALaneKeyOrUnmanifestableBranch pins the up-front branch
// check: a lane key (@<ulid>/x) would make open reviews that read as that
// user's lane stack, and a name git accepts but no stack can use (a+b) would
// fail at the manifest after the branch, pins and reviews were written. Both
// refuse before anything is written.
func TestRevertRefusesALaneKeyOrUnmanifestableBranch(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	f.landedStack(t)
	for _, name := range []string{"@" + f.bob.ULID + "/x", "a+b"} {
		var env struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		body, err := json.Marshal(map[string]string{"branch": name})
		if err != nil {
			t.Fatal(err)
		}
		if code := f.do(t, "POST", "/reviews/R2/revert", eveToken, string(body), &env); code != 400 || env.Error.Code != "invalid_branch" {
			t.Fatalf("%s: status %d code %q, want 400 invalid_branch", name, code, env.Error.Code)
		}
		if _, err := newGitCmd(f.bare, "rev-parse", "--verify", "--quiet", "refs/heads/"+name).Output(); err == nil {
			t.Fatalf("%s: a refused revert created its branch", name)
		}
		if _, err := newGitCmd(f.bare, "rev-parse", "--verify", "--quiet", "refs/gitstack/reviews/R3/patchsets/1").Output(); err == nil {
			t.Fatalf("%s: a refused revert pinned a patchset", name)
		}
		if code := f.do(t, "GET", "/reviews/R3", eveToken, "", nil); code != 404 {
			t.Fatalf("%s: GET /reviews/R3 status %d, want 404", name, code)
		}
	}
}

// TestRevertOfAnUndoneChangeRefuses pins nothing_to_revert: a review whose
// change main already took back (by hand, or by an earlier revert) has an
// empty revert, which refuses and writes nothing instead of failing.
func TestRevertOfAnUndoneChangeRefuses(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	c0 := commitFile(t, f.bare, f.base, "x.txt", "a\n")
	c1 := commitFile(t, f.bare, c0, "x.txt", "b\n")
	undone := commitFile(t, f.bare, c1, "x.txt", "a\n")
	mustUpdateRef(t, f.bare, "refs/heads/main", undone)
	r := openReviewWithPatchsetTree(t, f.bare, "R1", "feat", 1, c0, c1)
	r.Repo, r.Title, r.AuthorULID = "alice/demo", "x to b", f.bob.ULID
	r.Status, r.LandedCommitSHA, r.LandedMergeKind, r.LandedAt, r.LandID = store.StatusLanded, c1, store.MergeKindSquash, "2026-10-16T10:00:00Z", "L1"
	if _, err := storetest.SaveReview(context.Background(), f.bare, r, ""); err != nil {
		t.Fatal(err)
	}
	f.reviewSeq = 1
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if code := f.do(t, "POST", "/reviews/R1/revert", aliceToken, `{"branch":"undo-x"}`, &env); code != 409 || env.Error.Code != "nothing_to_revert" {
		t.Fatalf("status %d code %q, want 409 nothing_to_revert", code, env.Error.Code)
	}
	if _, err := newGitCmd(f.bare, "rev-parse", "--verify", "--quiet", "refs/heads/undo-x").Output(); err == nil {
		t.Fatal("a refused revert created its branch")
	}
}
