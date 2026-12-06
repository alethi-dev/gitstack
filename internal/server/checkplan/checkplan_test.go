package checkplan

import (
	"reflect"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/connect"
)

func batch(name, by string) policyscript.Requirement {
	return policyscript.Requirement{Kind: policyscript.KindCheck, Name: name, Builder: by}
}

func perReview(name, by string, labels ...string) policyscript.Requirement {
	return policyscript.Requirement{Kind: policyscript.KindCheck, Name: name, Builder: by, Per: policyscript.PerReview, Labels: labels}
}

func rev(id string, checks ...policyscript.Requirement) Review {
	return Review{ID: id, Base: id + "-base", Tip: id + "-tip", Checks: checks}
}

func batchTarget(sha string) connect.Target {
	return connect.Target{Kind: connect.TargetBatch, SHA: sha, Stack: "dana/tagline"}
}

func reviewTarget(r Review) connect.Target {
	return connect.Target{Kind: connect.TargetReview, Review: r.ID, Base: r.Base, SHA: r.Tip, Stack: "dana/tagline"}
}

func specs(names ...string) []connect.CheckSpec {
	out := make([]connect.CheckSpec, len(names))
	for i, n := range names {
		out[i] = connect.CheckSpec{Name: n}
	}
	return out
}

// advised is r with an advisory batch bench (gha) and per-review summary
// (triage-bot), as a review that changes policy.star asks for them.
func advised(r Review) Review {
	r.Advisory = []policyscript.Requirement{batch("bench", "gha"), perReview("summary", "triage-bot")}
	return r
}

var (
	gha    = Builder{ID: "01GHA", Name: "gha"}
	triage = Builder{ID: "01TRIAGE", Name: "triage-bot"}
)

func TestCompute(t *testing.T) {
	// A three-review stack: R1 asks for lint, R2 for lint and e2e, R3 for
	// build; R2 also asks the triage bot for a per-review triage.
	r1 := rev("R1", batch("lint", "gha"))
	r2 := rev("R2", batch("lint", "gha"), batch("e2e", "gha"), perReview("triage", "triage-bot", "docs-only"))
	r3 := rev("R3", batch("build", "gha"))
	rebased := r2
	rebased.Tip, rebased.SameDiff = "R2-tip2", []string{"R2-tip"}
	builders := []Builder{gha, triage}

	cases := []struct {
		name string
		st   Stack
		want Plan
	}{
		{
			name: "nothing ready asks for nothing",
			st:   Stack{Reviews: []Review{r1, r2, r3}, Builders: builders},
			want: Plan{},
		},
		{
			name: "line up asks on the new tip and keeps the old tip's request",
			st: Stack{Reviews: []Review{r1, r2, r3}, Ready: 2, Builders: builders, Requested: []Request{
				{ID: "q1", Builder: gha.ID, Target: connect.TargetBatch, SHA: "R1-tip", Checks: []string{"lint"}},
			}},
			want: Plan{Sends: []Send{
				{Builder: gha.ID, Target: batchTarget("R2-tip"), Checks: specs("lint", "e2e")},
				{Builder: triage.ID, Target: reviewTarget(r2), Checks: []connect.CheckSpec{{Name: "triage", Labels: []string{"docs-only"}}}},
			}},
		},
		{
			name: "line down within the undo window asks on the new tip and cancels nothing",
			st: Stack{Reviews: []Review{r1, r2, r3}, Ready: 1, Held: 2, Builders: builders, Requested: []Request{
				{ID: "q2", Builder: gha.ID, Target: connect.TargetBatch, SHA: "R2-tip", Checks: []string{"lint", "e2e"}},
				{ID: "q3", Builder: triage.ID, Target: connect.TargetReview, Review: "R2", SHA: "R2-tip", Checks: []string{"triage"}},
			}},
			want: Plan{Sends: []Send{{Builder: gha.ID, Target: batchTarget("R1-tip"), Checks: specs("lint")}}},
		},
		{
			name: "line down after the undo window cancels what only the drafts wanted",
			st: Stack{Reviews: []Review{r1, r2, r3}, Ready: 1, Held: 1, Builders: builders, Requested: []Request{
				{ID: "q1", Builder: gha.ID, Target: connect.TargetBatch, SHA: "R1-tip", Checks: []string{"lint"}},
				{ID: "q2", Builder: gha.ID, Target: connect.TargetBatch, SHA: "R2-tip", Checks: []string{"lint", "e2e"}},
				{ID: "q3", Builder: triage.ID, Target: connect.TargetReview, Review: "R2", SHA: "R2-tip", Checks: []string{"triage"}},
				{ID: "q4", Builder: gha.ID, Target: connect.TargetBatch, SHA: "R2-old", Checks: []string{"e2e"}, Finished: true},
			}},
			want: Plan{Cancels: []string{"q2", "q3"}},
		},
		{
			name: "a rebase that kept the diff keeps the per-review result and runs the batch checks once",
			st: Stack{Reviews: []Review{r1, rebased}, Ready: 2, Builders: builders, Requested: []Request{
				{ID: "q2", Builder: gha.ID, Target: connect.TargetBatch, SHA: "R2-tip", Checks: []string{"lint", "e2e"}},
				{ID: "q3", Builder: triage.ID, Target: connect.TargetReview, Review: "R2", SHA: "R2-tip", Checks: []string{"triage"}},
			}},
			want: Plan{
				Sends:   []Send{{Builder: gha.ID, Target: batchTarget("R2-tip2"), Checks: specs("lint", "e2e")}},
				Cancels: []string{"q2"},
			},
		},
		{
			name: "a push that changed the diff asks for the per-review check again",
			st: Stack{Reviews: []Review{r1, func() Review { r := r2; r.Tip = "R2-tip2"; return r }()}, Ready: 2, Builders: builders,
				Requested: []Request{
					{ID: "q3", Builder: triage.ID, Target: connect.TargetReview, Review: "R2", SHA: "R2-tip", Checks: []string{"triage"}},
				}},
			want: Plan{
				Sends: []Send{
					{Builder: gha.ID, Target: batchTarget("R2-tip2"), Checks: specs("lint", "e2e")},
					{Builder: triage.ID, Target: connect.Target{Kind: connect.TargetReview, Review: "R2", Base: "R2-base", SHA: "R2-tip2", Stack: "dana/tagline"},
						Checks: []connect.CheckSpec{{Name: "triage", Labels: []string{"docs-only"}}}},
				},
				Cancels: []string{"q3"},
			},
		},
		{
			name: "two builders get one request each on the line's tip",
			st: Stack{Reviews: []Review{rev("R1", batch("lint", "gha"), batch("security", "triage-bot"), batch("test", "gha"))},
				Ready: 1, Builders: builders},
			want: Plan{Sends: []Send{
				{Builder: gha.ID, Target: batchTarget("R1-tip"), Checks: specs("lint", "test")},
				{Builder: triage.ID, Target: batchTarget("R1-tip"), Checks: specs("security")},
			}},
		},
		{
			name: "a check with no by goes to the only builder",
			st:   Stack{Reviews: []Review{rev("R1", batch("lint", ""))}, Ready: 1, Builders: []Builder{gha}},
			want: Plan{Sends: []Send{{Builder: gha.ID, Target: batchTarget("R1-tip"), Checks: specs("lint")}}},
		},
		{
			name: "a check with no by and two builders, or naming no builder, is asked of no one",
			st:   Stack{Reviews: []Review{rev("R1", batch("lint", ""), batch("e2e", "buildkite"))}, Ready: 1, Builders: builders},
			want: Plan{},
		},
		{
			name: "a batch check shared by three reviews is one request",
			st: Stack{Reviews: []Review{rev("R1", batch("lint", "gha")), rev("R2", batch("lint", "gha")), rev("R3", batch("lint", "gha"))},
				Ready: 3, Builders: builders},
			want: Plan{Sends: []Send{{Builder: gha.ID, Target: batchTarget("R3-tip"), Checks: specs("lint")}}},
		},
		{
			name: "a check already asked on the target is not asked again; a new one is",
			st: Stack{Reviews: []Review{r1, r2}, Ready: 2, Builders: builders, Requested: []Request{
				{ID: "q2", Builder: gha.ID, Target: connect.TargetBatch, SHA: "R2-tip", Checks: []string{"lint"}},
				{ID: "q3", Builder: triage.ID, Target: connect.TargetReview, Review: "R2", SHA: "R2-tip", Checks: []string{"triage"}, Finished: true},
			}},
			want: Plan{Sends: []Send{{Builder: gha.ID, Target: batchTarget("R2-tip"), Checks: specs("e2e")}}},
		},
		{
			name: "a request whose send failed for good asked for nothing, so its checks are sent again",
			st: Stack{Reviews: []Review{r1, r2}, Ready: 2, Builders: builders, Requested: []Request{
				{ID: "q2", Builder: gha.ID, Target: connect.TargetBatch, SHA: "R2-tip", Checks: []string{"lint", "e2e"}, Finished: true, Failed: true},
				{ID: "q3", Builder: triage.ID, Target: connect.TargetReview, Review: "R2", SHA: "R2-tip", Checks: []string{"triage"}, Finished: true, Failed: true},
			}},
			want: Plan{Sends: []Send{
				{Builder: gha.ID, Target: batchTarget("R2-tip"), Checks: specs("lint", "e2e")},
				{Builder: triage.ID, Target: reviewTarget(r2), Checks: []connect.CheckSpec{{Name: "triage", Labels: []string{"docs-only"}}}},
			}},
		},
		{
			name: "a review whose script failed asks for nothing and loses nothing",
			st: Stack{Reviews: []Review{r1, {ID: "R2", Base: "R2-base", Tip: "R2-tip", Failed: true}}, Ready: 2, Builders: builders,
				Requested: []Request{
					{ID: "q2", Builder: gha.ID, Target: connect.TargetBatch, SHA: "R2-tip", Checks: []string{"e2e"}},
					{ID: "q3", Builder: triage.ID, Target: connect.TargetReview, Review: "R2", SHA: "R2-tip", Checks: []string{"triage"}},
				}},
			want: Plan{},
		},
		{
			name: "without a script nothing is wanted and what runs is cancelled",
			st: Stack{Reviews: []Review{rev("R1"), rev("R2")}, Ready: 2, Builders: builders, Requested: []Request{
				{ID: "q2", Builder: gha.ID, Target: connect.TargetBatch, SHA: "R2-tip", Checks: []string{"lint"}},
			}},
			want: Plan{Cancels: []string{"q2"}},
		},
		{
			name: "a ready review's advisory checks are asked on its own tip and range, besides the line's",
			st:   Stack{Reviews: []Review{advised(r1), r2}, Ready: 2, Builders: builders},
			want: Plan{Sends: []Send{
				{Builder: gha.ID, Target: batchTarget("R2-tip"), Checks: specs("lint", "e2e")},
				{Builder: triage.ID, Target: reviewTarget(r1), Checks: specs("summary")},
				{Builder: gha.ID, Target: batchTarget("R1-tip"), Checks: specs("bench")},
				{Builder: triage.ID, Target: reviewTarget(r2), Checks: []connect.CheckSpec{{Name: "triage", Labels: []string{"docs-only"}}}},
			}},
		},
		{
			name: "an advisory check on the line's tip joins the line's request",
			st:   Stack{Reviews: []Review{r1, advised(r2)}, Ready: 2, Builders: builders},
			want: Plan{Sends: []Send{
				{Builder: gha.ID, Target: batchTarget("R2-tip"), Checks: specs("lint", "e2e", "bench")},
				{Builder: triage.ID, Target: reviewTarget(r2), Checks: []connect.CheckSpec{{Name: "triage", Labels: []string{"docs-only"}}, {Name: "summary"}}},
			}},
		},
		{
			name: "an advisory check asked once on a tip is not asked again, and stays",
			st: Stack{Reviews: []Review{advised(r1), r2}, Ready: 2, Builders: builders, Requested: []Request{
				{ID: "q1", Builder: gha.ID, Target: connect.TargetBatch, SHA: "R1-tip", Checks: []string{"bench"}},
				{ID: "q2", Builder: gha.ID, Target: connect.TargetBatch, SHA: "R2-tip", Checks: []string{"lint", "e2e"}},
				{ID: "q3", Builder: triage.ID, Target: connect.TargetReview, Review: "R2", SHA: "R2-tip", Checks: []string{"triage"}},
				{ID: "q4", Builder: triage.ID, Target: connect.TargetReview, Review: "R1", SHA: "R1-tip", Checks: []string{"summary"}},
			}},
			want: Plan{},
		},
		{
			name: "a draft's advisory checks are cancelled with the rest of what it wanted",
			st: Stack{Reviews: []Review{r1, advised(r2)}, Ready: 1, Held: 1, Builders: builders, Requested: []Request{
				{ID: "q1", Builder: gha.ID, Target: connect.TargetBatch, SHA: "R1-tip", Checks: []string{"lint"}},
				{ID: "q2", Builder: gha.ID, Target: connect.TargetBatch, SHA: "R2-tip", Checks: []string{"bench"}},
				{ID: "q3", Builder: triage.ID, Target: connect.TargetReview, Review: "R2", SHA: "R2-tip", Checks: []string{"summary"}},
			}},
			want: Plan{Cancels: []string{"q2", "q3"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.st.Name = "dana/tagline"
			got := Compute(tc.st)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Compute =\n  %+v\nwant\n  %+v", got, tc.want)
			}
		})
	}
}

// A land below the line asks for the landing reviews' batch checks on its
// own top tip, which the next plan keeps.
func TestLandBelowTheLine(t *testing.T) {
	r1 := rev("R1", batch("lint", "gha"))
	r2 := rev("R2", batch("e2e", "gha"))
	r3 := rev("R3", batch("build", "gha"))
	builders := []Builder{gha}
	requested := []Request{{ID: "q3", Builder: gha.ID, Target: connect.TargetBatch, SHA: "R3-tip", Checks: []string{"lint", "e2e", "build"}}}
	got := Land("dana/tagline", []Review{r1, r2}, builders, requested)
	want := []Send{{Builder: gha.ID, Target: batchTarget("R2-tip"), Checks: specs("lint", "e2e")}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Land = %+v; want %+v", got, want)
	}
	requested = append(requested, Request{ID: "q2", Builder: gha.ID, Target: connect.TargetBatch, SHA: "R2-tip", Checks: []string{"lint", "e2e"}})
	if again := Land("dana/tagline", []Review{r1, r2}, builders, requested); again != nil {
		t.Errorf("Land asked again: %+v", again)
	}
	failed := []Request{{ID: "q2", Builder: gha.ID, Target: connect.TargetBatch, SHA: "R2-tip", Checks: []string{"lint", "e2e"}, Finished: true, Failed: true}}
	if again := Land("dana/tagline", []Review{r1, r2}, builders, failed); !reflect.DeepEqual(again, want) {
		t.Errorf("Land after a send that failed for good = %+v; want %+v", again, want)
	}
	plan := Compute(Stack{Name: "dana/tagline", Reviews: []Review{r1, r2, r3}, Ready: 3, Builders: builders, Requested: requested})
	if len(plan.Sends) != 0 || len(plan.Cancels) != 0 {
		t.Errorf("the plan after the land's request = %+v; want nothing", plan)
	}
}

func TestCheckRequirementsNested(t *testing.T) {
	reqs := []policyscript.Requirement{
		{Kind: policyscript.KindLGTMs, N: 1},
		{Kind: policyscript.KindAnyOf, Children: []policyscript.Requirement{batch("a", ""), {Kind: policyscript.KindLGTMs, N: 2}}},
		batch("b", ""),
	}
	got := CheckRequirements(reqs)
	if len(got) != 2 || got[0].Name != "a" || got[1].Name != "b" {
		t.Errorf("CheckRequirements = %+v; want a, b", got)
	}
}
