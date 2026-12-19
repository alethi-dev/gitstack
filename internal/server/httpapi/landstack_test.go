package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock/repolocktest"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func TestBuildLandPlanRejectsNonContiguous(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	must(t, newGitCmd(bare, "symbolic-ref", "HEAD", "refs/heads/main"))
	if err := writeBareBranch(bare, "main"); err != nil {
		t.Fatalf("seed main: %v", err)
	}
	// positions 1 and 3 (gap) on branch feat
	saveOpenReview(t, bare, "R1", "feat", 1)
	saveOpenReview(t, bare, "R3", "feat", 3)
	_, lerr := landing.BuildPlan(context.Background(), storetest.MustOpen(t, bare), bare, "tester/demo", "feat", "R3")
	if lerr == nil || lerr.Status != 409 || lerr.Code != "dependency_not_landed" {
		t.Fatalf("want 409 dependency_not_landed, got %+v", lerr)
	}
}

// TestBuildLandPlanBehindBasePlansEveryKind checks the M2 gate: a stack that
// is behind the base still plans whatever its land kind (plan.BehindBase is
// set and the conflict check is deferred to the build's replay).
func TestBuildLandPlanBehindBasePlansEveryKind(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{store.MergeKindSquash, store.MergeKindRebase} {
		t.Run(kind, func(t *testing.T) {
			_, srv := newTestServer(t)
			mustCreateRepo(t, srv, "tester", "demo")
			bare := registeredBare(t, srv, "tester", "demo")
			// main advances to a commit the review's tip does NOT descend from.
			base0 := commitFile(t, bare, "", "f.txt", "v0\n")
			mainTip := commitFile(t, bare, base0, "f.txt", "v1\n")
			mustUpdateRef(t, bare, "refs/heads/main", mainTip)
			// review adds g.txt off base0: behind the base, but conflict-free.
			sibling := commitFile(t, bare, base0, "g.txt", "x\n")
			r := openReviewWithPatchset("R1", "feat", 1, base0 /*base*/, sibling /*tip*/)
			r.DefaultMergeKind = kind
			_, serr := storetest.SaveReview(context.Background(), bare, r, "")
			must2(t, serr)
			seedLGTM(t, bare, "R1", "01HBBBBBBBBBBBBBBBBBBBBBBB")

			plan, lerr := landing.BuildPlan(context.Background(), storetest.MustOpen(t, bare), bare, "tester/demo", "feat", "R1")
			if lerr != nil {
				t.Fatalf("%s stack behind the base should plan, got %+v", kind, lerr)
			}
			if !plan.BehindBase {
				t.Fatalf("want plan.BehindBase=true for a %s stack behind the base", kind)
			}
		})
	}
}

func TestBuildLandPlanAcceptsValidSingleReview(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base0 := commitFile(t, bare, "", "f.txt", "v0\n")
	mainTip := commitFile(t, bare, base0, "f.txt", "v1\n")
	mustUpdateRef(t, bare, "refs/heads/main", mainTip)
	// review tip sits on top of mainTip; recorded base is an ancestor of mainTip.
	tip := commitFile(t, bare, mainTip, "h.txt", "y\n")
	r := openReviewWithPatchset("R1", "feat", 1, base0 /*base*/, tip /*tip*/)
	_, serr := storetest.SaveReview(context.Background(), bare, r, "")
	must2(t, serr)
	seedLGTM(t, bare, "R1", "01HBBBBBBBBBBBBBBBBBBBBBBB")
	plan, lerr := landing.BuildPlan(context.Background(), storetest.MustOpen(t, bare), bare, "tester/demo", "feat", "R1")
	if lerr != nil {
		t.Fatalf("want no error, got %+v", lerr)
	}
	if plan == nil || len(plan.Landing) != 1 || plan.Landing[0].ReviewID != "R1" {
		t.Fatalf("want plan landing [R1], got %+v", plan)
	}
	if plan.Versions["R1"] == "" {
		t.Fatalf("want blob SHA captured for R1, got empty")
	}
	if plan.BaseSnapshot != mainTip {
		t.Fatalf("want baseSnapshot %s, got %s", mainTip, plan.BaseSnapshot)
	}
}

func TestBuildLandPlanDefersLGTMPolicy(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base0 := commitFile(t, bare, "", "f.txt", "v0\n")
	mainTip := commitFile(t, bare, base0, "f.txt", "v1\n")
	mustUpdateRef(t, bare, "refs/heads/main", mainTip)
	tip := commitFile(t, bare, mainTip, "h.txt", "y\n")
	r := openReviewWithPatchset("R1", "feat", 1, base0 /*base*/, tip /*tip*/)
	_, serr := storetest.SaveReview(context.Background(), bare, r, "")
	must2(t, serr)
	// No seedLGTM: plan construction should still succeed; caller-aware LGTM
	// policy is enforced later by validateLandPolicy.
	plan, lerr := landing.BuildPlan(context.Background(), storetest.MustOpen(t, bare), bare, "tester/demo", "feat", "R1")
	if lerr != nil {
		t.Fatalf("buildLandPlan: %+v", lerr)
	}
	if len(plan.Landing) != 1 || plan.Landing[0].ReviewID != "R1" {
		t.Fatalf("landing plan = %+v, want R1", plan.Landing)
	}
}

func TestBuildLandedHistorySquashChain(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	// Two stacked reviews, squash kind; build tip trees via real commits.
	r1tip := commitFile(t, bare, base, "a.txt", "a\n")
	r2tip := commitFile(t, bare, r1tip, "b.txt", "b\n")
	plan := &landing.Plan{
		BaseSnapshot: base,
		Landing: []*store.Review{
			openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, r1tip),
			openReviewWithPatchsetTree(t, bare, "R2", "feat", 2, r1tip, r2tip),
		},
	}
	newMain, landed, err := landing.BuildLandedHistoryWithOptions(context.Background(), bare, plan, "squash", "", gitcmd.CommitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(landed) != 2 || newMain == "" || newMain == base {
		t.Fatalf("landed=%v newMain=%q", landed, newMain)
	}
	// newMain's tree must equal R2's tip tree (squash adopts tip tree).
	gotTree := mustRevParse(t, bare, newMain+"^{tree}")
	wantTree := mustRevParse(t, bare, r2tip+"^{tree}")
	if gotTree != wantTree {
		t.Fatalf("newMain tree %s != R2 tip tree %s", gotTree, wantTree)
	}
}

// --- test seeding helpers ---

// must2 drops the first return value and fatals on a non-nil error. Callers
// capture the (value, error) pair first, e.g.:
//
//	_, err := storetest.SaveReview(...)
//	must2(t, err)
func must2(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func mustUpdateRef(t *testing.T, bare, ref, sha string) {
	t.Helper()
	must(t, newGitCmd(bare, "update-ref", ref, sha))
}

// openReviewWithPatchset returns an open Review on branch at pos with one
// patchset pinned at (base, tip). AuthorULID is a fixed valid ULID distinct
// from the reviewer used in seedLGTM.
func openReviewWithPatchset(id, branch string, pos int, base, tip string) *store.Review {
	return &store.Review{
		ReviewID:         id,
		Repo:             "tester/demo",
		BranchName:       branch,
		BaseBranch:       "main",
		PositionInStack:  pos,
		AuthorULID:       "01HAAAAAAAAAAAAAAAAAAAAAAA",
		Title:            id,
		Status:           store.StatusOpen,
		CreatedAt:        "2026-05-27T00:00:00Z",
		DefaultMergeKind: store.MergeKindSquash,
		Patchsets: []store.Patchset{{
			Num:       1,
			Kind:      "initial",
			TipSHA:    tip,
			BaseSHA:   base,
			CreatedAt: "2026-05-27T00:00:00Z",
		}},
	}
}

// saveOpenReview persists a minimal open review at pos with one dummy patchset.
func saveOpenReview(t *testing.T, bare, id, branch string, pos int) {
	t.Helper()
	r := openReviewWithPatchset(id, branch, pos, "", fakeSHA(id))
	_, err := storetest.SaveReview(context.Background(), bare, r, "")
	must2(t, err)
}

// seedLGTM appends a real lgtm_given op authored by reviewerULID on that
// reviewer's own op log, through the review store, so
// projection.LGTMState returns an active LGTM. reviewerULID must be a
// valid Crockford ULID, as production's are.
func seedLGTM(t *testing.T, bare, reviewID, reviewerULID string) {
	t.Helper()
	seedLGTMAt(t, bare, reviewID, reviewerULID, 1)
}

// seedLGTMAt is seedLGTM on patchset of the review.
func seedLGTMAt(t *testing.T, bare, reviewID, reviewerULID string, patchset int) {
	t.Helper()
	at := time.Now().UTC()
	opID, err := ulid.New()
	if err != nil {
		t.Fatalf("new ulid: %v", err)
	}
	body, err := json.Marshal(map[string]any{
		"op":          "lgtm_given",
		"op_id":       opID,
		"author":      reviewerULID,
		"created_at":  at.Format(time.RFC3339),
		"client_kind": "user",
		"tool_name":   "test_seed_lgtm",
		"patchset":    patchset,
	})
	if err != nil {
		t.Fatalf("marshal lgtm op: %v", err)
	}
	ctx := context.Background()
	if err := store.Apply(ctx, storetest.MustOpen(t, bare), func(w store.Writer) error {
		return w.AppendOps(ctx, store.OpBundle{
			ReviewID: reviewID, AuthorULID: reviewerULID, Ops: []json.RawMessage{body},
			At: at, Message: "test_seed_lgtm: lgtm_given",
		})
	}); err != nil {
		t.Fatalf("seed lgtm append: %v", err)
	}
}

// mustRevParse resolves a git revision in bare and returns its SHA, fataling on error.
// gitBytes is `git --git-dir bare args...`'s stdout.
func gitBytes(ctx context.Context, bare string, args ...string) ([]byte, error) {
	return gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, args...).Output()
}

func mustRevParse(t *testing.T, bare, rev string) string {
	t.Helper()
	out, err := newGitCmd(bare, "rev-parse", rev).Output()
	if err != nil {
		t.Fatalf("rev-parse %s: %v", rev, err)
	}
	return strings.TrimSpace(string(out))
}

// openReviewWithPatchsetTree is like openReviewWithPatchset but also resolves
// TipTreeSHA = tip^{tree} from the bare repo and sets DefaultMergeKind=squash.
// tip must already exist as a commit in bare.
func openReviewWithPatchsetTree(t *testing.T, bare, id, branch string, pos int, base, tip string) *store.Review {
	t.Helper()
	r := openReviewWithPatchset(id, branch, pos, base, tip)
	r.DefaultMergeKind = store.MergeKindSquash
	r.Patchsets[0].TipTreeSHA = mustRevParse(t, bare, tip+"^{tree}")
	return r
}

func TestRestackUppersCleanAndConflictSuffix(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	// newMain edits m.txt; R3 (upper) also edits m.txt -> conflict; R4 above R3.
	newMain := commitFile(t, bare, base, "m.txt", "mainline\n")
	r3base := base
	r3tip := commitFile(t, bare, r3base, "m.txt", "review3\n") // conflicts with newMain
	r4tip := commitFile(t, bare, r3tip, "c.txt", "c\n")
	plan := &landing.Plan{
		BaseSnapshot: base,
		Uppers: []*store.Review{
			openReviewWithPatchsetTree(t, bare, "R3", "feat", 3, r3base, r3tip),
			openReviewWithPatchsetTree(t, bare, "R4", "feat", 4, r3tip, r4tip),
		},
	}
	restacked, flagged, err := landing.RestackUppersWithOptions(context.Background(), bare, plan, newMain, 2 /*k*/, gitcmd.CommitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(restacked) != 0 {
		t.Fatalf("expected no clean restacks, got %v", restacked)
	}
	if len(flagged) != 2 {
		t.Fatalf("expected R3 and R4 flagged, got %v", flagged)
	}
	if flagged[0].ReviewID != "R3" || flagged[0].NewPosition != 1 {
		t.Fatalf("R3 flag wrong: %+v", flagged[0])
	}
	if flagged[1].ReviewID != "R4" || flagged[1].NewPosition != 2 {
		t.Fatalf("R4 flag wrong: %+v", flagged[1])
	}
	// R3 conflicts immediately (first upper), so newBase is still newMain; the
	// whole flagged suffix shares that stable Onto base.
	if flagged[0].Onto != newMain || flagged[1].Onto != newMain {
		t.Fatalf("flagged suffix Onto should both be newMain %s, got %q and %q",
			newMain, flagged[0].Onto, flagged[1].Onto)
	}
}

func TestRestackUppersAllClean(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	// newMain only touches m.txt; uppers only touch different files -> no conflict.
	newMain := commitFile(t, bare, base, "m.txt", "mainline\n")
	r3base := base
	r3tip := commitFile(t, bare, r3base, "a.txt", "aaa\n")
	r4tip := commitFile(t, bare, r3tip, "b.txt", "bbb\n")
	plan := &landing.Plan{
		BaseSnapshot: base,
		Uppers: []*store.Review{
			openReviewWithPatchsetTree(t, bare, "R3", "feat", 3, r3base, r3tip),
			openReviewWithPatchsetTree(t, bare, "R4", "feat", 4, r3tip, r4tip),
		},
	}
	restacked, flagged, err := landing.RestackUppersWithOptions(context.Background(), bare, plan, newMain, 2 /*k*/, gitcmd.CommitOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(flagged) != 0 {
		t.Fatalf("expected no flagged uppers, got %v", flagged)
	}
	if len(restacked) != 2 {
		t.Fatalf("expected 2 restacked, got %v", restacked)
	}
	// Positions decremented by k=2.
	if restacked[0].ReviewID != "R3" || restacked[0].NewPosition != 1 {
		t.Fatalf("R3 restack wrong: %+v", restacked[0])
	}
	if restacked[1].ReviewID != "R4" || restacked[1].NewPosition != 2 {
		t.Fatalf("R4 restack wrong: %+v", restacked[1])
	}
	// NewTip must be set for each.
	if restacked[0].NewTip == "" {
		t.Fatalf("R3 NewTip empty")
	}
	if restacked[1].NewTip == "" {
		t.Fatalf("R4 NewTip empty")
	}
	// NewPatchsetNum = old Num + 1 = 1+1 = 2.
	if restacked[0].NewPatchsetNum != 2 {
		t.Fatalf("R3 NewPatchsetNum want 2 got %d", restacked[0].NewPatchsetNum)
	}
	if restacked[1].NewPatchsetNum != 2 {
		t.Fatalf("R4 NewPatchsetNum want 2 got %d", restacked[1].NewPatchsetNum)
	}
	// Clean chain: R4's NewTip should be reachable, not R3's.
	if restacked[1].NewTip == r4tip {
		t.Fatalf("R4 NewTip should be a NEW commit (rebased), not the original %s", r4tip)
	}
	// M3: tree/commit fields populated on the restackRec.
	if restacked[0].NewTipTree == "" || restacked[1].NewTipTree == "" {
		t.Fatalf("NewTipTree must be set: %+v %+v", restacked[0], restacked[1])
	}
	if restacked[0].BaseTree == "" || restacked[1].BaseTree == "" {
		t.Fatalf("BaseTree must be set: %+v %+v", restacked[0], restacked[1])
	}
	if len(restacked[0].CommitSHAs) == 0 || len(restacked[1].CommitSHAs) == 0 {
		t.Fatalf("CommitSHAs must be non-empty: %+v %+v", restacked[0], restacked[1])
	}

	// Round-trip through a journal + applyJournal: the appended patchset must
	// carry TipTreeSHA and CommitSHAs.
	_, e3 := storetest.SaveReview(context.Background(),
		bare, openReviewWithPatchsetTree(t, bare, "R3", "feat", 3, r3base, r3tip), "")
	must2(t, e3)
	_, e4 := storetest.SaveReview(context.Background(),
		bare, openReviewWithPatchsetTree(t, bare, "R4", "feat", 4, r3tip, r4tip), "")
	must2(t, e4)
	rplan := &landing.Plan{BaseSnapshot: base, Versions: map[string]string{}}
	j := landing.BuildJournal("01HJOURNAL000000000000000R", rplan, newMain, nil, restacked, nil)
	must2(t, landing.ApplyJournal(context.Background(), storetest.MustOpen(t, bare), bare, j, nil))
	rec, _, err := storetest.LoadReview(context.Background(), bare, "R3")
	if err != nil {
		t.Fatal(err)
	}
	last := rec.Patchsets[len(rec.Patchsets)-1]
	if last.TipTreeSHA == "" {
		t.Fatalf("restacked patchset TipTreeSHA empty: %+v", last)
	}
	if len(last.CommitSHAs) == 0 {
		t.Fatalf("restacked patchset CommitSHAs empty: %+v", last)
	}
}

// hasLandJournal reports whether the repo at bare has a pending land
// journal ("" for any) or the one named id.
func hasLandJournal(t *testing.T, bare, id string) bool {
	t.Helper()
	ids, err := storetest.LandJournals(context.Background(), bare)
	if err != nil {
		t.Fatalf("land journals: %v", err)
	}
	return (id == "" && len(ids) > 0) || slices.Contains(ids, id)
}

func TestCommitLandMovesMainAndMarksLanded(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	r1 := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, commitFile(t, bare, base, "a.txt", "a\n"))
	_, serr := storetest.SaveReview(context.Background(), bare, r1, "")
	must2(t, serr)
	_, blob, _ := storetest.LoadReview(context.Background(), bare, "R1")
	plan := &landing.Plan{BaseSnapshot: base, Landing: []*store.Review{r1},
		Versions: map[string]string{"R1": blob}}
	newMain, landed, err := landing.BuildLandedHistoryWithOptions(context.Background(), bare, plan, "squash", "", gitcmd.CommitOptions{})
	must2(t, err)
	if err := landing.CommitLand(context.Background(), storetest.MustOpen(t, bare), bare, plan, newMain, landed, nil, nil); err != nil {
		t.Fatal(err)
	}
	got := mustRevParse(t, bare, "refs/heads/main")
	if got != newMain {
		t.Fatalf("main=%s want %s", got, newMain)
	}
	rec, _, _ := storetest.LoadReview(context.Background(), bare, "R1")
	if rec.Status != store.StatusLanded || rec.LandedCommitSHA != newMain {
		t.Fatalf("R1 not landed: %+v", rec)
	}
	// journal cleaned up
	if hasLandJournal(t, bare, "") {
		t.Fatal("journal ref not deleted")
	}
}

func TestReconcilePendingHealsAndIsIdempotent(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	r1 := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, commitFile(t, bare, base, "a.txt", "a\n"))
	_, serr := storetest.SaveReview(context.Background(), bare, r1, "")
	must2(t, serr)
	_, blob, _ := storetest.LoadReview(context.Background(), bare, "R1")
	plan := &landing.Plan{BaseSnapshot: base, Landing: []*store.Review{r1}, Versions: map[string]string{"R1": blob},
		LandedBy: "01HBBBBBBBBBBBBBBBBBBBBBBB"}
	newMain, landed, lerr := landing.BuildLandedHistoryWithOptions(context.Background(), bare, plan, "squash", "", gitcmd.CommitOptions{})
	must2(t, lerr)

	// Simulate crash: write journal + move main, but DON'T apply records.
	jULID, uerr := ulid.New()
	must2(t, uerr)
	j := landing.BuildJournal(jULID, plan, newMain, landed, nil, nil)
	must2(t, landing.WriteJournal(context.Background(), storetest.MustOpen(t, bare), j))
	must2(t, landing.UpdateRefCAS(context.Background(), bare, "refs/heads/main", newMain, base))

	// R1 still open (records not applied).
	rec, _, _ := storetest.LoadReview(context.Background(), bare, "R1")
	if rec.Status != store.StatusOpen {
		t.Fatal("precondition: R1 should be open before reconcile")
	}
	must2(t, landing.ReconcilePending(context.Background(), storetest.MustOpen(t, bare), bare))
	rec2, _, _ := storetest.LoadReview(context.Background(), bare, "R1")
	if rec2.Status != store.StatusLanded {
		t.Fatalf("reconcile did not land R1: %s", rec2.Status)
	}
	// The recovered apply records the same lander and land id the live
	// apply would have: both travel in the journal.
	if rec2.LandedByULID != plan.LandedBy || rec2.LandID != jULID {
		t.Fatalf("reconcile recorded landed_by=%q land_id=%q, want %q/%q",
			rec2.LandedByULID, rec2.LandID, plan.LandedBy, jULID)
	}
	// Idempotent: run again, no change/no error.
	must2(t, landing.ReconcilePending(context.Background(), storetest.MustOpen(t, bare), bare))
	rec3, _, _ := storetest.LoadReview(context.Background(), bare, "R1")
	if rec3.Status != store.StatusLanded {
		t.Fatal("second reconcile changed state")
	}
	if hasLandJournal(t, bare, "") {
		t.Fatal("journal not deleted after reconcile")
	}
}

// TestReviewsGetReconcileWaitsForLiveLand: a land writes its journal before it
// moves the base branch, all under the repo lock. A review GET that reconciles
// pending journals must not do so while that lock is held, or it discards the
// live land's journal (main still at the base snapshot) or applies it twice.
// With no journal, the GET must not wait on the lock at all.
func TestReviewsGetReconcileWaitsForLiveLand(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	r1 := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, commitFile(t, bare, base, "a.txt", "a\n"))
	_, serr := storetest.SaveReview(context.Background(), bare, r1, "")
	must2(t, serr)
	url := ts.URL + "/api/v1/repos/tester/demo/reviews/R1"

	// No journal: the read does not queue behind a writer.
	unlock := repolocktest.HoldWrite(bare)
	res := authedGet(t, url)
	_ = res.Body.Close()
	unlock()
	if res.StatusCode != 200 {
		t.Fatalf("GET without a journal: status %d", res.StatusCode)
	}

	// A live land: journal written, base not moved yet, lock held.
	_, blob, _ := storetest.LoadReview(context.Background(), bare, "R1")
	plan := &landing.Plan{BaseSnapshot: base, Landing: []*store.Review{r1}, Versions: map[string]string{"R1": blob}}
	newMain, landed, lerr := landing.BuildLandedHistoryWithOptions(context.Background(), bare, plan, "squash", "", gitcmd.CommitOptions{})
	must2(t, lerr)
	jULID, uerr := ulid.New()
	must2(t, uerr)
	j := landing.BuildJournal(jULID, plan, newMain, landed, nil, nil)
	unlock = repolocktest.HoldWrite(bare)
	must2(t, landing.WriteJournal(context.Background(), storetest.MustOpen(t, bare), j))
	done := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest("GET", url, nil)
		req.Header.Set("Authorization", "Bearer test-token")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- 0
			return
		}
		_ = res.Body.Close()
		done <- res.StatusCode
	}()
	select {
	case code := <-done:
		unlock()
		t.Fatalf("GET finished with status %d while a live land held the repo lock", code)
	case <-time.After(300 * time.Millisecond):
	}
	if !hasLandJournal(t, bare, j.ULID) {
		unlock()
		t.Fatal("GET discarded the live land's journal")
	}
	unlock()
	select {
	case code := <-done:
		if code != 200 {
			t.Fatalf("GET after the land released the lock: status %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("GET did not finish after the repo lock was released")
	}
}

func TestCommitLandAbortsWhenMainMoved(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	r1 := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, commitFile(t, bare, base, "a.txt", "a\n"))
	_, serr := storetest.SaveReview(context.Background(), bare, r1, "")
	must2(t, serr)
	_, blob, _ := storetest.LoadReview(context.Background(), bare, "R1")
	plan := &landing.Plan{BaseSnapshot: base, Landing: []*store.Review{r1}, Versions: map[string]string{"R1": blob}}
	newMain, landed, _ := landing.BuildLandedHistoryWithOptions(context.Background(), bare, plan, "squash", "", gitcmd.CommitOptions{})
	// Someone else moves main after the snapshot.
	moved := commitFile(t, bare, base, "z.txt", "z\n")
	mustUpdateRef(t, bare, "refs/heads/main", moved)
	err := landing.CommitLand(context.Background(), storetest.MustOpen(t, bare), bare, plan, newMain, landed, nil, nil)
	if err == nil {
		t.Fatal("expected abort when main moved")
	}
	if got := mustRevParse(t, bare, "refs/heads/main"); got != moved {
		t.Fatalf("main changed despite abort: %s", got)
	}
	rec, _, _ := storetest.LoadReview(context.Background(), bare, "R1")
	if rec.Status != store.StatusOpen {
		t.Fatalf("R1 should still be open, got %s", rec.Status)
	}
	if hasLandJournal(t, bare, "") {
		t.Fatal("journal ref not cleaned on abort")
	}
}

// seedLandableStack builds n stacked, LGTM'd, contiguous open reviews R1..Rn on
// branch "feat" rooted at base. Each review edits a distinct file so the slices
// are conflict-free. main must already point at base.
func seedLandableStack(t *testing.T, bare, base string, n int) {
	t.Helper()
	parent := base
	for i := 1; i <= n; i++ {
		id := "R" + strconv.Itoa(i)
		tip := commitFile(t, bare, parent, "f"+strconv.Itoa(i)+".txt", "v"+strconv.Itoa(i)+"\n")
		psBase := base
		if i > 1 {
			psBase = parent
		}
		r := openReviewWithPatchsetTree(t, bare, id, "feat", i, psBase, tip)
		_, err := storetest.SaveReview(context.Background(), bare, r, "")
		must2(t, err)
		seedLGTM(t, bare, id, "01HBBBBBBBBBBBBBBBBBBBBBBB")
		parent = tip
	}
}

// --- Task 13: end-to-end integration tests ---

// errCode decodes the {"error":{"code":...}} envelope from a land response body.
func errCode(t *testing.T, res *http.Response) string {
	t.Helper()
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.NewDecoder(res.Body).Decode(&env); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	return env.Error.Code
}

// assertLandInvariant lists every review and asserts (a) no review is both
// landed and present among the open-stack positions, and (b) refs/heads/main
// resolves. The open-stack positions are taken from the still-open reviews;
// a landed review must never appear in that set.
func assertLandInvariant(t *testing.T, bare string) {
	t.Helper()
	all, err := storetest.ListReviews(context.Background(), bare, store.Filter{})
	if err != nil {
		t.Fatalf("list reviews for invariant: %v", err)
	}
	openPos := map[int]string{} // position -> open review id
	for _, r := range all {
		if r.Status == store.StatusOpen {
			if prev, dup := openPos[r.PositionInStack]; dup {
				t.Fatalf("invariant: two open reviews at position %d (%s and %s)",
					r.PositionInStack, prev, r.ReviewID)
			}
			openPos[r.PositionInStack] = r.ReviewID
		}
	}
	for _, r := range all {
		if r.Status == store.StatusLanded {
			if id, ok := openPos[r.PositionInStack]; ok && id == r.ReviewID {
				t.Fatalf("invariant: %s is landed but also occupies open position %d",
					r.ReviewID, r.PositionInStack)
			}
		}
	}
	if _, err := newGitCmd(bare, "rev-parse", "refs/heads/main").Output(); err != nil {
		t.Fatalf("invariant: refs/heads/main does not resolve: %v", err)
	}
}

// TestLandMidStackRestacksAndRenumbers lands R3 of a 5-deep conflict-free stack
// and asserts R1..R3 land, R4/R5 stay open, are renumbered to 1/2, and the new
// bottom (R4) carries the empty-base sentinel. main advances by 3 commits.
func TestLandMidStackRestacksAndRenumbers(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	mustAddRepoWriter(t, srv, "tester", "demo", "01HBBBBBBBBBBBBBBBBBBBBBBB")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	seedLandableStack(t, bare, base, 5) // R1..R5, distinct files, conflict-free

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R3/land", `{}`)
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status %d: %s", res.StatusCode, errCode(t, res))
	}

	// R1,R2,R3 landed.
	for _, id := range []string{"R1", "R2", "R3"} {
		rec, _, err := storetest.LoadReview(context.Background(), bare, id)
		must2(t, err)
		if rec.Status != store.StatusLanded {
			t.Fatalf("%s not landed: %s", id, rec.Status)
		}
	}
	// R4 open, renumbered to position 1, new bottom -> empty-base sentinel.
	r4, _, err := storetest.LoadReview(context.Background(), bare, "R4")
	must2(t, err)
	if r4.Status != store.StatusOpen || r4.PositionInStack != 1 {
		t.Fatalf("R4 expected open@1, got %s@%d", r4.Status, r4.PositionInStack)
	}
	if last := r4.Patchsets[len(r4.Patchsets)-1]; last.BaseSHA != "" {
		t.Fatalf("new bottom R4 must have empty-base sentinel, got %q", last.BaseSHA)
	}
	// R5 open, renumbered to position 2.
	r5, _, err := storetest.LoadReview(context.Background(), bare, "R5")
	must2(t, err)
	if r5.Status != store.StatusOpen || r5.PositionInStack != 2 {
		t.Fatalf("R5 expected open@2, got %s@%d", r5.Status, r5.PositionInStack)
	}
	// main advanced by exactly 3 landed commits beyond base.
	newMain := mustRevParse(t, bare, "refs/heads/main")
	if newMain == base {
		t.Fatal("main did not advance")
	}
	count, err := newGitCmd(bare, "rev-list", "--count", base+"..refs/heads/main").Output()
	must2(t, err)
	if got := strings.TrimSpace(string(count)); got != "3" {
		t.Fatalf("main advanced %s commits, want 3", got)
	}
	assertLandInvariant(t, bare)
}

// seedConflictingUpper seeds an M2-valid landing review R1 and an upper R2 whose
// slice conflicts when restacked onto landed R1. R1 edits shared.txt; R2's tip
// is a sibling line that edits shared.txt from the same base content, so after
// R1 squash-lands (newMain's tree == R1 tip tree, shared=R1), replaying R2's
// slice commit (orig->R2) onto newMain (shared=R1) conflicts on shared.txt.
// main must already point at base.
func seedConflictingUpper(t *testing.T, bare, base string) {
	t.Helper()
	// R1: edits shared.txt to R1 on top of base; lands squash.
	r1tip := commitFile(t, bare, base, "shared.txt", "R1\n")
	r1 := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, r1tip)
	_, e1 := storetest.SaveReview(context.Background(), bare, r1, "")
	must2(t, e1)
	seedLGTM(t, bare, "R1", "01HBBBBBBBBBBBBBBBBBBBBBBB")

	// R2: a sibling commit off base editing shared.txt differently; recorded
	// base is R1's tip (its stack parent). Its slice (R1tip..R2tip) excludes
	// R1's commit, so it carries shared.txt orig->R2 and conflicts with landed R1.
	r2tip := commitFile(t, bare, base, "shared.txt", "R2\n")
	r2 := openReviewWithPatchsetTree(t, bare, "R2", "feat", 2, r1tip, r2tip)
	_, e2 := storetest.SaveReview(context.Background(), bare, r2, "")
	must2(t, e2)
	seedLGTM(t, bare, "R2", "01HBBBBBBBBBBBBBBBBBBBBBBB")
}

// TestLandWithUpperConflictFlagsButLands lands R1; R2 above it conflicts on
// restack and is flagged needs_rebase at position 1 with recorded conflict files,
// while R1 still lands successfully.
func TestLandWithUpperConflictFlagsButLands(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	mustAddRepoWriter(t, srv, "tester", "demo", "01HBBBBBBBBBBBBBBBBBBBBBBB")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	seedConflictingUpper(t, bare, base)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/land", `{}`)
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status %d: %s", res.StatusCode, errCode(t, res))
	}
	r1, _, err := storetest.LoadReview(context.Background(), bare, "R1")
	must2(t, err)
	if r1.Status != store.StatusLanded {
		t.Fatalf("R1 should have landed, got %s", r1.Status)
	}
	r2, _, err := storetest.LoadReview(context.Background(), bare, "R2")
	must2(t, err)
	if !r2.NeedsRebase || r2.PositionInStack != 1 {
		t.Fatalf("R2 should be flagged@1, got needs_rebase=%v pos=%d", r2.NeedsRebase, r2.PositionInStack)
	}
	if len(r2.RebaseConflictFiles) == 0 {
		t.Fatal("R2 should record conflict files")
	}
	assertLandInvariant(t, bare)
}

// TestLandAbortsOnConcurrentReviewMutation exercises the record-CAS abort path
// directly. It builds a plan + landed history, then mutates R1 AFTER the
// snapshot, then calls commitLand. commitLand moves main first (the
// linearization point) and then applies records via SaveReview CAS against the
// plan's blob snapshot; the concurrent mutation invalidated that snapshot, so
// the per-review CAS aborts and commitLand surfaces an error. This unit-level
// test deliberately bypasses the handler's repolock (which would prevent the
// race entirely in production) to exercise the CAS path; reconcile-on-read would
// later heal main+records to landed.
func TestLandAbortsOnConcurrentReviewMutation(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	r1 := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, commitFile(t, bare, base, "a.txt", "a\n"))
	_, serr := storetest.SaveReview(context.Background(), bare, r1, "")
	must2(t, serr)
	seedLGTM(t, bare, "R1", "01HBBBBBBBBBBBBBBBBBBBBBBB")

	plan, lerr := landing.BuildPlan(context.Background(), storetest.MustOpen(t, bare), bare, "tester/demo", "feat", "R1")
	if lerr != nil {
		t.Fatalf("buildLandPlan: %+v", lerr)
	}
	newMain, landed, berr := landing.BuildLandedHistoryWithOptions(context.Background(), bare, plan, "squash", "", gitcmd.CommitOptions{})
	must2(t, berr)

	// Simulate a concurrent push mutating R1 AFTER the snapshot.
	must2(t, storetest.Mutate(context.Background(), bare, "R1", func(rv *store.Review) error {
		rv.Title = "changed concurrently"
		return nil
	}))

	err := landing.CommitLand(context.Background(), storetest.MustOpen(t, bare), bare, plan, newMain, landed, nil, nil)
	if err == nil {
		t.Fatal("expected CAS-abort due to concurrent R1 mutation")
	}
}

// TestLandFromBehindSquashSucceeds lands a squash review whose base moved past
// where the slice was built: main advanced with a non-conflicting change. The
// slice replays cleanly onto the moved base, so the land succeeds with no manual
// rebase — the new base tip carries both main's newer commit and the review's
// change (proving the tip tree was not adopted wholesale).
func TestLandFromBehindSquashSucceeds(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base0 := commitFile(t, bare, "", "f.txt", "v0\n")
	mainTip := commitFile(t, bare, base0, "f.txt", "v1\n")
	mustUpdateRef(t, bare, "refs/heads/main", mainTip)
	// Review adds g.txt off base0 — descends from base0, not mainTip, and does
	// not touch f.txt, so it replays onto mainTip without conflict.
	sibling := commitFile(t, bare, base0, "g.txt", "x\n")
	r := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base0, sibling)
	_, serr := storetest.SaveReview(context.Background(), bare, r, "")
	must2(t, serr)
	seedLGTM(t, bare, "R1", "01HBBBBBBBBBBBBBBBBBBBBBBB")

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/land", `{}`)
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status %d, want 200", res.StatusCode)
	}
	newMain := mustRevParse(t, bare, "refs/heads/main")
	if newMain == mainTip {
		t.Fatalf("main did not advance")
	}
	// Land-from-behind carries the base's newer commit: mainTip is the parent,
	// and the landed tree holds both f.txt=v1 (from main) and g.txt (the review).
	if parent := mustRevParse(t, bare, newMain+"^"); parent != mainTip {
		t.Fatalf("new main parent %s, want mainTip %s", parent, mainTip)
	}
	assertCommittedBlob(t, bare, newMain, "f.txt", "v1\n")
	assertCommittedBlob(t, bare, newMain, "g.txt", "x\n")
	assertLandInvariant(t, bare)
}

// TestLandFromBehindConflictRejected keeps the behind_base gate for the case it
// still matters: main advanced with a change that textually conflicts with the
// squash slice, so the replay cannot apply cleanly and the author must rebase.
// The refusal flags the review needs_rebase onto main's tip, so the next land
// (an automerge's every 30 s) is refused on the flag without rebuilding.
func TestLandFromBehindConflictRejected(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base0 := commitFile(t, bare, "", "f.txt", "v0\n")
	mainTip := commitFile(t, bare, base0, "f.txt", "MAIN\n")
	mustUpdateRef(t, bare, "refs/heads/main", mainTip)
	// Review edits f.txt off base0 differently — conflicts with main's edit.
	sibling := commitFile(t, bare, base0, "f.txt", "SIDE\n")
	r := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base0, sibling)
	_, serr := storetest.SaveReview(context.Background(), bare, r, "")
	must2(t, serr)
	seedLGTM(t, bare, "R1", "01HBBBBBBBBBBBBBBBBBBBBBBB")

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/land", `{}`)
	defer res.Body.Close()
	if res.StatusCode != 409 {
		t.Fatalf("status %d, want 409", res.StatusCode)
	}
	if code := errCode(t, res); code != "behind_base" {
		t.Fatalf("want code behind_base, got %q", code)
	}
	if got := mustRevParse(t, bare, "refs/heads/main"); got != mainTip {
		t.Fatalf("main changed despite behind_base: %s != %s", got, mainTip)
	}
	r1, _, err := storetest.LoadReview(context.Background(), bare, "R1")
	must2(t, err)
	if !r1.NeedsRebase || r1.RebaseOntoSHA != mainTip || len(r1.RebaseConflictFiles) != 1 || r1.RebaseConflictFiles[0] != "f.txt" {
		t.Fatalf("R1 flag = needs_rebase %v onto %s files %v; want true onto %s [f.txt]",
			r1.NeedsRebase, r1.RebaseOntoSHA, r1.RebaseConflictFiles, mainTip)
	}
	again := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/land", `{}`)
	defer again.Body.Close()
	if code := errCode(t, again); again.StatusCode != 409 || code != "needs_rebase" {
		t.Fatalf("second land = %d %s, want 409 needs_rebase", again.StatusCode, code)
	}
	assertLandInvariant(t, bare)
}

// assertCommittedBlob asserts the tree of commit holds path with exactly want.
func assertCommittedBlob(t *testing.T, bare, commit, path, want string) {
	t.Helper()
	out, err := newGitCmd(bare, "cat-file", "-p", commit+":"+path).Output()
	if err != nil {
		t.Fatalf("cat-file %s:%s: %v", commit, path, err)
	}
	if string(out) != want {
		t.Fatalf("%s:%s = %q, want %q", commit, path, string(out), want)
	}
}

// TestLandFromBehindMultiReviewStack lands a whole 2-review squash stack that is
// behind the base: main advanced after the stack was built, so both reviews must
// be replayed onto the moved base. It proves the multi-review path threads the
// running base correctly — R1 squashes onto the moved main, R2 squashes onto R1's
// landed commit — and that main's newer commit survives in the final tree rather
// than being reverted by a wholesale tip-tree adoption.
func TestLandFromBehindMultiReviewStack(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base0 := commitFile(t, bare, "", "f.txt", "v0\n")
	mainTip := commitFile(t, bare, base0, "f.txt", "v1\n")
	mustUpdateRef(t, bare, "refs/heads/main", mainTip)
	// A 2-review stack built on base0 (behind mainTip), touching distinct files so
	// the replay is conflict-free: R1 adds a.txt, R2 adds b.txt on top of R1.
	r1tip := commitFile(t, bare, base0, "a.txt", "a\n")
	r2tip := commitFile(t, bare, r1tip, "b.txt", "b\n")
	r1 := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base0, r1tip)
	r2 := openReviewWithPatchsetTree(t, bare, "R2", "feat", 2, r1tip, r2tip)
	_, e1 := storetest.SaveReview(context.Background(), bare, r1, "")
	must2(t, e1)
	_, e2 := storetest.SaveReview(context.Background(), bare, r2, "")
	must2(t, e2)
	seedLGTM(t, bare, "R1", "01HBBBBBBBBBBBBBBBBBBBBBBB")
	seedLGTM(t, bare, "R2", "01HBBBBBBBBBBBBBBBBBBBBBBB")

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/land_stack", `{"branch":"feat"}`)
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status %d, want 200", res.StatusCode)
	}
	// Chain: mainTip <- R1landed <- R2landed, each squash replayed onto the moved base.
	r2landed := mustRevParse(t, bare, "refs/heads/main")
	r1landed := mustRevParse(t, bare, r2landed+"^")
	if p := mustRevParse(t, bare, r1landed+"^"); p != mainTip {
		t.Fatalf("R1 landed parent %s, want mainTip %s", p, mainTip)
	}
	// The final tree carries main's newer commit (f.txt=v1, not reverted) plus both
	// reviews' changes.
	assertCommittedBlob(t, bare, r2landed, "f.txt", "v1\n")
	assertCommittedBlob(t, bare, r2landed, "a.txt", "a\n")
	assertCommittedBlob(t, bare, r2landed, "b.txt", "b\n")
	// Both reviews landed; none remain open.
	assertLandInvariant(t, bare)
	all, err := storetest.ListReviews(context.Background(), bare, store.Filter{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, r := range all {
		if r.Status != store.StatusLanded {
			t.Fatalf("%s status %s, want landed", r.ReviewID, r.Status)
		}
	}
}

// TestLandRebaseFromBehindConflictRejected lands a rebase review whose slice
// conflicts with a change main took after the stack was built: the replay
// cannot apply, so the land is refused behind_base naming the file, the same
// refusal a squash replay gives, and main is unchanged.
func TestLandRebaseFromBehindConflictRejected(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "shared.txt", "orig\n")
	mainTip := commitFile(t, bare, base, "shared.txt", "MAIN\n")
	mustUpdateRef(t, bare, "refs/heads/main", mainTip)
	sideTip := commitFile(t, bare, base, "shared.txt", "SIDE\n")
	r := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, sideTip)
	r.DefaultMergeKind = store.MergeKindRebase
	_, serr := storetest.SaveReview(context.Background(), bare, r, "")
	must2(t, serr)
	seedLGTM(t, bare, "R1", "01HBBBBBBBBBBBBBBBBBBBBBBB")

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/land", `{"merge_kind":"rebase"}`)
	defer res.Body.Close()
	if res.StatusCode != 409 {
		t.Fatalf("status %d, want 409", res.StatusCode)
	}
	var body struct {
		Error struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != "behind_base" {
		t.Fatalf("want code behind_base, got %q", body.Error.Code)
	}
	if files, _ := body.Error.Details["conflicting_files"].([]any); len(files) != 1 || files[0] != "shared.txt" {
		t.Errorf("conflicting_files = %v; want [shared.txt]", body.Error.Details["conflicting_files"])
	}
	if got := mustRevParse(t, bare, "refs/heads/main"); got != mainTip {
		t.Fatalf("main changed despite conflict abort: %s != %s", got, mainTip)
	}
	assertLandInvariant(t, bare)
}

// TestLandFromBehindRebaseStack lands a two-review rebase stack that is
// behind the base: each review's commits are replayed on top of the moved
// main in order, as they are (no squash, no merge commit), and main's newer
// commit survives.
func TestLandFromBehindRebaseStack(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base0 := commitFile(t, bare, "", "f.txt", "v0\n")
	mainTip := commitFile(t, bare, base0, "f.txt", "v1\n")
	mustUpdateRef(t, bare, "refs/heads/main", mainTip)
	a1 := commitFile(t, bare, base0, "a.txt", "a1\n")
	a2 := commitFile(t, bare, a1, "a.txt", "a2\n")
	b1 := commitFile(t, bare, a2, "b.txt", "b\n")
	r1 := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base0, a2)
	r1.DefaultMergeKind = store.MergeKindRebase
	r2 := openReviewWithPatchsetTree(t, bare, "R2", "feat", 2, a2, b1)
	r2.DefaultMergeKind = store.MergeKindRebase
	for _, r := range []*store.Review{r1, r2} {
		_, err := storetest.SaveReview(context.Background(), bare, r, "")
		must2(t, err)
		seedLGTM(t, bare, r.ReviewID, "01HBBBBBBBBBBBBBBBBBBBBBBB")
	}

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/land_stack", `{"branch":"feat"}`)
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status %d, want 200", res.StatusCode)
	}
	newMain := mustRevParse(t, bare, "refs/heads/main")
	out, err := newGitCmd(bare, "rev-list", "--parents", "--reverse", mainTip+".."+newMain).Output()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 3 {
		t.Fatalf("landed %d commits, want the review's 3:\n%s", len(lines), out)
	}
	for _, l := range lines {
		if len(strings.Fields(l)) != 2 {
			t.Errorf("commit %s has more than one parent; history must stay linear", l)
		}
	}
	if p := strings.Fields(lines[0])[1]; p != mainTip {
		t.Errorf("first landed commit's parent %s; want the moved main %s", p, mainTip)
	}
	assertCommittedBlob(t, bare, newMain, "f.txt", "v1\n")
	assertCommittedBlob(t, bare, newMain, "a.txt", "a2\n")
	assertCommittedBlob(t, bare, newMain, "b.txt", "b\n")
	// Each review records the base its commits went onto: the moved main
	// for R1, and R1's top for R2, so either can be reverted as a range.
	wantBase := mainTip
	for _, id := range []string{"R1", "R2"} {
		rec, _, err := storetest.LoadReview(context.Background(), bare, id)
		if err != nil {
			t.Fatal(err)
		}
		if rec.Status != store.StatusLanded || rec.LandedMergeKind != store.MergeKindRebase {
			t.Errorf("%s is %s/%s; want landed/rebase", id, rec.Status, rec.LandedMergeKind)
		}
		if rec.LandedBaseSHA != wantBase {
			t.Errorf("%s landed_base_sha = %s; want %s", id, rec.LandedBaseSHA, wantBase)
		}
		wantBase = rec.LandedCommitSHA
	}
	if wantBase != newMain {
		t.Errorf("R2 landed at %s; want main's tip %s", wantBase, newMain)
	}
	assertLandInvariant(t, bare)
}
