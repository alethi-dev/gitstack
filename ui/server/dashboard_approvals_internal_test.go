package server

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

// withPolicy sets the facts' landing policy to a policy.star whose
// review(r) returns reqs, run on an empty change for each review. off
// makes its result read OWNERS_BYPASS = False, as the engine reads it.
func withPolicy(st dashboardRepoState, reqs string, off bool) dashboardRepoState {
	f := reviewpolicy.FileFromConfig(map[string][]byte{policyscript.Path: []byte("def review(r):\n    return [" + reqs + "]\n")}, st.Rec)
	st.Facts.Landing = &f
	resolve, prAuthors := st.ResolveUser, st.PRAuthors
	st.Scripts = func(rv *store.Review) reviewpolicy.ScriptFns {
		change := func() (reviewpolicy.ReviewChange, error) { return reviewpolicy.ReviewChange{}, nil }
		fns := reviewpolicy.ScriptFuncs(context.Background(), f, rv, change, func() []string { return prAuthors[rv.ReviewID] }, resolve, nil)
		if off {
			inner := fns.Script
			fns.Script = func() (policyscript.Result, error) {
				res, err := inner()
				res.OwnersBypass = new(bool)
				return res, err
			}
		}
		return fns
	}
	return st
}

func TestEvaluateDashboardRepoFollowsApprovalPolicy(t *testing.T) {
	t.Parallel()
	alice := &users.User{ULID: qAlice, Handle: "alice"}
	bob := &users.User{ULID: qBob, Handle: "bob"}
	carol := &users.User{ULID: qCarol, Handle: "carol"}
	bobStack := func() dashboardRepoState {
		rec := qrepo()
		rec.WriteCollabs = append(rec.WriteCollabs, qCarol)
		st := qstate(rec, stackFacts{Branch: "feat", Reviews: []*store.Review{qreview("R1", "feat", 1, qBob)}})
		st.LGTM["R1"] = map[string]projection.LGTM{qCarol: qactive(1)}
		return st
	}

	// No file: the default needs no LGTM, so bob's unreviewed stack is ready.
	none := bobStack()
	none.Facts.Landing = nil
	delete(none.LGTM, "R1")
	_, stacks := evaluateDashboardRepo(bob, none, qhandle, queueNow)
	if len(stacks) != 1 || !stacks[0].Ready || stacks[0].Approved != 1 || stacks[0].Approval != "" {
		t.Fatalf("no file = %+v; want ready and approved", stacks)
	}

	// lgtms(1): one LGTM makes bob's stack ready.
	_, stacks = evaluateDashboardRepo(bob, bobStack(), qhandle, queueNow)
	if len(stacks) != 1 || !stacks[0].Ready || stacks[0].Approved != 1 || stacks[0].Approval != "" {
		t.Fatalf("lgtms(1) = %+v; want ready and approved", stacks)
	}

	// lgtms(2): one LGTM is not enough, and the stack says why.
	two := withPolicy(bobStack(), "lgtms(2)", false)
	items, stacks := evaluateDashboardRepo(bob, two, qhandle, queueNow)
	v := stacks[0]
	if v.Ready || v.Approved != 0 || v.Approval != "R1: needs 1 more LGTM (1 of 2)" || v.ApprovalShort != "Needs 1 more LGTM" {
		t.Fatalf("lgtms(2) = %+v; want blocked with the reason", v)
	}
	for _, it := range items {
		if it.Reason == reasonLand {
			t.Fatalf("queue offers a land the policy refuses: %+v", it)
		}
	}
	if v.Entries[0].HasLGTM || v.Entries[0].Approval != "needs 1 more LGTM (1 of 2)" {
		t.Fatalf("entry = %+v; want unapproved with the reason", v.Entries[0])
	}
	if got := stackOpenStatus(v); got != views.StacksStatusNeedsLGTM {
		t.Fatalf("stacks status = %q; want %q", got, views.StacksStatusNeedsLGTM)
	}

	// The owner still lands under the default bypass...
	own := withPolicy(qstate(qrepo(), stackFacts{Branch: "mine", Reviews: []*store.Review{qreview("R2", "mine", 1, qAlice)}}),
		"lgtms(1)", false)
	items, _ = evaluateDashboardRepo(alice, own, qhandle, queueNow)
	if len(items) != 1 || items[0].Reason != reasonLand {
		t.Fatalf("owner with bypass queue = %v; want a land card", renderQueue(items))
	}
	// ...but not with OWNERS_BYPASS = False.
	strict := withPolicy(qstate(qrepo(), stackFacts{Branch: "mine", Reviews: []*store.Review{qreview("R2", "mine", 1, qAlice)}}),
		"lgtms(1)", true)
	items, stacks = evaluateDashboardRepo(alice, strict, qhandle, queueNow)
	if len(items) != 0 || stacks[0].Ready {
		t.Fatalf("owner without bypass = %v %+v; want nothing to land", renderQueue(items), stacks[0])
	}

	// Requested reviewers gate when required; the stack names who.
	req := bobStack()
	req.Facts.Stacks[0].Reviews[0].ReviewerULIDs = []string{"alice"}
	req.ResolveUser = func(entry string) (string, string, bool) {
		if entry == "alice" {
			return qAlice, "alice", true
		}
		return "", "", false
	}
	req = withPolicy(req, "lgtms(1), reviewers()", false)
	_, stacks = evaluateDashboardRepo(carol, req, qhandle, queueNow)
	if stacks[0].Ready || stacks[0].ApprovalShort != "Waiting on alice" {
		t.Fatalf("requested reviewer pending = %+v; want waiting on alice", stacks[0])
	}
}

// The owner's own policy change needs an owner's LGTM no one else can give,
// but the owner bypass lets them land it: their stack reads ready once checks
// pass, and until then waits on checks, never on the LGTM. A writer viewing
// it still sees what it needs.
func TestEvaluateDashboardRepoOwnerBypassesOwnerLGTM(t *testing.T) {
	t.Parallel()
	alice := &users.User{ULID: qAlice, Handle: "alice"}
	bob := &users.User{ULID: qBob, Handle: "bob"}
	st := qstate(qrepo(), stackFacts{Branch: "policy", Reviews: []*store.Review{qreview("R4", "policy", 1, qAlice)}})
	def := reviewpolicy.DefaultFile()
	st.Facts.Landing = &def
	st.Facts.TouchesPolicy = map[string]bool{"R4": true}
	st.Facts.Policy = checkpolicy.Policy{Enabled: true, Required: []string{"build"}}

	// No checks reported yet.
	_, stacks := evaluateDashboardRepo(alice, st, qhandle, queueNow)
	v := stacks[0]
	if !v.Bypass || v.Ready || v.ApprovalShort != "Needs owner LGTM" {
		t.Fatalf("owner, checks missing = %+v; want a bypass, not ready", v)
	}
	if got := stackOpenStatus(v); got != views.StacksStatusChecks {
		t.Fatalf("owner, checks missing: status = %q; want %q", got, views.StacksStatusChecks)
	}
	if stackBlocked(v) {
		t.Fatalf("owner, checks missing: blocked; want only waiting on checks")
	}
	if got := dashboardIdleDetail(v); got != "no reviewer yet · R4: needs an owner's LGTM" {
		t.Fatalf("owner, checks missing: detail = %q; want the requirement, as everyone reads it", got)
	}

	// Checks pass: the owner can land it.
	st.Checks[reviewTip(st.Facts.Stacks[0].Reviews[0])] = githubinbound.Neutral([]githubinbound.Check{qsuccess("build")})
	items, stacks := evaluateDashboardRepo(alice, st, qhandle, queueNow)
	if !stacks[0].Ready || stackOpenStatus(stacks[0]) != views.StacksStatusReady {
		t.Fatalf("owner, checks green = %+v; want ready", stacks[0])
	}
	if len(items) != 1 || items[0].Reason != reasonLand {
		t.Fatalf("owner, checks green queue = %v; want a land card", renderQueue(items))
	}

	// bob is not an owner: no bypass, and the stack needs its owner LGTM.
	_, stacks = evaluateDashboardRepo(bob, st, qhandle, queueNow)
	if stacks[0].Bypass || stacks[0].Ready || stackOpenStatus(stacks[0]) != views.StacksStatusNeedsLGTM || !stackBlocked(stacks[0]) {
		t.Fatalf("writer = %+v; want Needs LGTM, blocked", stacks[0])
	}
}

// A git failure behind the facts fails toward blocked: an unreadable policy
// leaves every review unapproved (policy_unavailable) with checks that can't
// pass, and a failed policy-file diff (which the git side reports as
// touching one) needs an owner's LGTM. Such facts are not cached.
func TestRepoFactsFromFailsTowardBlocked(t *testing.T) {
	t.Parallel()
	rv := qreview("R1", "feat", 1, qBob)
	facts := repoFactsFrom(gitserver.RepoFacts{
		OpenReviews:   []gitserver.ReviewRecord{{Review: *rv}},
		ConfigErr:     errors.New("read landing policy: boom"),
		TouchesConfig: map[string]bool{"R1": true},
		Partial:       true,
	}, qrepo())
	if facts.Landing == nil || facts.Landing.Unavailable == nil || !facts.Policy.Enabled || !facts.TouchesPolicy["R1"] || !facts.landingDegraded {
		t.Fatalf("facts = %+v; want unavailable policy, checks on, R1 touching, not cacheable", facts)
	}
	st := qstate(qrepo(), facts.Stacks...)
	st.Facts = facts
	st.LGTM["R1"] = map[string]projection.LGTM{qAlice: qactive(1)}
	_, stacks := evaluateDashboardRepo(&users.User{ULID: qBob, Handle: "bob"}, st, qhandle, queueNow)
	if len(stacks) != 1 || stacks[0].Ready || stacks[0].Approved != 0 || stacks[0].ApprovalShort != "Policy unavailable" {
		t.Fatalf("stack = %+v; want not approved, Policy unavailable", stacks)
	}
	if e := stacks[0].Entries[0]; e.HasLGTM || e.Approval != "can't read the landing policy, try again" {
		t.Fatalf("entry = %+v; want unapproved with the reason", e)
	}
}

// The plain "needs an LGTM" is left to the LGTM icon, but one a labeled
// lgtms requirement asks for names the label, so the note shows it.
func TestApprovalNoteLabeledRequirement(t *testing.T) {
	t.Parallel()
	unmet := func(phrase string) []reviewpolicy.UnmetRequirement {
		return []reviewpolicy.UnmetRequirement{{Code: reviewpolicy.CodeNoLGTM, Phrase: phrase}}
	}
	plain := reviewpolicy.ApprovalStatus{Code: reviewpolicy.CodeNoLGTM, Needed: 1, Script: true, Unmet: unmet("needs an LGTM")}
	if got := approvalNote(plain); got != "" {
		t.Fatalf("plain note = %q; want none", got)
	}
	labeled := reviewpolicy.ApprovalStatus{Code: reviewpolicy.CodeNoLGTM, Needed: 1, Rule: "src", Script: true, Unmet: unmet("needs an LGTM (src)")}
	if got := approvalNote(labeled); got != "needs an LGTM (src)" {
		t.Fatalf("labeled note = %q", got)
	}
}

// A pull request whose pusher GitStack can't name takes no LGTM, which
// the LGTM icon can't say: the note and the status column do.
func TestApprovalNoteUnknownPusher(t *testing.T) {
	t.Parallel()
	st := reviewpolicy.ApprovalStatus{Code: reviewpolicy.CodeNoLGTM, Needed: 1, Unmeetable: true, UnknownPusher: true}
	if got := approvalNote(st); got != "no LGTM counts: GitStack can't tell who pushed to its pull request" {
		t.Fatalf("note = %q", got)
	}
	if got := approvalStatusShort(st); got != "Unknown pusher" {
		t.Fatalf("status = %q; want Unknown pusher", got)
	}
}

// On an org repo the org's members count as writers: carol, an org member
// with no grant, approves bob's stack once the state lists her.
func TestEvaluateDashboardRepoCountsOrgMembers(t *testing.T) {
	t.Parallel()
	bob := &users.User{ULID: qBob, Handle: "bob"}
	st := qstate(qrepo(), stackFacts{Branch: "feat", Reviews: []*store.Review{qreview("R1", "feat", 1, qBob)}})
	st.LGTM["R1"] = map[string]projection.LGTM{qCarol: qactive(1)}
	if _, stacks := evaluateDashboardRepo(bob, st, qhandle, queueNow); stacks[0].Ready || stacks[0].Approved != 0 {
		t.Fatalf("no org members = %+v; want carol's LGTM not counted", stacks[0])
	}
	st.OrgMembers = []registry.OrgMember{{UserULID: qCarol, Role: registry.OrgRoleMember}}
	if _, stacks := evaluateDashboardRepo(bob, st, qhandle, queueNow); !stacks[0].Ready || stacks[0].Approved != 1 {
		t.Fatalf("carol an org member = %+v; want ready and approved", stacks[0])
	}
}
