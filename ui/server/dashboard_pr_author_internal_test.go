package server

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

const qBot = "01B0T000000000000000000000"

// prStack is alice/site with carol as a writer and one ejected review by
// the server's bot, whose pull request carol wrote on GitHub as carol-gh,
// pushed two days ago and requesting carol's review.
func prStack() dashboardRepoState {
	rec := qrepo()
	rec.WriteCollabs = append(rec.WriteCollabs, qCarol)
	rv := qreview("R1", "pr", 1, qBot, qps("R1", 1, store.PatchsetKindInitial, 48*time.Hour))
	rv.OriginAuthor = "carol-gh"
	rv.ReviewerULIDs = []string{qCarol}
	st := qstate(rec, stackFacts{Branch: "pr", Reviews: []*store.Review{rv}})
	st.PRAuthors = map[string][]string{"R1": {qCarol}}
	return st
}

// The dashboard judges a PR its author approved as unapproved, as the land
// gate does, and treats it as the owner's to review.
func TestEvaluateDashboardRepoPRAuthorLGTMDoesNotCount(t *testing.T) {
	t.Parallel()
	alice := &users.User{ULID: qAlice, Handle: "alice"}
	st := prStack()
	st.LGTM["R1"] = map[string]projection.LGTM{qCarol: qactive(1)}
	items, stacks := evaluateDashboardRepo(alice, st, qhandle, queueNow)
	if len(stacks) != 1 || stacks[0].Approved != 0 || stacks[0].Entries[0].HasLGTM {
		t.Fatalf("stack = %+v; want R1 unapproved: only its PR author approved it", stacks)
	}
	var unreviewed bool
	for _, it := range items {
		unreviewed = unreviewed || (it.ReviewID == "R1" && it.Reason == reasonUnreviewed)
	}
	if !unreviewed {
		t.Errorf("owner's queue = %v; want R1 as unreviewed: its only LGTM is its author's", renderQueue(items))
	}

	st.LGTM["R1"][qBob] = qactive(1)
	if _, stacks := evaluateDashboardRepo(alice, st, qhandle, queueNow); stacks[0].Approved != 1 {
		t.Errorf("with bob's LGTM: stack = %+v; want R1 approved", stacks[0])
	}
}

// A pull request the viewer wrote on GitHub never waits on them, matched
// by their linked GitHub login (without case).
func TestEvaluateDashboardRepoPRAuthorIsNotAsked(t *testing.T) {
	t.Parallel()
	carol := &users.User{ULID: qCarol, Handle: "carol", GitHubLogin: "Carol-GH"}
	items, _ := evaluateDashboardRepo(carol, prStack(), qhandle, queueNow)
	for _, it := range items {
		if it.ReviewID == "R1" {
			t.Errorf("PR author's queue has %v; want nothing for their own PR", renderQueue(items))
		}
	}
	// With no GitHub link, carol is an ordinary requested reviewer.
	unlinked := &users.User{ULID: qCarol, Handle: "carol-gh"}
	st := prStack()
	st.PRAuthors = nil
	if items, _ := evaluateDashboardRepo(unlinked, st, qhandle, queueNow); len(items) != 1 || items[0].Reason != reasonRequested {
		t.Errorf("unlinked requested reviewer's queue = %v; want R1 requested", renderQueue(items))
	}
}

func TestPendingReviewersSkipsPRAuthor(t *testing.T) {
	t.Parallel()
	rv := prStack().Facts.Stacks[0].Reviews[0]
	if got := pendingReviewers(rv, []string{qBot, qCarol}, nil, nil, qhandle); len(got) != 0 {
		t.Errorf("pendingReviewers = %v; want none: the only one requested wrote the PR", got)
	}
	if got := pendingReviewers(rv, []string{qBot}, nil, nil, qhandle); len(got) != 1 {
		t.Errorf("pendingReviewers without the PR author = %v; want carol", got)
	}
}

// prUsers lists accounts for the PR author lookup.
type prUsers struct {
	users.Store
	all []users.User
}

func (s prUsers) All(ctx context.Context) ([]users.User, error) { return s.all, nil }

func TestReadPRAuthors(t *testing.T) {
	t.Parallel()
	st := prStack()
	native := qreview("R2", "feat", 1, qBob)
	st.Facts.Stacks = append(st.Facts.Stacks, stackFacts{Branch: "feat", Reviews: []*store.Review{native}})
	p := reviewpolicy.NewPRAuthors(prUsers{all: []users.User{
		{ULID: qCarol, Handle: "carol", GitHubLogin: "CAROL-gh"},
		{ULID: qBob, Handle: "carol-gh"},
	}})
	got := readPRAuthors(t.Context(), p, st.Facts)
	if want := map[string][]string{"R1": {qCarol}}; !reflect.DeepEqual(got, want) {
		t.Errorf("readPRAuthors = %v; want %v", got, want)
	}
}

// An abandon moves the abandoned review's commits into the review above,
// and their pushers with them (reviewpolicy.PRAuthors.WithReviews): carol
// pushed into bob's R1, bob abandoned it into R2, so carol's LGTM on R2 does
// not count on the dashboard or the repo home, as it does not at the land
// gate.
func TestReadPRAuthorsFollowsAbsorbs(t *testing.T) {
	t.Parallel()
	rec := qrepo()
	rec.WriteCollabs = append(rec.WriteCollabs, qCarol)
	r1 := qreview("R1", "feat", 1, qBob, qps("R1", 1, store.PatchsetKindInitial, 3*time.Hour), qps("R1", 2, store.PatchsetKindForcePush, 2*time.Hour))
	r1.Patchsets[0].PushedByULID, r1.Patchsets[1].PushedByULID = qBob, qCarol
	r1.Status = store.StatusAbandoned
	absorb := qps("R2", 2, store.PatchsetKindForcePush, time.Hour)
	absorb.BranchPushID, absorb.PushedByULID = reviewpolicy.AbandonAbsorbPushIDPrefix+"R1", qBob
	r2 := qreview("R2", "feat", 1, qBob, qps("R2", 1, store.PatchsetKindInitial, 2*time.Hour), absorb)
	r2.Patchsets[0].PushedByULID = qBob
	st := qstate(rec, stackFacts{Branch: "feat", Reviews: []*store.Review{r2}})
	st.LGTM["R2"] = map[string]projection.LGTM{qCarol: qactive(2)}

	load := func(_ context.Context, id string) (*store.Review, error) {
		if id != "R1" {
			t.Fatalf("loaded %s; want R1", id)
		}
		return r1, nil
	}
	st.PRAuthors = readPRAuthors(t.Context(), reviewpolicy.NewPRAuthors(nil).WithReviews(load), st.Facts)
	if want := map[string][]string{"R2": {qBob, qCarol}}; !reflect.DeepEqual(st.PRAuthors, want) {
		t.Errorf("readPRAuthors = %v; want %v", st.PRAuthors, want)
	}
	alice := &users.User{ULID: qAlice, Handle: "alice"}
	if _, stacks := evaluateDashboardRepo(alice, st, qhandle, queueNow); len(stacks) != 1 || stacks[0].Approved != 0 {
		t.Errorf("stack = %+v; want R2 unapproved: carol's code is in it", stacks)
	}
	if status := factsApproval(rec, st.Facts, st.LGTM, nil, nil, nil, st.PRAuthors, nil, r2, nil, false); status.Approved() {
		t.Errorf("repo home approval = %+v; want R2 unapproved", status)
	}
}
