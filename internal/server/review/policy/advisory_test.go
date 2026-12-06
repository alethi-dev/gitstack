package policy

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The checks a review's own policy.star asks for and the base's does not
// are advisory; the ones both ask for are not repeated.
func TestAdvisorySpecs(t *testing.T) {
	rev := &store.Review{ReviewID: "R3", Patchsets: []store.Patchset{{Num: 1, TipSHA: "tip"}}}
	check := func(name, by string, per string) policyscript.Requirement {
		return policyscript.Requirement{Kind: policyscript.KindCheck, Name: name, Builder: by, Per: per, Labels: []string{"x"}}
	}
	base := policyscript.Result{Requirements: []policyscript.Requirement{check("lint", "", "")}}
	own := policyscript.Result{Requirements: []policyscript.Requirement{
		check("lint", "", ""), check("triage", "triage-bot", policyscript.PerReview), check("lint", "other", ""),
	}}
	got := AdvisorySpecs(base, own, rev)
	if len(got) != 2 || got[0].Name != "triage" || !got[0].Advisory || got[0].Tip != "tip" || len(got[0].Labels) != 1 ||
		got[1].Name != "lint" || got[1].Builder != "other" || !got[1].Advisory || got[1].Tip != "" {
		t.Fatalf("advisory = %+v", got)
	}
	if got := AdvisorySpecs(own, base, rev); len(got) != 0 {
		t.Fatalf("a script asking for less has advisory checks: %+v", got)
	}
}

// A rebase keeps a per-review check's result (decision 5): R2's triage
// passed on T1; R1 landed and R2 was restacked onto main as T2, the same
// diff. The gate reads the request on T1 and passes without a new one. A
// push that changes the diff (fast_forward) drops the earlier tips.
func TestCheckSpecsKeepPerReviewResultsAcrossARebase(t *testing.T) {
	triage := policyscript.Result{Requirements: []policyscript.Requirement{
		{Kind: policyscript.KindCheck, Name: "triage", Builder: "bot", Per: policyscript.PerReview},
		{Kind: policyscript.KindCheck, Name: "build", Builder: "bot"},
	}}
	rev := &store.Review{ReviewID: "R2", Patchsets: []store.Patchset{
		{Num: 1, Kind: store.PatchsetKindInitial, TipSHA: "t1"},
		{Num: 2, Kind: store.PatchsetKindRebase, TipSHA: "t2"},
	}}
	specs := CheckSpecs(triage, rev)
	if len(specs) != 2 || specs[0].Tip != "t2" || strings.Join(specs[0].SameDiff, ",") != "t1" || specs[1].Tip != "" || specs[1].SameDiff != nil {
		t.Fatalf("specs = %+v", specs)
	}
	bot := checks.Builder{ID: "b-bot", Name: "bot", Active: true}
	br := checks.BuilderRequests{Builders: []checks.Builder{bot}, Requests: []checks.Requested{
		{ID: "q2", IntegrationID: bot.ID, SHA: "t2", Target: connect.TargetBatch, Checks: []string{"build"},
			Results: map[string]checks.Result{"build": {CheckName: "build", Outcome: checks.OutcomePass}}},
		{ID: "q1", IntegrationID: bot.ID, SHA: "t1", Target: connect.TargetReview, Review: "R2", Checks: []string{"triage"},
			Results: map[string]checks.Result{"triage": {CheckName: "triage", Outcome: checks.OutcomePass}}},
	}}
	if got := checkpolicy.EvaluateRequested(checkpolicy.Policy{Enabled: true, Specs: specs}, br, "t2"); got.State != checkpolicy.StateSuccess {
		t.Fatalf("after the restack = %+v; want the triage pass on t1 to count", got)
	}

	rev.Patchsets = append(rev.Patchsets, store.Patchset{Num: 3, Kind: store.PatchsetKindFastForward, TipSHA: "t3"})
	specs = CheckSpecs(triage, rev)
	if specs[0].Tip != "t3" || len(specs[0].SameDiff) != 0 {
		t.Fatalf("after a push that changed the diff, specs = %+v", specs)
	}
	if got := checkpolicy.EvaluateRequested(checkpolicy.Policy{Enabled: true, Specs: specs}, br, "t3"); got.State != checkpolicy.StateMissing {
		t.Fatalf("after a new diff = %+v; want triage missing", got)
	}
}

// A review that adds the repo's first policy.star, on a base with none,
// has every check its script asks for as advisory (decision 17); without
// a change to policy.star it has none.
func TestAdvisoryWithoutABaseScript(t *testing.T) {
	ctx := context.Background()
	rev := &store.Review{ReviewID: "R1", BaseBranch: "main", BranchName: "feat", Status: store.StatusOpen,
		Patchsets: []store.Patchset{{Num: 1, TipSHA: "tip"}}}
	f := DefaultFile()
	adds := func() (ReviewChange, error) {
		return ReviewChange{TouchesScript: true, NewScript: []byte("def review(r):\n    return [check(\"lint\"), check(\"triage\", per = \"review\")]\n")}, nil
	}
	fns := ScriptFuncs(ctx, f, rev, adds, nil, nil, nil)
	if fns.Script != nil {
		t.Fatal("a base with no script has a Script")
	}
	got := fns.Advisory(rev)
	if len(got) != 2 || got[0].Name != "lint" || !got[0].Advisory || got[1].Name != "triage" || got[1].Tip != "tip" || !got[1].Advisory {
		t.Fatalf("advisory = %+v; want lint and triage, both advisory", got)
	}
	p := f.ScriptSpecs(got)
	if p.Enabled || len(p.Specs) != 2 || !p.Requested() {
		t.Fatalf("policy = %+v; want the advisory specs alone, gating nothing", p)
	}

	keeps := func() (ReviewChange, error) { return ReviewChange{}, nil }
	if got := ScriptFuncs(ctx, f, rev, keeps, nil, nil, nil).Advisory(rev); len(got) != 0 {
		t.Fatalf("a review that keeps policy.star has advisory checks: %+v", got)
	}
}
