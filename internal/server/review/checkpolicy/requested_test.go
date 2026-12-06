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
			requests: []checks.Requested{target(connect.TargetReview, req("q1", bot, lower, map[string]checks.Outcome{"triage": checks.OutcomePass}, "triage"))}, state: StateSuccess},
		{name: "a push(p) request on the land's top never answers a batch check",
			specs: []Spec{{Name: "build"}}, builders: []checks.Builder{gha},
			requests: []checks.Requested{target(connect.TargetPush, req("q2", gha, top, nil, "build")), req("q1", gha, top, pass, "build")}, state: StateSuccess},
		{name: "a batch request on a review's tip never answers its per-review check",
			specs: []Spec{{Name: "triage", Builder: "triage-bot", Review: "R1", Tip: lower}}, builders: []checks.Builder{gha, bot},
			requests: []checks.Requested{req("q1", bot, lower, map[string]checks.Outcome{"triage": checks.OutcomePass}, "triage")}, state: StateMissing, missing: []string{"triage"}},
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
				strings.Join(got.Broken, ",") != strings.Join(tt.broken, ",") {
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
