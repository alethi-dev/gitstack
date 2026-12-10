package policy

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// lg is one reviewer's LGTM given with a token of kind ("" or "human" a
// person's, "agent", "system").
func lg(kind string) projection.LGTM {
	return projection.LGTM{Status: "active", ClientKind: kind}
}

// judgeInput is an ApprovalInput for author's review R1 on approvalsRepo
// whose Script runs f's script for real.
func judgeInput(f File, rev *store.Review, state map[string]projection.LGTM) ApprovalInput {
	in := ApprovalInput{Repo: approvalsRepo, Review: rev, LGTMs: state, ResolveUser: resolveTest}
	in.Script = func() (policyscript.Result, error) {
		return ScriptRequirements(context.Background(), f, ScriptInput(rev, policyscript.Change{}, nil, resolveTest))
	}
	return in
}

func TestEvaluateApprovalsScript(t *testing.T) {
	writer := &Approver{ULID: "author"}
	for _, tt := range []struct {
		name      string
		reqs      string
		lgtms     map[string]projection.LGTM
		requested []string
		org       []registry.OrgMember
		touches   bool
		files     []string
		code      string
		missing   []string
		have      int
		needed    int
		ownerNeed bool
		warnings  []string
		unmeet    bool
	}{
		{name: "no requirements", reqs: ""},
		{name: "lgtms(1), none", reqs: "lgtms(1)", code: CodeNoLGTM, missing: []string{"needs an LGTM"}, needed: 1},
		{name: "lgtms(1), a writer's", reqs: "lgtms(1)", lgtms: map[string]projection.LGTM{"w1": lg("")}, have: 1, needed: 1},
		{name: "lgtms(1), the author's own", reqs: "lgtms(1)", lgtms: map[string]projection.LGTM{"author": lg("human")}, code: CodeNoLGTM, missing: []string{"needs an LGTM"}, needed: 1},
		{name: "lgtms(1), an agent token of the author's account", reqs: "lgtms(1)", lgtms: map[string]projection.LGTM{"author": lg("agent")}, code: CodeNoLGTM, missing: []string{"needs an LGTM"}, needed: 1},
		{name: "lgtms(1), a reader's", reqs: "lgtms(1)", lgtms: map[string]projection.LGTM{"rd": lg("")}, code: CodeNoLGTM, missing: []string{"needs an LGTM"}, needed: 1},
		{name: "lgtms(1), withdrawn", reqs: "lgtms(1)", lgtms: map[string]projection.LGTM{"w1": {Status: "withdrawn"}}, code: CodeNoLGTM, missing: []string{"needs an LGTM"}, needed: 1},
		{name: "lgtms(1), a system LGTM", reqs: "lgtms(1)", lgtms: map[string]projection.LGTM{"w1": lg("system")}, code: CodeNoLGTM, missing: []string{"needs an LGTM"}, needed: 1},
		{name: "lgtms(1), an org member's", reqs: "lgtms(1)", lgtms: map[string]projection.LGTM{"om": lg("")}, org: orgMembers("om"), have: 1, needed: 1},
		{name: "lgtms(2), one", reqs: "lgtms(2)", lgtms: map[string]projection.LGTM{"w1": lg("")}, code: CodeNoLGTM, missing: []string{"needs 1 more LGTM (1 of 2)"}, have: 1, needed: 2},
		{name: "lgtms(0) asks nothing", reqs: "lgtms(0)"},

		{name: "HUMANS: an agent's", reqs: "lgtms(1, by = HUMANS)", lgtms: map[string]projection.LGTM{"w1": lg("agent")}, code: CodeNoLGTM, missing: []string{"needs an LGTM (humans)"}, needed: 1},
		{name: "HUMANS: a person's", reqs: "lgtms(1, by = HUMANS)", lgtms: map[string]projection.LGTM{"w1": lg("human")}, have: 1, needed: 1},
		{name: "HUMANS: no client kind is a person", reqs: "lgtms(1, by = HUMANS)", lgtms: map[string]projection.LGTM{"w1": lg("")}, have: 1, needed: 1},
		{name: "AGENTS: an agent's", reqs: "lgtms(1, by = AGENTS)", lgtms: map[string]projection.LGTM{"w1": lg("agent")}, have: 1, needed: 1},
		{name: "AGENTS: a person's", reqs: "lgtms(1, by = AGENTS)", lgtms: map[string]projection.LGTM{"w1": lg("")}, code: CodeNoLGTM, missing: []string{"needs an LGTM (agents)"}, needed: 1},
		{name: "OWNERS: a writer's", reqs: "lgtms(1, by = OWNERS)", lgtms: map[string]projection.LGTM{"w1": lg("")}, code: CodeOwnersApproval, ownerNeed: true,
			missing: []string{"needs an owner's LGTM"}, needed: 1},
		{name: "OWNERS: an owner collaborator's", reqs: "lgtms(1, by = OWNERS)", lgtms: map[string]projection.LGTM{"boss": lg("")}, have: 1, needed: 1},
		{name: "OWNERS: two with a reason", reqs: `lgtms(2, by = OWNERS, reason = "review engine")`, lgtms: map[string]projection.LGTM{"boss": lg("")}, code: CodeOwnersApproval, ownerNeed: true,
			missing: []string{"needs 1 more owner LGTM (1 of 2, review engine)"}, have: 1, needed: 2},
		{name: "OWNERS and HUMANS: an owner's agent", reqs: "lgtms(1, by = [OWNERS, HUMANS])", lgtms: map[string]projection.LGTM{"boss": lg("agent")}, code: CodeOwnersApproval, ownerNeed: true,
			missing: []string{"needs an owner's LGTM (humans)"}, needed: 1},
		{name: "OWNERS and HUMANS: an owner", reqs: "lgtms(1, by = [OWNERS, HUMANS])", lgtms: map[string]projection.LGTM{"boss": lg("human")}, have: 1, needed: 1},
		{name: "OWNERS: more than there are", reqs: "lgtms(3, by = OWNERS)", code: CodeOwnersApproval, ownerNeed: true,
			missing: []string{"needs 3 more owner LGTMs (0 of 3)"}, needed: 3, unmeet: true},

		{name: "custom group: a member", reqs: `lgtms(1, by = group("dev1", "ghost"))`, lgtms: map[string]projection.LGTM{"w1": lg("")}, have: 1, needed: 1},
		{name: "custom group: not a member", reqs: `lgtms(1, by = group("dev1", "ghost"))`, lgtms: map[string]projection.LGTM{"w2": lg("")}, code: CodeNoLGTM,
			missing: []string{"needs an LGTM (dev1, ghost)"}, needed: 1},
		{name: "custom group: named", reqs: `lgtms(1, by = group("dev1", name = "security"))`, code: CodeNoLGTM, missing: []string{"needs an LGTM (security)"}, needed: 1},
		{name: "custom group: only unknown handles", reqs: `lgtms(1, by = group("ghost"))`, lgtms: map[string]projection.LGTM{"w1": lg("")}, code: CodeNoLGTM,
			missing: []string{"needs an LGTM (ghost)"}, needed: 1, unmeet: true},
		{name: "custom group: a reader member does not count", reqs: `lgtms(1, by = group("reader"))`, lgtms: map[string]projection.LGTM{"rd": lg("")}, code: CodeNoLGTM,
			missing: []string{"needs an LGTM (reader)"}, needed: 1, unmeet: true},

		{name: "reviewers: waiting", reqs: "reviewers()", requested: []string{"dev2"}, code: CodeReviewersPending, missing: []string{"waiting on dev2"}},
		{name: "reviewers: approved", reqs: "reviewers()", requested: []string{"dev2"}, lgtms: map[string]projection.LGTM{"w2": lg("")}, have: 1},
		{name: "reviewers: none requested", reqs: "reviewers()"},

		{name: "any_of: one met", reqs: `any_of(lgtms(2), lgtms(1, by = group("dev3")))`, lgtms: map[string]projection.LGTM{"w3": lg("")}, have: 1},
		{name: "any_of: none met", reqs: `any_of(lgtms(2), lgtms(1, by = group("dev3")))`, lgtms: map[string]projection.LGTM{"w1": lg("")}, code: CodeNoLGTM,
			missing: []string{"needs 1 more LGTM (1 of 2) or needs an LGTM (dev3)"}, have: 1, needed: 2},
		{name: "all_of nested in any_of", reqs: `any_of(lgtms(3), all_of(lgtms(1, by = HUMANS), lgtms(1, by = AGENTS)), reason = "auth")`,
			lgtms: map[string]projection.LGTM{"w1": lg("agent")}, code: CodeNoLGTM,
			missing: []string{"auth: needs 2 more LGTMs (1 of 3) or needs an LGTM (humans)"}, needed: 1},
		{name: "all_of nested in any_of, met", reqs: `any_of(lgtms(3), all_of(lgtms(1, by = HUMANS), lgtms(1, by = AGENTS)))`,
			lgtms: map[string]projection.LGTM{"w1": lg("agent"), "w2": lg("human")}, have: 2},
		{name: "all_of with an owners lgtms is no_lgtm", reqs: `all_of(lgtms(1), lgtms(1, by = OWNERS))`, lgtms: map[string]projection.LGTM{"w1": lg("")}, code: CodeNoLGTM,
			missing: []string{"needs an owner's LGTM"}, needed: 1},

		{name: "block", reqs: `block("Schema queries changed without a migration")`, code: CodePolicyBlocked, missing: []string{"Schema queries changed without a migration"}},
		{name: "warn", reqs: `warn("touches auth"), lgtms(1), warn("big diff")`, lgtms: map[string]projection.LGTM{"w1": lg("")}, have: 1, needed: 1, warnings: []string{"touches auth", "big diff"}},
		{name: "check and signed are other gates'", reqs: `check("build"), signed("CLA.md")`},

		{name: "every unmet listed, in code order", reqs: `reviewers(), lgtms(1, by = HUMANS), block("no"), lgtms(1, by = OWNERS), warn("w")`, requested: []string{"dev2"},
			code: CodePolicyBlocked, ownerNeed: true, needed: 1, warnings: []string{"w"},
			missing: []string{"no", "needs an owner's LGTM", "needs an LGTM (humans)", "waiting on dev2"}},
		{name: "policy change needs an owner on top", reqs: "lgtms(1)", lgtms: map[string]projection.LGTM{"w1": lg("")}, touches: true,
			code: CodeOwnersApproval, ownerNeed: true, missing: []string{"needs an owner's LGTM"}, have: 1, needed: 1},
		{name: "policy change with an owner's LGTM", reqs: "lgtms(1)", lgtms: map[string]projection.LGTM{"boss": lg("")}, touches: true, have: 1, needed: 1},
		{name: "the signed() file is owner-controlled", reqs: `signed("CLA.md")`, files: []string{"CLA.md"}, code: CodeOwnersApproval, ownerNeed: true,
			missing: []string{"needs an owner's LGTM"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := fileWith(t, "", scriptOf(tt.reqs))
			if f.Invalid != nil {
				t.Fatalf("script invalid: %v", f.Invalid)
			}
			rev := &store.Review{ReviewID: "R1", AuthorULID: "author", BaseBranch: "main", BranchName: "fix", ReviewerULIDs: tt.requested}
			in := judgeInput(f, rev, tt.lgtms)
			in.OrgMembers, in.TouchesPolicy = tt.org, touches(tt.touches)
			in.ScriptPaths = func() ([]string, error) { return tt.files, nil }
			st, err := EvaluateApprovals(f, in, writer)
			if err != nil {
				t.Fatal(err)
			}
			if !st.Script || st.Code != tt.code || !reflect.DeepEqual(st.Missing(), tt.missing) || st.LGTMs != tt.have || st.Needed != tt.needed ||
				st.OwnerLGTMNeeded != tt.ownerNeed || !reflect.DeepEqual(st.Warnings, tt.warnings) || st.Unmeetable != tt.unmeet {
				t.Fatalf("status = %+v\nmissing %q\nwant code %q missing %q have %d needed %d ownerNeed %v warnings %q unmeetable %v",
					st, st.Missing(), tt.code, tt.missing, tt.have, tt.needed, tt.ownerNeed, tt.warnings, tt.unmeet)
			}
			if st.Approved() != (tt.code == "") {
				t.Fatalf("Approved = %v with code %q", st.Approved(), st.Code)
			}
		})
	}
}

// An approver whose LGTM doesn't count for a requirement can still give
// one that does: the owner who approved from an agent token can approve
// again as a person, so a review that needs a human's LGTM is not
// unmeetable while they are the only other approver.
// Needs splits Missing into one line per need, its blocks marked.
func TestScriptNeeds(t *testing.T) {
	writer := &Approver{ULID: "author"}
	for _, tt := range []struct {
		name string
		reqs string
		want []Need
	}{
		{"approved", "", nil},
		// A person's LGTM meets lgtms(1) too, so the plain need is left out.
		{"two blocks and an LGTM need another covers", `lgtms(1), block("one"), lgtms(1, by = HUMANS, reason = "agent change"), block("two")`,
			[]Need{{Text: "one", Name: "One", Block: true}, {Text: "two", Name: "Two", Block: true}, {Text: "needs an LGTM (agent change)", Name: "Needs an LGTM", Key: "agent change"}}},
		{"an owner's LGTM covers anyone's", `lgtms(1), lgtms(1, by = OWNERS)`,
			[]Need{{Text: "needs an owner's LGTM", Name: "Needs an owner's LGTM", Groups: []string{"owners"}}}},
		{"two from anyone is more than one from a person", `lgtms(2), lgtms(1, by = HUMANS, reason = "agent change")`,
			[]Need{{Text: "needs 2 more LGTMs (0 of 2)", Name: "Needs 2 more LGTMs", Key: "0 of 2"}, {Text: "needs an LGTM (agent change)", Name: "Needs an LGTM", Key: "agent change"}}},
		{"a need with a reason stays", `lgtms(1, reason = "release"), lgtms(1, by = HUMANS)`,
			[]Need{{Text: "needs an LGTM (release)", Name: "Needs an LGTM", Key: "release"}, {Text: "needs an LGTM (humans)", Name: "Needs an LGTM", Key: "humans"}}},
		{"the same need twice reads once", `lgtms(1), lgtms(1)`,
			[]Need{{Text: "needs an LGTM", Name: "Needs an LGTM"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := fileWith(t, "", scriptOf(tt.reqs))
			rev := &store.Review{ReviewID: "R1", AuthorULID: "author", BaseBranch: "main", BranchName: "fix"}
			in := judgeInput(f, rev, nil)
			in.ScriptPaths = func() ([]string, error) { return nil, nil }
			st, err := EvaluateApprovals(f, in, writer)
			if err != nil {
				t.Fatal(err)
			}
			if got := st.Needs(); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Needs = %+v; want %+v", got, tt.want)
			}
		})
	}
	invalid := ApprovalStatus{Code: CodePolicyInvalid, Unmet: []UnmetRequirement{{Code: CodePolicyBlocked, Phrase: "x"}}}
	if got := invalid.Needs(); !reflect.DeepEqual(got, []Need{{Text: "the landing policy is invalid", Name: "Landing policy invalid", Key: PolicyPath}}) {
		t.Fatalf("invalid Needs = %+v", got)
	}
	failed := ApprovalStatus{Code: CodePolicyInvalid, ScriptFailed: true, Invalid: `.gitstack/policy.star:15:35: key "Ticket" not in dict`}
	if got := failed.Needs(); !reflect.DeepEqual(got, []Need{{Text: `the landing policy fails: .gitstack/policy.star:15:35: key "Ticket" not in dict`, Name: "Landing policy broken"}}) {
		t.Fatalf("failed script Needs = %+v", got)
	}
}

// A need splits into a name and what it is about for a short listing, and
// a block's path and detail, or where a script fails, ride along.
func TestScriptNeedNames(t *testing.T) {
	writer := &Approver{ULID: "author"}
	f := fileWith(t, "", scriptOf(`block("Migration edited", path = "db/migrations/0001_init.sql", detail = "Migrations are append-only."), lgtms(1, by = HUMANS, reason = "agent change"), warn("TODO added", path = "cmd/x.go")`))
	rev := &store.Review{ReviewID: "R1", AuthorULID: "author", BaseBranch: "main", BranchName: "fix"}
	in := judgeInput(f, rev, nil)
	in.ScriptPaths = func() ([]string, error) { return nil, nil }
	st, err := EvaluateApprovals(f, in, writer)
	if err != nil {
		t.Fatal(err)
	}
	want := []Need{
		{Text: "Migration edited: db/migrations/0001_init.sql", Name: "Migration edited", Key: "db/migrations/0001_init.sql", Detail: "Migrations are append-only.", Block: true},
		{Text: "needs an LGTM (agent change)", Name: "Needs an LGTM", Key: "agent change"},
	}
	if got := st.Needs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Needs = %+v\nwant %+v", got, want)
	}
	if !reflect.DeepEqual(st.WarnNeeds, []Need{{Text: "TODO added: cmd/x.go", Name: "TODO added", Key: "cmd/x.go"}}) || !reflect.DeepEqual(st.Warnings, []string{"TODO added: cmd/x.go"}) {
		t.Fatalf("warnings = %q %+v", st.Warnings, st.WarnNeeds)
	}

	src := []byte("def review(r):\n    ticket = r.commits[0].trailers[\"Ticket\"]\n    return []\n")
	_, runErr := policyscript.Run(context.Background(), src, policyscript.Input{ID: "R1", Change: policyscript.Change{Commits: []policyscript.Commit{{Subject: "x", Trailers: map[string][]string{}}}}})
	if runErr == nil {
		t.Fatal("the script ran")
	}
	broken := ApprovalStatus{Code: CodePolicyInvalid, ScriptFailed: true, Invalid: runErr.Error(), InvalidErr: runErr}
	n := broken.Needs()[0]
	if n.Name != "Landing policy broken" || !strings.HasPrefix(n.Key, ".gitstack/policy.star:2:") || !strings.Contains(n.Detail, "Ticket") ||
		n.Source == nil || n.Source.Line != 2 || !n.Source.Base || n.Source.Text != `    ticket = r.commits[0].trailers["Ticket"]` {
		t.Fatalf("broken policy need = %+v source %+v", n, n.Source)
	}
	self := selfCheck(runErr).asNeed()
	if self.Name != "Policy script fails" || !self.Block || self.Source == nil || self.Source.Base {
		t.Fatalf("self-check need = %+v", self)
	}
}

// A script that returns hundreds of blocks or warnings lists 20 of each;
// the last line counts the rest, and is a block if a block is among them.
func TestScriptListsAtMostTwenty(t *testing.T) {
	unmet := func(blocks, lgtms int) []UnmetRequirement {
		var out []UnmetRequirement
		for i := range blocks {
			out = append(out, UnmetRequirement{Code: CodePolicyBlocked, Phrase: fmt.Sprintf("block %d", i)})
		}
		for i := range lgtms {
			out = append(out, UnmetRequirement{Code: CodeNoLGTM, Phrase: fmt.Sprintf("lgtm %d", i)})
		}
		return out
	}
	for _, tt := range []struct {
		name          string
		blocks, lgtms int
		last          Need
	}{
		{"blocks past the cap", 25, 2, Need{Text: "and 8 more", Name: "8 more", Block: true}},
		{"only LGTM needs past the cap", 19, 5, Need{Text: "and 5 more", Name: "5 more"}},
		{"20 fit", 18, 2, Need{Text: "lgtm 1", Name: "Lgtm 1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st := ApprovalStatus{Code: CodePolicyBlocked, Script: true, Unmet: unmet(tt.blocks, tt.lgtms)}
			got := st.Needs()
			if len(got) != maxListed || !reflect.DeepEqual(got[maxListed-1], tt.last) {
				t.Fatalf("Needs = %d lines ending %+v; want %d ending %+v", len(got), got[len(got)-1], maxListed, tt.last)
			}
			if !reflect.DeepEqual(got[0], Need{Text: "block 0", Name: "Block 0", Block: true}) {
				t.Fatalf("first need = %+v", got[0])
			}
		})
	}
	var res policyscript.Result
	for i := range 30 {
		res.Requirements = append(res.Requirements, policyscript.Requirement{Kind: policyscript.KindWarn, Message: fmt.Sprintf("w%d", i)})
	}
	if w, ns := warnings(res); len(w) != maxListed || w[maxListed-1] != "and 11 more warnings" || ns[maxListed-1].Name != "11 more warnings" {
		t.Fatalf("warnings = %q", w)
	}
}

func TestScriptUnmeetableCountsUncountedLGTMs(t *testing.T) {
	repo := &registry.Repo{OwnerULID: "owner", WriteCollabs: []string{"author"}}
	for _, tt := range []struct {
		name   string
		reqs   string
		lgtm   projection.LGTM
		unmeet bool
	}{
		{"an agent's LGTM, HUMANS asked", "lgtms(1, by = HUMANS)", lg("agent"), false},
		{"a person's LGTM, AGENTS asked", "lgtms(1, by = AGENTS)", lg("human"), false},
		{"a counted LGTM, a second asked", "lgtms(2)", lg("human"), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := fileWith(t, "", scriptOf(tt.reqs))
			rev := &store.Review{ReviewID: "R1", AuthorULID: "author", BaseBranch: "main", BranchName: "fix"}
			in := judgeInput(f, rev, map[string]projection.LGTM{"owner": tt.lgtm})
			in.Repo = repo
			in.ScriptPaths = func() ([]string, error) { return nil, nil }
			st, err := EvaluateApprovals(f, in, &Approver{ULID: "author"})
			if err != nil {
				t.Fatal(err)
			}
			if st.Approved() || st.Unmeetable != tt.unmeet {
				t.Fatalf("approved %v unmeetable %v; want unapproved, unmeetable %v (%+v)", st.Approved(), st.Unmeetable, tt.unmeet, st)
			}
		})
	}
}

func TestScriptStatusText(t *testing.T) {
	f := fileWith(t, "", scriptOf(`lgtms(1, by = HUMANS), reviewers(), warn("big")`))
	rev := &store.Review{ReviewID: "R1", AuthorULID: "author", ReviewerULIDs: []string{"dev2"}}
	st, err := EvaluateApprovals(f, judgeInput(f, rev, map[string]projection.LGTM{"w1": lg("agent")}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := st.Message(), "needs an LGTM (humans); waiting on dev2"; got != want {
		t.Errorf("Message = %q, want %q", got, want)
	}
	if got, want := st.RequiredAction(), "ask a writer or owner to lgtm"; got != want {
		t.Errorf("RequiredAction = %q, want %q", got, want)
	}
	d := st.Details()
	if d["requirement"] != "lgtms(1, by = HUMANS)" || !reflect.DeepEqual(d["warnings"], []string{"big"}) || d["lgtms"] != 0 || d["lgtms_needed"] != 1 {
		t.Errorf("Details = %v", d)
	}
	if st.Rule != "humans" {
		t.Errorf("Rule = %q, want the requirement's label", st.Rule)
	}

	// A policy change leads with the owner-controlled refusal.
	in := judgeInput(f, rev, map[string]projection.LGTM{"w1": lg(""), "w2": lg("")})
	in.TouchesPolicy = touches(true)
	st, _ = EvaluateApprovals(f, in, nil)
	if got, want := st.Message(), "changes to owner-controlled .gitstack policy require an owner LGTM"; got != want || st.RequiredAction() != "ask a repo owner to lgtm" {
		t.Errorf("Message = %q (action %q), want %q", got, st.RequiredAction(), want)
	}

	// A block leads, and is what to fix.
	f = fileWith(t, "", scriptOf(`block("no migration"), lgtms(1)`))
	st, _ = EvaluateApprovals(f, judgeInput(f, rev, nil), nil)
	if st.Code != CodePolicyBlocked || st.Message() != "no migration; needs an LGTM" ||
		st.RequiredAction() != "change the review so the landing policy no longer blocks it" || st.Details()["requirement"] != `block("no migration")` {
		t.Errorf("block: code %q message %q action %q details %v", st.Code, st.Message(), st.RequiredAction(), st.Details())
	}
}

// An unknown pull request pusher means no LGTM counts, under a script too.
func TestEvaluateApprovalsScriptUnknownPusher(t *testing.T) {
	f := fileWith(t, "", scriptOf("lgtms(1)"))
	rev := prReview(prPatchset(1, store.PatchsetKindInitial, refs.SystemULID, 0))
	st, err := EvaluateApprovals(f, judgeInput(f, rev, map[string]projection.LGTM{"w1": lg("")}), nil)
	if err != nil || st.Code != CodeNoLGTM || !st.UnknownPusher || !st.Unmeetable || !reflect.DeepEqual(st.Missing(), []string{unknownPusherPhrase}) {
		t.Fatalf("status = %+v, %v", st, err)
	}
}

func TestEvaluateApprovalsScriptBypass(t *testing.T) {
	writer, owner := &Approver{ULID: "author"}, &Approver{ULID: "owner"}
	admin := &Approver{ULID: "someone", IsAdmin: true}
	rev := &store.Review{ReviewID: "R1", AuthorULID: "author"}
	for _, tt := range []struct {
		name     string
		off      bool
		caller   *Approver
		bypassed bool
		code     string
	}{
		{name: "owner bypasses", caller: owner, bypassed: true},
		{name: "site admin bypasses", off: true, caller: admin, bypassed: true},
		{name: "owner judged with OWNERS_BYPASS = False", off: true, caller: owner, code: CodePolicyBlocked},
		{name: "writer judged", caller: writer, code: CodePolicyBlocked},
		{name: "automerge never bypasses", caller: nil, code: CodePolicyBlocked},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := fileWith(t, "", scriptOf(`block("no"), warn("w")`))
			in := scripted(f, judgeInput(f, rev, nil), tt.off)
			in.NewScript = func() (policyscript.Result, bool, error) { return policyscript.Result{}, true, errors.New("broken") }
			st, err := EvaluateApprovals(f, in, tt.caller)
			if err != nil || st.Bypassed != tt.bypassed || st.Code != tt.code || !reflect.DeepEqual(st.Warnings, []string{"w"}) {
				t.Fatalf("status = %+v, %v; want bypassed %v code %q and the warning", st, err, tt.bypassed, tt.code)
			}
		})
	}
}

func TestEvaluateApprovalsScriptErrors(t *testing.T) {
	writer, owner := &Approver{ULID: "author"}, &Approver{ULID: "owner"}
	broken := "def review(r):\n    return [lgtms(r.nope)]\n"
	uncompiled := "def review(r)\n"
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tt := range []struct {
		name     string
		toml     string
		script   string
		run      func(File, *store.Review) func() (policyscript.Result, error)
		caller   *Approver
		fix      bool
		branch   string
		origin   string
		code     string
		invalid  string
		bypassed bool
	}{
		{name: "runtime error refuses a writer", script: broken, caller: writer, code: CodePolicyInvalid, invalid: policyscript.Path + ":2:"},
		{name: "runtime error refuses a writer whose land fixes it", script: broken, caller: writer, fix: true, code: CodePolicyInvalid, invalid: policyscript.Path + ":2:"},
		{name: "runtime error refuses automerge", script: broken, caller: nil, code: CodePolicyInvalid, invalid: "has no .nope field"},
		{name: "runtime error refuses automerge landing a fix", script: broken, caller: nil, fix: true, code: CodePolicyInvalid, invalid: "has no .nope field"},
		{name: "runtime error: the owner bypass does not skip it", script: broken, caller: owner, code: CodePolicyInvalid, invalid: "has no .nope field"},
		{name: "runtime error: the owner's land that does not fix it", script: broken, caller: owner, code: CodePolicyInvalid, invalid: "has no .nope field"},
		{name: "runtime error: a site admin's land that does not fix it", script: broken, caller: &Approver{ULID: "someone", IsAdmin: true}, code: CodePolicyInvalid, invalid: "has no .nope field"},
		{name: "runtime error: the owner lands the fix under the defaults", script: broken, caller: owner, fix: true, bypassed: true},
		{name: "runtime error: a site admin lands the fix", script: broken, caller: &Approver{ULID: "someone", IsAdmin: true}, fix: true, bypassed: true},
		{name: "runtime error: no fix through a lane", script: broken, caller: owner, fix: true, branch: "@01CONTRIB/fix", code: CodePolicyInvalid, invalid: "has no .nope field"},
		{name: "runtime error: no fix through a pull request's review", script: broken, caller: owner, fix: true, origin: prOrigin, code: CodePolicyInvalid, invalid: "has no .nope field"},
		{name: "two agreements are invalid", script: scriptOf(`signed("A.md"), signed("B.md")`), caller: writer, code: CodePolicyInvalid, invalid: `signed("A.md") and signed("B.md")`},
		{name: "the same agreement twice is fine", script: scriptOf(`signed("A.md"), signed("A.md")`), caller: writer},
		{name: "a canceled run is unavailable", script: scriptOf("lgtms(1)"), caller: writer, code: CodePolicyUnavailable,
			run: func(f File, rev *store.Review) func() (policyscript.Result, error) {
				return func() (policyscript.Result, error) {
					return ScriptRequirements(canceledCtx, f, ScriptInput(rev, policyscript.Change{Commits: []policyscript.Commit{{SHA: "canceled"}}}, nil, nil))
				}
			}},
		{name: "a canceled run is unavailable to the owner too", script: scriptOf("lgtms(1)"), caller: owner, code: CodePolicyUnavailable,
			run: func(File, *store.Review) func() (policyscript.Result, error) {
				return func() (policyscript.Result, error) { return policyscript.Result{}, context.DeadlineExceeded }
			}},
		{name: "no script result is unavailable", script: scriptOf("lgtms(1)"), caller: writer, code: CodePolicyUnavailable,
			run: func(File, *store.Review) func() (policyscript.Result, error) { return nil }},
		// A compile error takes the runtime error's rule.
		{name: "compile error refuses a writer", script: uncompiled, caller: writer, code: CodePolicyInvalid, invalid: policyscript.Path + ":2:1: got newline"},
		{name: "compile error refuses a writer whose land fixes it", script: uncompiled, caller: writer, fix: true, code: CodePolicyInvalid, invalid: "got newline"},
		{name: "compile error refuses automerge", script: uncompiled, caller: nil, code: CodePolicyInvalid, invalid: "got newline"},
		{name: "compile error refuses automerge landing a fix", script: uncompiled, caller: nil, fix: true, code: CodePolicyInvalid, invalid: "got newline"},
		{name: "compile error: the owner bypass does not skip it", script: uncompiled, caller: owner, code: CodePolicyInvalid, invalid: "got newline"},
		{name: "compile error: the owner's land that does not fix it", script: uncompiled, caller: owner, code: CodePolicyInvalid, invalid: "got newline"},
		{name: "compile error: a site admin's land that does not fix it", script: uncompiled, caller: &Approver{ULID: "someone", IsAdmin: true}, code: CodePolicyInvalid, invalid: "got newline"},
		{name: "compile error: the owner lands the fix under the defaults", script: uncompiled, caller: owner, fix: true, bypassed: true},
		{name: "compile error: a site admin lands the fix", script: uncompiled, caller: &Approver{ULID: "someone", IsAdmin: true}, fix: true, bypassed: true},
		{name: "compile error: no fix through a lane", script: uncompiled, caller: owner, fix: true, branch: "@01CONTRIB/fix", code: CodePolicyInvalid, invalid: "got newline"},
		{name: "compile error: no fix through a pull request's review", script: uncompiled, caller: owner, fix: true, origin: prOrigin, code: CodePolicyInvalid, invalid: "got newline"},
		{name: "top-level runtime error refuses the owner", script: "X = 1 // 0\ndef review(r):\n    return []\n", caller: owner, code: CodePolicyInvalid, invalid: policyscript.Path + ":1:7: floored division by zero"},
		// A retired key in policy.toml is policy.toml's mistake: the owner
		// lands under the defaults as before.
		{name: "a rule beside the script: the owner lands", toml: "[approvals]\nmin_lgtms = 1\n", script: scriptOf("lgtms(1)"), caller: owner, bypassed: true},
		{name: "a rule beside the script refuses a writer", toml: "[approvals]\nmin_lgtms = 1\n", script: scriptOf("lgtms(1)"), caller: writer, code: CodePolicyInvalid, invalid: "approvals.min_lgtms is retired"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := fileWith(t, tt.toml, tt.script)
			rev := &store.Review{ReviewID: "R1", AuthorULID: "author", BranchName: tt.branch, Origin: tt.origin}
			in := judgeInput(f, rev, nil)
			in.ScriptPaths = func() ([]string, error) { return []string{"main.go"}, nil }
			in.ScriptFix = tt.fix
			if tt.run != nil {
				in.Script = tt.run(f, rev)
			}
			st, err := EvaluateApprovals(f, in, tt.caller)
			if err != nil || st.Code != tt.code || st.Bypassed != tt.bypassed || !strings.Contains(st.Invalid, tt.invalid) {
				t.Fatalf("status = %+v, %v; want code %q bypassed %v invalid %q", st, err, tt.code, tt.bypassed, tt.invalid)
			}
			scriptFails := tt.code == CodePolicyInvalid && !strings.HasPrefix(tt.name, "a rule beside") && !strings.HasPrefix(tt.name, "two agreements")
			if scriptFails && (!st.ScriptFailed || st.RequiredAction() != "ask a repo owner to land a fix to "+policyscript.Path || !strings.Contains(st.Message(), "only a repo owner's land that changes "+policyscript.Path)) {
				t.Fatalf("ScriptFailed = %v, message %q", st.ScriptFailed, st.Message())
			}
		})
	}
}

// Decision 10: a review whose own new policy.star fails is blocked, under
// a base with or without a script.
func TestEvaluateApprovalsSelfCheck(t *testing.T) {
	writer, owner := &Approver{ULID: "author"}, &Approver{ULID: "owner"}
	rev := &store.Review{ReviewID: "R1", AuthorULID: "author"}
	fails := func() (policyscript.Result, bool, error) {
		return policyscript.Result{}, true, &policyscript.Error{Pos: "3:7", Msg: "undefined: f"}
	}
	for _, tt := range []struct {
		name    string
		file    File
		lgtms   map[string]projection.LGTM
		caller  *Approver
		newRun  func() (policyscript.Result, bool, error)
		code    string
		missing []string
	}{
		{name: "no script at the base", file: DefaultFile(), caller: writer, newRun: fails, code: CodePolicyBlocked,
			missing: []string{"this review's policy.star fails: .gitstack/policy.star:3:7: undefined: f"}},
		{name: "with a script at the base", file: fileWith(t, "", scriptOf("lgtms(1)")), caller: writer, newRun: fails, code: CodePolicyBlocked,
			missing: []string{"this review's policy.star fails: .gitstack/policy.star:3:7: undefined: f", "needs an LGTM"}},
		{name: "the review does not change it", file: DefaultFile(), caller: writer,
			newRun: func() (policyscript.Result, bool, error) { return policyscript.Result{}, false, errors.New("unused") }},
		{name: "the new script runs", file: DefaultFile(), caller: writer,
			newRun: func() (policyscript.Result, bool, error) { return policyscript.Result{}, true, nil }},
		{name: "the owner bypasses it", file: DefaultFile(), caller: owner, newRun: fails},
		{name: "a canceled self-check is unavailable", file: DefaultFile(), caller: writer, code: CodePolicyUnavailable, missing: []string{"can't read the landing policy, try again"},
			newRun: func() (policyscript.Result, bool, error) { return policyscript.Result{}, true, context.Canceled }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in := judgeInput(tt.file, rev, tt.lgtms)
			in.NewScript = tt.newRun
			st, err := EvaluateApprovals(tt.file, in, tt.caller)
			if err != nil || st.Code != tt.code || !reflect.DeepEqual(st.Missing(), tt.missing) {
				t.Fatalf("status = %+v, %v (missing %q); want code %q missing %q", st, err, st.Missing(), tt.code, tt.missing)
			}
			if tt.code == CodePolicyBlocked {
				if st.RequiredAction() != "fix the review's "+policyscript.Path || st.Message() != strings.Join(tt.missing, "; ") {
					t.Fatalf("action %q message %q", st.RequiredAction(), st.Message())
				}
			}
		})
	}
}

// Without a script the judge never asks for one.
func TestEvaluateApprovalsNoScriptIgnoresScriptInput(t *testing.T) {
	f := DefaultFile()
	in := ApprovalInput{Repo: approvalsRepo, Review: &store.Review{ReviewID: "R1", AuthorULID: "author"}, LGTMs: lgtms("w1"),
		Script: func() (policyscript.Result, error) {
			t.Fatal("Script called without a script")
			return policyscript.Result{}, nil
		}}
	st, err := EvaluateApprovals(f, in, nil)
	if err != nil || !st.Approved() || st.Script || st.Unmet != nil || st.Warnings != nil {
		t.Fatalf("status = %+v, %v", st, err)
	}
	if _, ok := st.Details()["requirement"]; ok {
		t.Fatalf("Details = %v", st.Details())
	}
}

func TestScriptRequirementsNoScript(t *testing.T) {
	// The concurrency bound is policyscript's (TestEvaluatorConcurrencyLimit).
	if res, err := ScriptRequirements(context.Background(), DefaultFile(), policyscript.Input{ID: "R1"}); err != nil || res.Requirements != nil {
		t.Fatalf("no script = %+v, %v", res, err)
	}
}

func TestScriptInput(t *testing.T) {
	rev := &store.Review{
		ReviewID: "R12", Title: "Fix it", BaseBranch: "main", BranchName: "@dev1/fix", AuthorULID: "w1",
		Patchsets: []store.Patchset{
			{Num: 1, Kind: store.PatchsetKindInitial, PushedByULID: "w1"},
			{Num: 2, Kind: store.PatchsetKindFastForward, PushedByULID: "w2", PushedByAgent: true},
			{Num: 3, Kind: store.PatchsetKindRebase, PushedByULID: "w3", PushedByAgent: true},
			{Num: 4, Kind: store.PatchsetKindFastForward, PushedByULID: "w3", BranchPushID: AbandonAbsorbPushIDPrefix + "R11", PushedByAgent: true},
		},
	}
	change := policyscript.Change{Files: []policyscript.File{{Path: "a.go", Status: policyscript.StatusAdded}}}
	got := ScriptInput(rev, change, []string{"ghost-ulid"}, resolveTest)
	want := policyscript.Input{
		ID: "R12", Title: "Fix it", Base: "main", Branch: "@dev1/fix", IsLane: true, Agent: true,
		Author:  policyscript.Author{Handle: "dev1"},
		Authors: []policyscript.Author{{Handle: "dev1"}, {}, {Handle: "dev2", Agent: true}},
		Change:  change,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ScriptInput =\n%+v\nwant\n%+v", got, want)
	}
	// A rebase or an absorb pushed with an agent token wrote nothing.
	rev.Patchsets = []store.Patchset{rev.Patchsets[0], rev.Patchsets[2], rev.Patchsets[3]}
	if got := ScriptInput(rev, change, nil, nil); got.Agent || got.Author.Handle != "" || got.IsLane != refs.IsLaneKey(rev.BranchName) {
		t.Fatalf("ScriptInput = %+v", got)
	}
}

func TestRequiredChecksAndSignedPath(t *testing.T) {
	res := policyscript.Result{Requirements: []policyscript.Requirement{
		{Kind: policyscript.KindCheck, Name: "build"},
		{Kind: policyscript.KindLGTMs, N: 1},
		{Kind: policyscript.KindSigned, Name: "CLA.md"},
		{Kind: policyscript.KindCheck, Name: "lint"},
		{Kind: policyscript.KindCheck, Name: "build"},
	}}
	if got := RequiredChecks(res); !reflect.DeepEqual(got, []string{"build", "lint"}) {
		t.Errorf("RequiredChecks = %q", got)
	}
	if got := SignedPath(res); got != "CLA.md" {
		t.Errorf("SignedPath = %q", got)
	}
	if RequiredChecks(policyscript.Result{}) != nil || SignedPath(policyscript.Result{}) != "" {
		t.Error("an empty result asks for checks or an agreement")
	}
}

// TestNeedGroups: an LGTM need names the owners and named groups it asks
// LGTMs of, and the owner rule names the owners; a need any approver can
// meet, and a block, name none.
func TestNeedGroups(t *testing.T) {
	sec := policyscript.Group{Name: "security", Handles: []string{"eve"}}
	owners := policyscript.Group{Builtin: policyscript.GroupOwners}
	writers := policyscript.Group{Builtin: policyscript.GroupWriters}
	for _, tt := range []struct {
		name string
		u    UnmetRequirement
		want []string
	}{
		{"named group", UnmetRequirement{Code: CodeNoLGTM, Requirement: &policyscript.Requirement{Kind: policyscript.KindLGTMs, N: 1, By: []policyscript.Group{sec}}}, []string{"security"}},
		{"owners and a group", UnmetRequirement{Code: CodeNoLGTM, Requirement: &policyscript.Requirement{Kind: policyscript.KindLGTMs, N: 1, By: []policyscript.Group{owners, sec}}}, []string{"owners", "security"}},
		{"writers", UnmetRequirement{Code: CodeNoLGTM, Requirement: &policyscript.Requirement{Kind: policyscript.KindLGTMs, N: 1, By: []policyscript.Group{writers}}}, nil},
		{"owner rule", UnmetRequirement{Code: CodeOwnersApproval}, []string{"owners"}},
		{"block", UnmetRequirement{Code: CodePolicyBlocked, Requirement: &policyscript.Requirement{Kind: policyscript.KindBlock, Message: "no"}}, nil},
	} {
		if got := tt.u.asNeed().Groups; !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: Groups = %v; want %v", tt.name, got, tt.want)
		}
	}
	if got := (ApprovalStatus{Code: CodeOwnersApproval, OwnerLGTMNeeded: true}).needs(); len(got) != 1 || !reflect.DeepEqual(got[0].Groups, []string{"owners"}) {
		t.Errorf("policy.toml owner need = %+v; want the owners", got)
	}
}
