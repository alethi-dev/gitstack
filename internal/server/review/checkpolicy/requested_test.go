package checkpolicy

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
)

// TestEvaluateRequested pins decisions 6 and 8 of the policy.star checks
// design: a check() is met only by a result that answers a request
// GitStack sent, from the builder the script names, on the commit the
// check gates on.
func TestEvaluateRequested(t *testing.T) {
	const top, lower = "top111", "low222"
	gha := checks.Builder{ID: "b-gha", Name: "gha", Kind: checks.KindGitHub, Active: true}
	bot := checks.Builder{ID: "b-bot", Name: "triage-bot", Kind: checks.KindWebhook, Active: true}
	req := func(id string, b checks.Builder, sha string, results map[string]checks.Outcome, names ...string) checks.Requested {
		r := checks.Requested{ID: id, IntegrationID: b.ID, SHA: sha, Target: connect.TargetBatch, Checks: names, Results: map[string]checks.Result{}}
		for n, o := range results {
			r.Results[n] = checks.Result{RequestID: id, CheckName: n, IntegrationID: b.ID, CommitSHA: sha, Outcome: o, URL: "https://ci/" + id}
		}
		return r
	}
	target := func(kind string, r checks.Requested) checks.Requested { r.Target = kind; return r }
	forReview := func(review string, r checks.Requested) checks.Requested {
		r.Target, r.Review = connect.TargetReview, review
		return r
	}
	triagePass := map[string]checks.Outcome{"triage": checks.OutcomePass}
	pass := map[string]checks.Outcome{"build": checks.OutcomePass}
	reportedPass := []checks.Check{{CommitSHA: top, Integration: "github", Kind: checks.KindGitHub, CheckName: "build", Outcome: checks.OutcomePass}}
	forkPass := []checks.Check{{CommitSHA: top, Integration: "github", Kind: checks.KindGitHub, CheckName: "build", Outcome: checks.OutcomePass, FromFork: true}}
	for _, tt := range []struct {
		name     string
		specs    []Spec
		builders []checks.Builder
		requests []checks.Requested
		reported []checks.Check
		state    State
		missing  []string
		broken   []string
		errored  []string
		reason   string
	}{
		{name: "one builder with no by passes on its result",
			specs: []Spec{{Name: "build"}}, builders: []checks.Builder{gha},
			requests: []checks.Requested{req("q1", gha, top, pass, "build")}, state: StateSuccess},
		{name: "by names the builder that answered",
			specs: []Spec{{Name: "build", Builder: "gha"}}, builders: []checks.Builder{gha, bot},
			requests: []checks.Requested{req("q1", gha, top, pass, "build")}, state: StateSuccess},
		{name: "a result from the wrong builder never counts",
			specs: []Spec{{Name: "build", Builder: "gha"}}, builders: []checks.Builder{gha, bot},
			requests: []checks.Requested{req("q1", bot, top, pass, "build")}, state: StateMissing, missing: []string{"build"}},
		{name: "an unrequested run of the same name never counts",
			specs: []Spec{{Name: "build"}}, builders: []checks.Builder{gha},
			reported: reportedPass, state: StateMissing, missing: []string{"build"}},
		{name: "a fork's run never counts",
			specs: []Spec{{Name: "build"}}, builders: []checks.Builder{gha},
			reported: forkPass, state: StateMissing, missing: []string{"build"}},
		{name: "a batch check on another tip than the land's top never counts",
			specs: []Spec{{Name: "build"}}, builders: []checks.Builder{gha},
			requests: []checks.Requested{req("q1", gha, lower, pass, "build")}, state: StateMissing, missing: []string{"build"}},
		{name: "a by naming no builder is unmeetable",
			specs: []Spec{{Name: "triage", Builder: "triage-bot"}}, builders: []checks.Builder{gha},
			state: StateMissing, missing: []string{"triage"}, broken: []string{"triage"}, reason: "no builder named triage-bot"},
		{name: "no by with two builders is unmeetable",
			specs: []Spec{{Name: "build"}}, builders: []checks.Builder{gha, bot},
			requests: []checks.Requested{req("q1", gha, top, pass, "build")},
			state:    StateMissing, missing: []string{"build"}, broken: []string{"build"}, reason: "build names no builder, and the repo has several"},
		{name: "a per-review check gates on its review's tip",
			specs: []Spec{{Name: "triage", Builder: "triage-bot", Review: "R1", Tip: lower}}, builders: []checks.Builder{gha, bot},
			requests: []checks.Requested{forReview("R1", req("q1", bot, lower, triagePass, "triage"))}, state: StateSuccess},
		{name: "a rebase keeps a per-review result on an earlier tip with the same diff",
			specs:    []Spec{{Name: "triage", Builder: "triage-bot", Review: "R2", Tip: top, SameDiff: []string{lower}}},
			builders: []checks.Builder{gha, bot},
			requests: []checks.Requested{forReview("R2", req("q1", bot, lower, triagePass, "triage"))}, state: StateSuccess},
		{name: "a per-review result on a tip whose diff changed since never counts",
			specs: []Spec{{Name: "triage", Builder: "triage-bot", Review: "R2", Tip: top}}, builders: []checks.Builder{gha, bot},
			requests: []checks.Requested{forReview("R2", req("q1", bot, lower, triagePass, "triage"))}, state: StateMissing, missing: []string{"triage"}},
		{name: "another review's per-review request never counts",
			specs:    []Spec{{Name: "triage", Builder: "triage-bot", Review: "R2", Tip: top, SameDiff: []string{lower}}},
			builders: []checks.Builder{gha, bot},
			requests: []checks.Requested{forReview("R1", req("q1", bot, lower, triagePass, "triage"))}, state: StateMissing, missing: []string{"triage"}},
		{name: "the newest same-diff request decides, and a cancelled one is skipped",
			specs:    []Spec{{Name: "triage", Builder: "triage-bot", Review: "R2", Tip: top, SameDiff: []string{lower}}},
			builders: []checks.Builder{gha, bot},
			requests: []checks.Requested{
				func() checks.Requested {
					r := forReview("R2", req("q3", bot, top, nil, "triage"))
					r.Cancelled = true
					return r
				}(),
				forReview("R2", req("q2", bot, top, map[string]checks.Outcome{"triage": checks.OutcomeFail}, "triage")),
				forReview("R2", req("q1", bot, lower, triagePass, "triage")),
			}, state: StateFailure},
		{name: "a push(p) request on the land's top never answers a batch check",
			specs: []Spec{{Name: "build"}}, builders: []checks.Builder{gha},
			requests: []checks.Requested{target(connect.TargetPush, req("q2", gha, top, nil, "build")), req("q1", gha, top, pass, "build")}, state: StateSuccess},
		{name: "a batch request on a review's tip never answers its per-review check",
			specs: []Spec{{Name: "triage", Builder: "triage-bot", Review: "R1", Tip: lower}}, builders: []checks.Builder{gha, bot},
			requests: []checks.Requested{req("q1", bot, lower, triagePass, "triage")}, state: StateMissing, missing: []string{"triage"}},
		{name: "a request with no result yet is pending",
			specs: []Spec{{Name: "build"}}, builders: []checks.Builder{gha},
			requests: []checks.Requested{req("q1", gha, top, nil, "build")}, state: StatePending},
		{name: "a newer request replaces an older result",
			specs: []Spec{{Name: "build"}}, builders: []checks.Builder{gha},
			requests: []checks.Requested{req("q2", gha, top, nil, "build"), req("q1", gha, top, map[string]checks.Outcome{"build": checks.OutcomeError}, "build")},
			state:    StatePending},
		{name: "a cancelled request's result counts for nothing",
			specs: []Spec{{Name: "build"}}, builders: []checks.Builder{gha},
			requests: []checks.Requested{func() checks.Requested { r := req("q1", gha, top, pass, "build"); r.Cancelled = true; return r }()},
			state:    StateMissing, missing: []string{"build"}},
		{name: "a broken builder's result counts for nothing",
			specs: []Spec{{Name: "build"}}, builders: []checks.Builder{{ID: gha.ID, Name: gha.Name, Kind: gha.Kind}},
			requests: []checks.Requested{req("q1", gha, top, pass, "build")}, state: StateMissing, missing: []string{"build"}},
		{name: "a request whose send failed for good is errored at once",
			specs: []Spec{{Name: "build"}}, builders: []checks.Builder{gha},
			requests: []checks.Requested{func() checks.Requested { r := req("q1", gha, top, nil, "build"); r.Failed = true; return r }()},
			state:    StateFailure, errored: []string{"build"}},
		{name: "an errored check fails",
			specs: []Spec{{Name: "build"}}, builders: []checks.Builder{gha},
			requests: []checks.Requested{req("q1", gha, top, map[string]checks.Outcome{"build": checks.OutcomeError}, "build")}, state: StateFailure},
		{name: "an advisory check that fails gates nothing",
			specs: []Spec{{Name: "build"}, {Name: "lint", Advisory: true}}, builders: []checks.Builder{gha},
			requests: []checks.Requested{req("q1", gha, top, map[string]checks.Outcome{"build": checks.OutcomePass, "lint": checks.OutcomeFail}, "build", "lint")},
			state:    StateSuccess},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := Policy{Enabled: true, Specs: tt.specs}
			got := EvaluateFor(p, tt.reported, checks.BuilderRequests{Builders: tt.builders, Requests: tt.requests}, top)
			if got.State != tt.state || strings.Join(got.Missing, ",") != strings.Join(tt.missing, ",") ||
				strings.Join(got.Broken, ",") != strings.Join(tt.broken, ",") ||
				(tt.errored != nil && strings.Join(got.Errored, ",") != strings.Join(tt.errored, ",")) {
				t.Fatalf("EvaluateFor = %+v; want state %s missing %v broken %v", got, tt.state, tt.missing, tt.broken)
			}
			if tt.reason != "" && (len(got.Rows) == 0 || got.Rows[0].Reason != tt.reason) {
				t.Fatalf("rows = %+v; want the reason %q", got.Rows, tt.reason)
			}
		})
	}
}

// Two reviews asking for the same per-review check are listed apart.
func TestEvaluateRequestedLabels(t *testing.T) {
	bot := checks.Builder{ID: "b", Name: "bot", Active: true}
	got := EvaluateRequested(Policy{Enabled: true, Specs: []Spec{
		{Name: "triage", Review: "R1", Tip: "a"}, {Name: "triage", Review: "R2", Tip: "b"},
	}}, checks.BuilderRequests{Builders: []checks.Builder{bot}}, "b")
	if strings.Join(got.Missing, ",") != "triage (R1),triage (R2)" {
		t.Fatalf("missing = %v", got.Missing)
	}
}

// Under a policy.star a reported run never meets a check, in any repo: a
// repo with no builder at all has every check() broken, "no builder".
func TestEvaluateForWithoutBuilders(t *testing.T) {
	reported := []checks.Check{{CommitSHA: "tip", Integration: "github", Kind: checks.KindGitHub, CheckName: "build", Outcome: checks.OutcomePass}}
	bare := Policy{Enabled: true, Required: []string{"build"}, Specs: []Spec{{Name: "build"}}}
	got := EvaluateFor(bare, reported, checks.BuilderRequests{}, "tip")
	if got.State != StateMissing || !got.Requested || len(got.Broken) != 1 || len(got.Rows) != 1 || got.Rows[0].Reason != "no builder" {
		t.Fatalf("no builders, a reported pass = %+v; want broken, no builder", got)
	}
	named := Policy{Enabled: true, Required: []string{"build"}, Specs: []Spec{{Name: "build", Builder: "ci"}}}
	if got := EvaluateFor(named, reported, checks.BuilderRequests{}, "tip"); got.State != StateMissing || len(got.Broken) != 1 {
		t.Fatalf("no builders, by = ci: %+v; want broken", got)
	}
	// Without a policy.star's checks, names still gate on reports.
	legacy := Policy{Enabled: true, Required: []string{"build"}}
	if got := EvaluateFor(legacy, reported, checks.BuilderRequests{}, "tip"); got.State != StateSuccess || got.Requested {
		t.Fatalf("named policy = %+v; want the reported pass", got)
	}
}

// The commits a policy's specs gate on include each per-review check's
// earlier tips with the same diff, so the read finds their requests.
func TestRequestedTipsIncludeSameDiffTips(t *testing.T) {
	p := Policy{Enabled: true, Specs: []Spec{{Name: "build"}, {Name: "triage", Review: "R2", Tip: "t2", SameDiff: []string{"t1"}}}}
	if got := strings.Join(RequestedTips(p, "top"), ","); got != "top,t2,t1" {
		t.Fatalf("RequestedTips = %s", got)
	}
}

// A check whose request's send failed for good can be rerun: the row
// names the request, errored.
func TestFailedRequestIsRerunnable(t *testing.T) {
	b := checks.Builder{ID: "b", Name: "ci", Active: true}
	row := RowOf(Spec{Name: "build"}, checks.BuilderRequests{Builders: []checks.Builder{b}, Requests: []checks.Requested{
		{ID: "q1", IntegrationID: "b", SHA: "top", Target: connect.TargetBatch, Checks: []string{"build"}, Failed: true, Results: map[string]checks.Result{}},
	}}, "top")
	if row.State != RowErrored || row.RequestID != "q1" || !row.Rerunnable() {
		t.Fatalf("row = %+v; want errored and rerunnable", row)
	}
}

// A check a land was held to, recorded by name alone, is met only by a
// result answering a batch or per-review request on the commit, from the
// builder that request went to (decision 8): a reported run, a push(p)
// request, a cancelled request or a builder that broke since count for
// nothing.
func TestLandedSpecsReadRequestedResults(t *testing.T) {
	gha := checks.Builder{ID: "b-gha", Name: "gha", Active: true}
	bot := checks.Builder{ID: "b-bot", Name: "bot", Active: true}
	req := func(b checks.Builder, target string, o checks.Outcome) checks.Requested {
		r := checks.Requested{ID: "q-" + b.Name + "-" + target, IntegrationID: b.ID, SHA: "c1", Target: target, Checks: []string{"build"}, Results: map[string]checks.Result{}}
		if o != "" {
			r.Results["build"] = checks.Result{CheckName: "build", Outcome: o, URL: "https://ci/" + r.ID}
		}
		return r
	}
	p := Policy{Enabled: true, Required: []string{"build"}, Specs: []Spec{{Name: "build", Landed: true}}}
	reported := []checks.Check{{CommitSHA: "c1", Integration: "github", Kind: checks.KindGitHub, CheckName: "build", Outcome: checks.OutcomePass}}
	for _, tt := range []struct {
		name     string
		builders []checks.Builder
		requests []checks.Requested
		state    State
		builder  string
	}{
		{name: "a reported run no request asked for", builders: []checks.Builder{gha, bot}, state: StateMissing},
		{name: "a batch request's pass, from either builder", builders: []checks.Builder{gha, bot},
			requests: []checks.Requested{req(bot, connect.TargetBatch, checks.OutcomePass)}, state: StateSuccess, builder: "bot"},
		{name: "a per-review request's failure", builders: []checks.Builder{gha},
			requests: []checks.Requested{req(gha, connect.TargetReview, checks.OutcomeFail)}, state: StateFailure, builder: "gha"},
		{name: "a push(p) request", builders: []checks.Builder{gha},
			requests: []checks.Requested{req(gha, connect.TargetPush, checks.OutcomePass)}, state: StateMissing},
		{name: "a cancelled request", builders: []checks.Builder{gha},
			requests: []checks.Requested{func() checks.Requested {
				r := req(gha, connect.TargetBatch, checks.OutcomePass)
				r.Cancelled = true
				return r
			}()},
			state: StateMissing},
		{name: "a builder that broke since", builders: []checks.Builder{{ID: gha.ID, Name: gha.Name}},
			requests: []checks.Requested{req(gha, connect.TargetBatch, checks.OutcomePass)}, state: StateMissing, builder: "gha"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := EvaluateFor(p, reported, checks.BuilderRequests{Builders: tt.builders, Requests: tt.requests}, "c1")
			if got.State != tt.state || len(got.Rows) != 1 || got.Rows[0].BuilderName != tt.builder || got.Rows[0].Reason != "" {
				t.Fatalf("EvaluateFor = %+v; want %s from %q", got, tt.state, tt.builder)
			}
		})
	}
}

// A squash or rebase land's own commit was never checked: a Landed spec
// judged on it carries the land's result from the reviewed commits it
// lists (Spec.Carried), a batch request on the land's top tip or a
// per-review request of its own review, and its row names that commit. A
// request on the commit itself still comes first, and a push(p) request
// there or another review's per-review result never stands in.
func TestLandedSpecsCarryTheReviewedTip(t *testing.T) {
	gha := checks.Builder{ID: "b-gha", Name: "gha", Active: true}
	req := func(id, sha, target, review string, o checks.Outcome) checks.Requested {
		r := checks.Requested{ID: id, IntegrationID: gha.ID, SHA: sha, Target: target, Review: review, Checks: []string{"build"}, Results: map[string]checks.Result{}}
		r.Results["build"] = checks.Result{CheckName: "build", Outcome: o, URL: "https://ci/" + id}
		return r
	}
	spec := Spec{Name: "build", Landed: true, Review: "R1", Carried: []string{"top", "own"}, CarriedReviews: []string{"R2", "R1"}}
	for _, tt := range []struct {
		name     string
		spec     Spec
		requests []checks.Requested
		state    State
		from     string
		url      string
		review   string
	}{
		{name: "the batch result on the land's top tip", spec: spec,
			requests: []checks.Requested{req("q1", "top", connect.TargetBatch, "", checks.OutcomePass)},
			state:    StateSuccess, from: "top", url: "https://ci/q1", review: "R2"},
		{name: "a failing batch result is carried as failing", spec: spec,
			requests: []checks.Requested{req("q1", "top", connect.TargetBatch, "", checks.OutcomeFail)},
			state:    StateFailure, from: "top", url: "https://ci/q1", review: "R2"},
		{name: "its own per-review result on its reviewed tip", spec: spec,
			requests: []checks.Requested{req("q2", "own", connect.TargetReview, "R1", checks.OutcomePass)},
			state:    StateSuccess, from: "own", url: "https://ci/q2", review: "R1"},
		{name: "another review's per-review result on the top tip", spec: spec,
			requests: []checks.Requested{req("q3", "top", connect.TargetReview, "R2", checks.OutcomePass)},
			state:    StateMissing},
		{name: "a push(p) request on the commit, and none on the tips", spec: spec,
			requests: []checks.Requested{req("q4", "c1", connect.TargetPush, "", checks.OutcomePass)},
			state:    StateMissing},
		{name: "a push(p) request on the commit beside the top tip's", spec: spec,
			requests: []checks.Requested{req("q4", "c1", connect.TargetPush, "", checks.OutcomeFail), req("q1", "top", connect.TargetBatch, "", checks.OutcomePass)},
			state:    StateSuccess, from: "top", url: "https://ci/q1", review: "R2"},
		{name: "a request on the commit itself comes first", spec: spec,
			requests: []checks.Requested{req("q5", "c1", connect.TargetBatch, "", checks.OutcomeFail), req("q1", "top", connect.TargetBatch, "", checks.OutcomePass)},
			state:    StateFailure, url: "https://ci/q5"},
		{name: "nothing carried without Carried", spec: Spec{Name: "build", Landed: true},
			requests: []checks.Requested{req("q1", "top", connect.TargetBatch, "", checks.OutcomePass)},
			state:    StateMissing},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := Policy{Enabled: true, Required: []string{"build"}, Specs: []Spec{tt.spec}}
			got := EvaluateFor(p, nil, checks.BuilderRequests{Builders: []checks.Builder{gha}, Requests: tt.requests}, "c1")
			if got.State != tt.state || len(got.Rows) != 1 || got.Rows[0].CarriedFrom != tt.from || got.Rows[0].URL != tt.url ||
				got.Rows[0].CarriedReview != tt.review {
				t.Fatalf("EvaluateFor = %+v; want %s carried from %q of %q (%s)", got, tt.state, tt.from, tt.review, tt.url)
			}
		})
	}
	if tips := RequestedTips(Policy{Specs: []Spec{spec}}, "c1"); strings.Join(tips, ",") != "c1,top,own" {
		t.Fatalf("RequestedTips = %v; want the commit and the carried tips", tips)
	}
}
