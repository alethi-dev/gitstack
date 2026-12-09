package policy

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The cast: owner (repo owner), boss (owner collaborator), w1..w3
// (writers), rd (reader), and an author who is a writer.
var approvalsRepo = &registry.Repo{
	OwnerULID:    "owner",
	OwnerCollabs: []string{"boss"},
	WriteCollabs: []string{"author", "w1", "w2", "w3"},
	ReadCollabs:  []string{"rd"},
}

var handles = map[string]string{"owner": "owner", "boss": "boss", "author": "author", "w1": "dev1", "w2": "dev2", "w3": "dev3", "rd": "reader"}

func resolveTest(entry string) (string, string, bool) {
	if h, ok := handles[entry]; ok {
		return entry, h, true
	}
	for ulid, h := range handles {
		if strings.EqualFold(h, entry) {
			return ulid, h, true
		}
	}
	return "", "", false
}

func lgtms(reviewers ...string) map[string]projection.LGTM {
	m := map[string]projection.LGTM{}
	for _, r := range reviewers {
		status := "active"
		if name, ok := strings.CutPrefix(r, "-"); ok {
			r, status = name, "withdrawn"
		}
		m[r] = projection.LGTM{Reviewer: r, Status: status}
	}
	return m
}

func touches(v bool) func() (bool, error) { return func() (bool, error) { return v, nil } }

// scripted is in with its Script running f's policy.star for real on in's
// review. off sets the result's OWNERS_BYPASS to False, as the engine
// reads it from the script.
func scripted(f File, in ApprovalInput, off bool) ApprovalInput {
	in.Script = func() (policyscript.Result, error) {
		resolve := in.ResolveUser
		if resolve == nil {
			resolve = resolveTest
		}
		res, err := ScriptRequirements(context.Background(), f, ScriptInput(in.Review, policyscript.Change{}, in.PRAuthors, resolve))
		if off {
			res.OwnersBypass = new(bool)
		}
		return res, err
	}
	return in
}

// minFile is a policy.star asking for lgtms(n) (and reviewers() when
// waits), on a repo with no policy.toml.
func minFile(t *testing.T, n int, waits bool) File {
	t.Helper()
	reqs := "lgtms(" + strconv.Itoa(n) + ")"
	if waits {
		reqs += ", reviewers()"
	}
	f := fileWith(t, "", scriptOf(reqs))
	if f.Invalid != nil {
		t.Fatalf("script invalid: %v", f.Invalid)
	}
	return f
}

func TestEvaluateApprovals(t *testing.T) {
	writer := &Approver{ULID: "author"}
	owner := &Approver{ULID: "owner"}
	admin := &Approver{ULID: "someone", IsAdmin: true}
	def := DefaultFile()
	one, two, zero := minFile(t, 1, false), minFile(t, 2, false), minFile(t, 0, false)
	strict := minFile(t, 1, true)
	invalid := DefaultFile()
	invalid.Invalid = errors.New(".gitstack/policy.toml: unknown key landing.on_rd")

	for _, tt := range []struct {
		name      string
		file      File
		lgtms     map[string]projection.LGTM
		requested []string
		touches   bool
		off       bool
		caller    *Approver
		code      string
		bypassed  bool
		have      int
		waiting   []string
		ownerNeed bool
	}{
		// No policy.star: no LGTM needed, owners bypass, policy files
		// still need an owner.
		{name: "default: writer lands own review", file: def, caller: writer},
		{name: "default: automerge lands with no LGTM", file: def, caller: nil},
		{name: "default: LGTMs still counted", file: def, lgtms: lgtms("w1", "rd"), caller: writer, have: 1},
		{name: "default: owner bypasses", file: def, caller: owner, bypassed: true},
		{name: "default: policy change needs owner LGTM", file: def, lgtms: lgtms("w1"), touches: true, caller: writer, have: 1, code: CodeOwnersApproval, ownerNeed: true},
		{name: "default: policy change with owner LGTM", file: def, lgtms: lgtms("boss"), touches: true, caller: writer, have: 1},

		// lgtms(1).
		{name: "one: writer, no LGTM", file: one, caller: writer, code: CodeNoLGTM},
		{name: "one: writer, one LGTM", file: one, lgtms: lgtms("w1"), caller: writer, have: 1},
		{name: "one: author LGTM does not count", file: one, lgtms: lgtms("author"), caller: writer, code: CodeNoLGTM},
		{name: "one: reader LGTM does not count", file: one, lgtms: lgtms("rd"), caller: writer, code: CodeNoLGTM},
		{name: "one: withdrawn LGTM does not count", file: one, lgtms: lgtms("-w1"), caller: writer, code: CodeNoLGTM},
		{name: "one: owner bypasses", file: one, caller: owner, bypassed: true},
		{name: "one: owner bypasses a policy change", file: one, touches: true, caller: owner, bypassed: true},
		{name: "one: requested reviewers do not gate", file: one, lgtms: lgtms("w1"), requested: []string{"w2"}, caller: writer, have: 1},
		{name: "one: policy change needs owner LGTM", file: one, lgtms: lgtms("w1"), touches: true, caller: writer, have: 1, code: CodeOwnersApproval, ownerNeed: true},
		{name: "one: policy change with owner LGTM", file: one, lgtms: lgtms("boss"), touches: true, caller: writer, have: 1},
		{name: "one: automerge has no bypass", file: one, caller: nil, code: CodeNoLGTM},
		{name: "one: automerge with LGTM", file: one, lgtms: lgtms("owner"), caller: nil, have: 1},

		// lgtms(2).
		{name: "two: one LGTM", file: two, lgtms: lgtms("w1"), caller: writer, have: 1, code: CodeNoLGTM},
		{name: "two: two LGTMs", file: two, lgtms: lgtms("w1", "boss"), caller: writer, have: 2},
		{name: "two: automerge one LGTM", file: two, lgtms: lgtms("w1"), caller: nil, have: 1, code: CodeNoLGTM},
		{name: "two: owner still bypasses", file: two, caller: owner, bypassed: true},

		// lgtms(0).
		{name: "zero: writer lands own review", file: zero, caller: writer},
		{name: "zero: policy change still needs owner", file: zero, touches: true, caller: writer, code: CodeOwnersApproval, ownerNeed: true},

		// reviewers(), OWNERS_BYPASS = False.
		{name: "strict: waiting on requested writer by handle", file: strict, off: true, lgtms: lgtms("w1"), requested: []string{"dev2"}, caller: writer, have: 1, code: CodeReviewersPending, waiting: []string{"dev2"}},
		{name: "strict: requested writer by ULID approved", file: strict, off: true, lgtms: lgtms("w2"), requested: []string{"w2"}, caller: writer, have: 1},
		{name: "strict: handle case-insensitive", file: strict, off: true, lgtms: lgtms("w2"), requested: []string{"DEV2"}, caller: writer, have: 1},
		{name: "strict: reader, unknown, author, dupes skipped", file: strict, off: true, lgtms: lgtms("w1"), requested: []string{"reader", "ghost", "author", "w1", "dev1"}, caller: writer, have: 1},
		{name: "strict: withdrawn requested LGTM waits", file: strict, off: true, lgtms: lgtms("w1", "-w2"), requested: []string{"w2", "w3"}, caller: writer, have: 1, code: CodeReviewersPending, waiting: []string{"dev2", "dev3"}},
		{name: "strict: no LGTM and waiting reports both", file: strict, off: true, requested: []string{"w2"}, caller: writer, code: CodeNoLGTM, waiting: []string{"dev2"}},
		{name: "strict: owner needs an LGTM", file: strict, off: true, caller: owner, code: CodeNoLGTM},
		{name: "strict: owner with LGTM", file: strict, off: true, lgtms: lgtms("w1"), caller: owner, have: 1},
		{name: "strict: owner's own policy change needs another owner", file: strict, off: true, lgtms: lgtms("w1"), touches: true, caller: owner, have: 1, code: CodeOwnersApproval, ownerNeed: true},
		{name: "strict: owner's LGTM on own review does not count as owner LGTM", file: zero, off: true, lgtms: lgtms("owner"), touches: true, caller: owner, code: CodeOwnersApproval, ownerNeed: true},
		{name: "strict: site admin keeps bypass", file: strict, off: true, caller: admin, bypassed: true},
		{name: "strict: automerge waits on requested", file: strict, off: true, lgtms: lgtms("w1"), requested: []string{"w3"}, caller: nil, have: 1, code: CodeReviewersPending, waiting: []string{"dev3"}},

		// Invalid file.
		{name: "invalid: writer refused", file: invalid, lgtms: lgtms("w1", "w2"), caller: writer, code: CodePolicyInvalid},
		{name: "invalid: automerge refused", file: invalid, lgtms: lgtms("w1", "w2"), caller: nil, code: CodePolicyInvalid},
		{name: "invalid: owner lands under defaults", file: invalid, caller: owner, bypassed: true},
		{name: "invalid: admin lands under defaults", file: invalid, caller: admin, bypassed: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			author := "author"
			if tt.caller != nil && tt.caller.ULID == "owner" {
				author = "owner"
			}
			rev := &store.Review{ReviewID: "R1", AuthorULID: author, ReviewerULIDs: tt.requested}
			in := ApprovalInput{Repo: approvalsRepo, Review: rev, LGTMs: tt.lgtms, ResolveUser: resolveTest, TouchesPolicy: touches(tt.touches)}
			got, err := EvaluateApprovals(tt.file, scripted(tt.file, in, tt.off), tt.caller)
			if err != nil {
				t.Fatal(err)
			}
			if got.Code != tt.code || got.Bypassed != tt.bypassed || got.OwnerLGTMNeeded != tt.ownerNeed || !reflect.DeepEqual(got.Waiting, tt.waiting) {
				t.Fatalf("status = %+v; want code %q bypassed %v waiting %v ownerNeed %v", got, tt.code, tt.bypassed, tt.waiting, tt.ownerNeed)
			}
			if tt.code != CodePolicyInvalid && got.LGTMs != tt.have {
				t.Fatalf("LGTMs = %d; want %d", got.LGTMs, tt.have)
			}
			if got.Approved() != (tt.code == "") {
				t.Fatalf("Approved() = %v with code %q", got.Approved(), got.Code)
			}
		})
	}
}

// Unmeetable: what the review lacks can come only from its author, so it
// can't be approved as the repo stands.
func TestEvaluateApprovalsUnmeetable(t *testing.T) {
	solo := &registry.Repo{OwnerULID: "owner", WriteCollabs: []string{"w1"}, ReadCollabs: []string{"rd"}}
	withMin := func(n int) File { return minFile(t, n, false) }
	for _, tt := range []struct {
		name    string
		repo    *registry.Repo
		file    File
		author  string
		lgtms   map[string]projection.LGTM
		touches bool
		want    bool
	}{
		{"sole owner's policy change", solo, DefaultFile(), "owner", nil, true, true},
		{"policy change, another owner exists", approvalsRepo, DefaultFile(), "owner", nil, true, false},
		{"writer's policy change, the owner can approve", solo, DefaultFile(), "w1", nil, true, false},
		{"one LGTM, a writer left to give it", solo, withMin(1), "owner", nil, false, false},
		{"two LGTMs, one writer left", solo, withMin(2), "owner", nil, false, true},
		{"two LGTMs, one given, one owner left", solo, withMin(2), "author", lgtms("w1"), false, false},
		{"a reader's LGTM does not make it reachable", solo, withMin(2), "owner", lgtms("rd"), false, true},
		{"approved", solo, withMin(1), "owner", lgtms("w1"), false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in := ApprovalInput{Repo: tt.repo, Review: &store.Review{AuthorULID: tt.author}, LGTMs: tt.lgtms, TouchesPolicy: touches(tt.touches)}
			st, err := EvaluateApprovals(tt.file, scripted(tt.file, in, false), nil)
			if err != nil {
				t.Fatal(err)
			}
			if st.Unmeetable != tt.want {
				t.Fatalf("Unmeetable = %v; want %v (status %+v)", st.Unmeetable, tt.want, st)
			}
		})
	}
}

func TestEvaluateApprovalsSkipsTouchesWhenBypassed(t *testing.T) {
	called := false
	in := ApprovalInput{Repo: approvalsRepo, Review: &store.Review{AuthorULID: "owner"},
		TouchesPolicy: func() (bool, error) { called = true; return true, nil }}
	if st, err := EvaluateApprovals(DefaultFile(), in, &Approver{ULID: "owner"}); err != nil || !st.Bypassed {
		t.Fatalf("owner = %+v, %v; want bypassed", st, err)
	}
	if called {
		t.Fatal("TouchesPolicy called for a bypassed owner")
	}
	in.TouchesPolicy = func() (bool, error) { return false, errors.New("boom") }
	if _, err := EvaluateApprovals(DefaultFile(), in, nil); err == nil {
		t.Fatal("TouchesPolicy error swallowed")
	}
}

// Bypasses is the evaluator's bypass rule on its own, for the surfaces that
// tell a viewer they may land past an unmet policy. Without a policy.star
// owners bypass; with one, the script's OWNERS_BYPASS decides (unset is
// true), and a script that fails or was not run lets no owner past.
func TestBypasses(t *testing.T) {
	script := fileWith(t, "", scriptOf("lgtms(1)"))
	invalid := DefaultFile()
	invalid.Invalid = errors.New("bad toml")
	unavailable := UnavailableFile(errors.New("git failed"))
	owner, collab, writer := &Approver{ULID: "owner"}, &Approver{ULID: "boss"}, &Approver{ULID: "author"}
	admin := &Approver{ULID: "someone", IsAdmin: true}
	result := func(bypass *bool, err error) func() (policyscript.Result, error) {
		return func() (policyscript.Result, error) { return policyscript.Result{OwnersBypass: bypass}, err }
	}
	yes, no := true, false
	for _, tt := range []struct {
		name   string
		f      File
		script func() (policyscript.Result, error)
		caller *Approver
		want   bool
	}{
		{"owner, default", DefaultFile(), nil, owner, true},
		{"owner collaborator, default", DefaultFile(), nil, collab, true},
		{"writer", DefaultFile(), nil, writer, false},
		{"automerge", DefaultFile(), nil, nil, false},
		{"owner, invalid policy", invalid, nil, owner, true},
		{"owner, unreadable policy", unavailable, nil, owner, false},
		{"admin, unreadable policy", unavailable, nil, admin, false},
		{"owner, script sets none", script, result(nil, nil), owner, true},
		{"owner, OWNERS_BYPASS = True", script, result(&yes, nil), owner, true},
		{"owner, OWNERS_BYPASS = False", script, result(&no, nil), owner, false},
		{"admin, OWNERS_BYPASS = False", script, result(&no, nil), admin, true},
		{"writer, OWNERS_BYPASS = True", script, result(&yes, nil), writer, false},
		{"owner, script fails", script, result(nil, errors.New("boom")), owner, false},
		{"owner, script not run", script, nil, owner, false},
	} {
		if got := Bypasses(tt.f, approvalsRepo, tt.caller, tt.script); got != tt.want {
			t.Errorf("%s: Bypasses = %v; want %v", tt.name, got, tt.want)
		}
	}
}

// OwnersBypass reads OWNERS_BYPASS off a script's result: unset is true.
func TestOwnersBypass(t *testing.T) {
	yes, no := true, false
	if !OwnersBypass(policyscript.Result{}) || !OwnersBypass(policyscript.Result{OwnersBypass: &yes}) || OwnersBypass(policyscript.Result{OwnersBypass: &no}) {
		t.Fatal("OwnersBypass: want nil and true to bypass, false not")
	}
}

func TestApprovalStatusText(t *testing.T) {
	for _, tt := range []struct {
		name    string
		st      ApprovalStatus
		summary string
		message string
		action  string
	}{
		{"owner", ApprovalStatus{Code: CodeOwnersApproval, LGTMs: 1, Needed: 1, OwnerLGTMNeeded: true},
			"needs an owner's LGTM", "changes to owner-controlled .gitstack policy require an owner LGTM", "ask a repo owner to lgtm"},
		{"owner, lane", ApprovalStatus{Code: CodeOwnersApproval, LGTMs: 1, Needed: 1, OwnerLGTMNeeded: true, PolicyFileChange: true, Lane: true},
			"needs an owner's LGTM", "changes to owner-controlled .gitstack policy, .github or Buildkite pipeline files from a contributor's lane require an owner LGTM", "ask a repo owner to lgtm"},
		{"invalid", ApprovalStatus{Code: CodePolicyInvalid, Invalid: ".gitstack/policy.toml: unknown key x"},
			"the landing policy is invalid", ".gitstack/policy.toml: unknown key x; only a repo owner can land until it is fixed", "ask a repo owner to land a fix to .gitstack/policy.toml"},
		{"approved", ApprovalStatus{LGTMs: 2, Needed: 2}, "", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.st.Summary(); got != tt.summary {
				t.Errorf("Summary = %q; want %q", got, tt.summary)
			}
			if got := tt.st.Message(); got != tt.message {
				t.Errorf("Message = %q; want %q", got, tt.message)
			}
			if got := tt.st.RequiredAction(); got != tt.action {
				t.Errorf("RequiredAction = %q; want %q", got, tt.action)
			}
			for _, s := range []string{tt.st.Summary(), tt.st.Message(), tt.st.RequiredAction()} {
				if strings.ContainsRune(s, '—') {
					t.Errorf("em dash in %q", s)
				}
			}
		})
	}
	d := ApprovalStatus{Code: CodeReviewersPending, LGTMs: 1, Needed: 2, Waiting: []string{"dev2"}}.Details()
	if d["lgtms"] != 1 || d["lgtms_needed"] != 2 || !reflect.DeepEqual(d["waiting_on"], []string{"dev2"}) || d["owner_lgtm_needed"] != false {
		t.Fatalf("Details = %v", d)
	}
}

func TestEvaluateApprovalsUnavailablePolicyBlocksEveryone(t *testing.T) {
	f := UnavailableFile(errors.New("git: not a repository"))
	if !f.Checks.Enabled || !f.ScriptChecks(nil).Enabled {
		t.Fatal("an unreadable policy must leave checks failing closed")
	}
	in := ApprovalInput{Repo: approvalsRepo, Review: &store.Review{AuthorULID: "author"}, LGTMs: lgtms("w1", "w2")}
	for _, caller := range []*Approver{nil, {ULID: "author"}, {ULID: "owner"}, {ULID: "x", IsAdmin: true}} {
		st, err := EvaluateApprovals(f, in, caller)
		if err != nil || st.Code != CodePolicyUnavailable || st.Summary() != "can't read the landing policy, try again" {
			t.Fatalf("caller %+v: status %+v, %v; want policy_unavailable", caller, st, err)
		}
	}
}

// orgMembers lists ulids as plain members of the repo's org.
func orgMembers(ulids ...string) []registry.OrgMember {
	out := make([]registry.OrgMember, len(ulids))
	for i, u := range ulids {
		out[i] = registry.OrgMember{UserULID: u, Role: registry.OrgRoleMember}
	}
	return out
}

func TestApprovalStatusRuleDetail(t *testing.T) {
	if d := (ApprovalStatus{Code: CodeOwnersApproval, Needed: 2, Rule: "a/**"}).Details(); d["lgtm_rule"] != "a/**" {
		t.Fatalf("Details = %v", d)
	}
}

// TestApprovers lists who the policy counts an LGTM from: owner, owner
// collaborators, writers, then org members, once each, and never a reader.
func TestApprovers(t *testing.T) {
	got := Approvers(approvalsRepo, nil)
	want := []string{"owner", "boss", "author", "w1", "w2", "w3"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Approvers = %v; want %v", got, want)
	}
	dup := &registry.Repo{OwnerULID: "o", OwnerCollabs: []string{"o", "b"}, WriteCollabs: []string{"b", ""}}
	if got := Approvers(dup, orgMembers("m", "b", "o", "")); !reflect.DeepEqual(got, []string{"o", "b", "m"}) {
		t.Errorf("Approvers with repeats = %v; want [o b m]", got)
	}
	if got := Approvers(nil, orgMembers("m")); got != nil {
		t.Errorf("Approvers(nil) = %v; want nil", got)
	}
	in := ApprovalInput{Repo: approvalsRepo, OrgMembers: orgMembers("m1")}
	for _, ulid := range Approvers(approvalsRepo, in.OrgMembers) {
		if !in.counts(ulid) {
			t.Errorf("%s is listed but its LGTM would not count", ulid)
		}
	}
}
