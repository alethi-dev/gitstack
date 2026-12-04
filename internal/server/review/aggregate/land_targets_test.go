package aggregate

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// A three-review stack with LGTMs on the bottom two: landing the whole stack
// from the top is blocked, but each lower prefix is landable, and the land
// targets say so, top first. Every review's page lists the whole stack.
func TestLandTargetsListEachLowerPrefix(t *testing.T) {
	repos := &stubRepos{rec: &registry.Repo{
		ID:        repotest.ID("tester", "demo"),
		Namespace: "tester", Name: "demo", OwnerULID: "U_OWNER",
		Visibility:   registry.VisibilityPrivate,
		WriteCollabs: []string{"U_AUTHOR", "U_REVIEWER"},
	}}
	deps := requireOneLGTM(Deps{Repos: repos, RepoRoot: emptyRoot(t), repo: repos.rec})
	review := func(id string, pos int) *store.Review {
		return &store.Review{
			ReviewID: id, Title: "title " + id, Repo: "tester/demo", BranchName: "feat",
			Status: store.StatusOpen, PositionInStack: pos, AuthorULID: "U_AUTHOR",
			Patchsets: []store.Patchset{{Num: 1, TipSHA: "old" + id}, {Num: 2, TipSHA: "tip" + id}},
		}
	}
	r1, r2, r3 := review("R1", 1), review("R2", 2), review("R3", 3)
	lgtm := map[string]projection.LGTM{"U_REVIEWER": {Reviewer: "U_REVIEWER", Status: "active"}}
	stackLGTMs := map[string]map[string]projection.LGTM{"R1": lgtm, "R2": lgtm, "R3": {}}

	caps := computeCapabilities(context.Background(), deps, r3, nil, nil, stackLGTMs["R3"], nil,
		[]*store.Review{r1, r2, r3}, CallerUser{ULID: "U_AUTHOR"}, stackLGTMs)
	if caps.CanLand {
		t.Fatal("the top review has no LGTM; CanLand should be false")
	}
	if len(caps.LandTargets) != 3 {
		t.Fatalf("LandTargets = %+v; want 3 targets", caps.LandTargets)
	}
	want := []struct {
		id      string
		count   int
		canLand bool
		blocked string
	}{{"R3", 3, false, "no_lgtm"}, {"R2", 2, true, ""}, {"R1", 1, true, ""}}
	for i, w := range want {
		got := caps.LandTargets[i]
		blocked := ""
		if got.LandBlockedBy != nil {
			blocked = *got.LandBlockedBy
		}
		if got.ReviewID != w.id || got.ReviewCount != w.count || got.CanLand != w.canLand || blocked != w.blocked {
			t.Errorf("target %d = %+v (blocked %q); want %s count %d can_land %v blocked %q",
				i, got, blocked, w.id, w.count, w.canLand, w.blocked)
		}
		if got.Title != "title "+w.id {
			t.Errorf("target %d title = %q", i, got.Title)
		}
		if got.TipSHA != "tip"+w.id {
			t.Errorf("target %d tip_sha = %q; want its latest patchset's tip", i, got.TipSHA)
		}
	}

	// From the middle of the stack the menu still spans the whole stack, so
	// an author can land through the top (the only tip CI tests).
	caps = computeCapabilities(context.Background(), deps, r2, nil, nil, stackLGTMs["R2"], nil,
		[]*store.Review{r1, r2, r3}, CallerUser{ULID: "U_AUTHOR"}, stackLGTMs)
	var ids []string
	for _, tg := range caps.LandTargets {
		ids = append(ids, tg.ReviewID)
	}
	if len(ids) != 3 || ids[0] != "R3" || ids[1] != "R2" || ids[2] != "R1" {
		t.Errorf("mid-stack LandTargets = %v; want [R3 R2 R1]", ids)
	}

	// A reader gets no targets at all.
	caps = computeCapabilities(context.Background(), deps, r3, nil, nil, stackLGTMs["R3"], nil,
		[]*store.Review{r1, r2, r3}, CallerUser{ULID: "U_STRANGER"}, stackLGTMs)
	if len(caps.LandTargets) != 0 {
		t.Errorf("LandTargets for a non-writer = %+v; want none", caps.LandTargets)
	}
}

func TestApplyLandTargetChecks(t *testing.T) {
	blocked := "no_lgtm"
	orig := []LandTarget{
		{ReviewID: "R3", ReviewCount: 3, LandBlockedBy: &blocked},
		{ReviewID: "R2", ReviewCount: 2, CanLand: true},
		{ReviewID: "R1", ReviewCount: 1, CanLand: true},
	}
	caps := Capabilities{LandTargets: orig}
	caps.ApplyLandTargetChecks(map[string]checkpolicy.Result{
		"R3": {State: checkpolicy.StateFailure, Failing: []string{"e2e"}},
		"R2": {State: checkpolicy.StateFailure, Failing: []string{"e2e"}},
		"R1": {State: checkpolicy.StateSuccess},
	})
	if got := caps.LandTargets[0]; got.CanLand || *got.LandBlockedBy != "no_lgtm" || got.FailingChecks[0] != "e2e" {
		t.Errorf("an already-blocked target keeps its blocker: %+v", got)
	}
	if got := caps.LandTargets[1]; got.CanLand || *got.LandBlockedBy != "checks_failed" {
		t.Errorf("a failing check blocks a landable target: %+v", got)
	}
	if got := caps.LandTargets[2]; !got.CanLand || got.ChecksState != "success" {
		t.Errorf("passing checks leave a target landable: %+v", got)
	}
	if !orig[1].CanLand {
		t.Error("ApplyLandTargetChecks must not mutate the shared (cached) slice")
	}
}

// Only a target blocked by checks_missing below the branch head of a mirrored
// repo can run CI; a request for the target's exact tip reads as requested,
// and one for an older tip does not.
func TestApplyLandTargetCI(t *testing.T) {
	missing, lgtm := "checks_missing", "no_lgtm"
	orig := []LandTarget{
		{ReviewID: "R4", LandBlockedBy: &missing}, // the branch head
		{ReviewID: "R3", LandBlockedBy: &missing},
		{ReviewID: "R2", LandBlockedBy: &lgtm},
		{ReviewID: "R1", LandBlockedBy: &missing},
	}
	m := &manifest.Manifest{Branch: "feat", BranchTip: "t4", Reviews: []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: "t1"}, {ReviewID: "R2", TipSHA: "t2"},
		{ReviewID: "R3", TipSHA: "t3"}, {ReviewID: "R4", TipSHA: "t4"},
	}}
	caps := Capabilities{LandTargets: orig}
	caps.ApplyLandTargetCI(m, true, map[string]string{"R3": "t3", "R1": "old"})
	want := map[string][2]bool{ // review id -> {CanRunCI, CIRequested}
		"R4": {false, false}, "R3": {true, true}, "R2": {false, false}, "R1": {true, false},
	}
	for _, got := range caps.LandTargets {
		if w := want[got.ReviewID]; got.CanRunCI != w[0] || got.CIRequested != w[1] {
			t.Errorf("%s: can_run_ci=%v ci_requested=%v; want %v %v", got.ReviewID, got.CanRunCI, got.CIRequested, w[0], w[1])
		}
	}
	if orig[1].CanRunCI {
		t.Error("ApplyLandTargetCI must not mutate the shared (cached) slice")
	}

	unmirrored := Capabilities{LandTargets: orig}
	unmirrored.ApplyLandTargetCI(m, false, nil)
	for _, got := range unmirrored.LandTargets {
		if got.CanRunCI {
			t.Errorf("%s: can_run_ci without a GitHub mirror", got.ReviewID)
		}
	}
}

// TestLandCapabilityIgnoresStray pins issue #301 on the review page: an open
// review the branch manifest does not list (a stray) neither gates the
// stack's land nor appears as a land target or fold partner, and the stray's
// own page says it is not in the stack instead of offering a land the server
// refuses.
func TestLandCapabilityIgnoresStray(t *testing.T) {
	repos := &stubRepos{rec: &registry.Repo{
		ID:        repotest.ID("tester", "demo"),
		Namespace: "tester", Name: "demo", OwnerULID: "U_OWNER",
		Visibility:   registry.VisibilityPrivate,
		WriteCollabs: []string{"U_AUTHOR", "U_REVIEWER"},
	}}
	deps := Deps{Repos: repos, RepoRoot: emptyRoot(t), repo: repos.rec}
	review := func(id string, pos int) *store.Review {
		return &store.Review{
			ReviewID: id, Title: "title " + id, Repo: "tester/demo", BranchName: "feat",
			Status: store.StatusOpen, PositionInStack: pos, AuthorULID: "U_AUTHOR",
			Patchsets: []store.Patchset{{Num: 1}},
		}
	}
	// The stray R1 shares R5's slot and has no LGTM; R6 sits right above it.
	stray, r5, r6 := review("R1", 1), review("R5", 1), review("R6", 2)
	lgtm := map[string]projection.LGTM{"U_REVIEWER": {Reviewer: "U_REVIEWER", Status: "active"}}
	stackLGTMs := map[string]map[string]projection.LGTM{"R1": {}, "R5": lgtm, "R6": lgtm}
	m := &manifest.Manifest{Branch: "feat", Reviews: []manifest.ManifestRow{{ReviewID: "R5"}, {ReviewID: "R6"}}}
	siblings := []*store.Review{stray, r5, r6}
	caller := CallerUser{ULID: "U_AUTHOR"}

	caps := computeCapabilities(context.Background(), deps, r6, nil, nil, lgtm, m, siblings, caller, stackLGTMs)
	if !caps.CanLand || caps.LandReviewCount != 2 {
		blocked := ""
		if caps.LandBlockedBy != nil {
			blocked = *caps.LandBlockedBy
		}
		t.Errorf("R6 CanLand = %v count %d blocked %q; want landable through R5 and R6", caps.CanLand, caps.LandReviewCount, blocked)
	}
	for _, tg := range caps.LandTargets {
		if tg.ReviewID == "R1" {
			t.Errorf("stray R1 listed as a land target: %+v", caps.LandTargets)
		}
	}

	caps = computeCapabilities(context.Background(), deps, r5, nil, nil, lgtm, m, siblings, caller, stackLGTMs)
	if caps.MergeableWithLower != nil {
		t.Errorf("R5 offers a fold with %s; the stray is not in the stack", *caps.MergeableWithLower)
	}

	caps = computeCapabilities(context.Background(), deps, stray, nil, nil, nil, m, siblings, caller, stackLGTMs)
	if caps.CanLand || caps.LandBlockedBy == nil || *caps.LandBlockedBy != "not_in_stack" || len(caps.LandTargets) != 0 {
		t.Errorf("stray page: CanLand %v blocked %v targets %+v; want not_in_stack and no targets",
			caps.CanLand, caps.LandBlockedBy, caps.LandTargets)
	}
	if caps.MergeableWithUpper != nil {
		t.Errorf("stray offers a fold with %s", *caps.MergeableWithUpper)
	}
}
