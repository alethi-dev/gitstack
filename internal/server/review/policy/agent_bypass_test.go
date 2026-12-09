package policy

import (
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// AGENTS_BYPASS = False judges an owner's or site admin's agent token as
// automerge is judged; unset or True, the agent bypasses as its account.
func TestEvaluateApprovalsAgentsBypass(t *testing.T) {
	owner, ownerAgent := &Approver{ULID: "owner"}, &Approver{ULID: "owner", Agent: true}
	admin, adminAgent := &Approver{ULID: "someone", IsAdmin: true}, &Approver{ULID: "someone", IsAdmin: true, Agent: true}
	rev := &store.Review{ReviewID: "R1", AuthorULID: "author"}
	for _, tt := range []struct {
		name     string
		constant string
		caller   *Approver
		bypassed bool
	}{
		{"owner's agent, unset", "", ownerAgent, true},
		{"owner's agent, AGENTS_BYPASS = True", "AGENTS_BYPASS = True\n", ownerAgent, true},
		{"owner's agent, AGENTS_BYPASS = False", "AGENTS_BYPASS = False\n", ownerAgent, false},
		{"owner, AGENTS_BYPASS = False", "AGENTS_BYPASS = False\n", owner, true},
		{"admin's agent, AGENTS_BYPASS = False", "AGENTS_BYPASS = False\n", adminAgent, false},
		{"admin, AGENTS_BYPASS = False", "AGENTS_BYPASS = False\n", admin, true},
		{"owner's agent, OWNERS_BYPASS = False", "OWNERS_BYPASS = False\n", ownerAgent, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := fileWith(t, "", tt.constant+scriptOf(`block("no"), warn("w")`))
			if f.Invalid != nil {
				t.Fatalf("script invalid: %v", f.Invalid)
			}
			st, err := EvaluateApprovals(f, judgeInput(f, rev, nil), tt.caller)
			if err != nil {
				t.Fatal(err)
			}
			if st.Bypassed != tt.bypassed || st.Approved() != tt.bypassed {
				t.Fatalf("status = %+v; want bypassed %v", st, tt.bypassed)
			}
			if st.AgentsBypass != (tt.constant != "AGENTS_BYPASS = False\n") {
				t.Errorf("AgentsBypass = %v under %q", st.AgentsBypass, tt.constant)
			}
		})
	}
}

func TestBypassesAgents(t *testing.T) {
	script := fileWith(t, "", scriptOf("lgtms(1)"))
	ownerAgent, adminAgent := &Approver{ULID: "owner", Agent: true}, &Approver{ULID: "someone", IsAdmin: true, Agent: true}
	writerAgent := &Approver{ULID: "author", Agent: true}
	result := func(owners, agents *bool, err error) func() (policyscript.Result, error) {
		return func() (policyscript.Result, error) {
			return policyscript.Result{OwnersBypass: owners, AgentsBypass: agents}, err
		}
	}
	yes, no := true, false
	for _, tt := range []struct {
		name   string
		f      File
		script func() (policyscript.Result, error)
		caller *Approver
		want   bool
	}{
		{"owner's agent, no policy.star", DefaultFile(), nil, ownerAgent, true},
		{"owner's agent, unset", script, result(nil, nil, nil), ownerAgent, true},
		{"owner's agent, AGENTS_BYPASS = True", script, result(nil, &yes, nil), ownerAgent, true},
		{"owner's agent, AGENTS_BYPASS = False", script, result(nil, &no, nil), ownerAgent, false},
		{"owner's agent, OWNERS_BYPASS = False", script, result(&no, nil, nil), ownerAgent, false},
		{"admin's agent, OWNERS_BYPASS = False", script, result(&no, nil, nil), adminAgent, true},
		{"admin's agent, AGENTS_BYPASS = False", script, result(nil, &no, nil), adminAgent, false},
		{"admin's agent, no script result", script, nil, adminAgent, false},
		{"admin's agent, script fails", script, result(nil, nil, errors.New("boom")), adminAgent, false},
		{"writer's agent", script, result(nil, &yes, nil), writerAgent, false},
	} {
		if got := Bypasses(tt.f, approvalsRepo, tt.caller, tt.script); got != tt.want {
			t.Errorf("%s: Bypasses = %v; want %v", tt.name, got, tt.want)
		}
	}
}

func TestAgentsMaySkipChecks(t *testing.T) {
	script := fileWith(t, "", scriptOf("lgtms(1)"))
	result := func(agents *bool, err error) func() (policyscript.Result, error) {
		return func() (policyscript.Result, error) { return policyscript.Result{AgentsBypass: agents}, err }
	}
	yes, no := true, false
	for _, tt := range []struct {
		name   string
		f      File
		script func() (policyscript.Result, error)
		want   bool
	}{
		{"no policy.star", DefaultFile(), nil, true},
		{"unset", script, result(nil, nil), true},
		{"AGENTS_BYPASS = True", script, result(&yes, nil), true},
		{"AGENTS_BYPASS = False", script, result(&no, nil), false},
		{"not judged", script, nil, false},
		{"the script fails: the defaults, as on an owner's fix", script, result(&no, errors.New("boom")), true},
	} {
		if got := AgentsMaySkipChecks(tt.f, tt.script); got != tt.want {
			t.Errorf("%s: AgentsMaySkipChecks = %v; want %v", tt.name, got, tt.want)
		}
	}
}

func TestAgentsBypass(t *testing.T) {
	yes, no := true, false
	if !AgentsBypass(policyscript.Result{}) || !AgentsBypass(policyscript.Result{AgentsBypass: &yes}) || AgentsBypass(policyscript.Result{AgentsBypass: &no}) {
		t.Error("AgentsBypass: want true unless the script sets AGENTS_BYPASS = False")
	}
}

// The sole-owner waiver on a policy change is an owner's, so an agent
// token loses it with the owner bypass under AGENTS_BYPASS = False; the
// owner keeps it, and the agent has it while the script leaves the
// constant on.
func TestSoleOwnerFixAgents(t *testing.T) {
	strict := "OWNERS_BYPASS = False\n\n" + scriptOf("lgtms(1)")
	for _, tt := range []struct {
		name   string
		script string
		caller *Approver
		fix    bool
	}{
		{"the owner's agent, AGENTS_BYPASS unset", strict, &Approver{ULID: "solo", Agent: true}, true},
		{"the owner's agent, AGENTS_BYPASS = False", "AGENTS_BYPASS = False\n" + strict, &Approver{ULID: "solo", Agent: true}, false},
		{"the owner, AGENTS_BYPASS = False", "AGENTS_BYPASS = False\n" + strict, &Approver{ULID: "solo"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file := fileWith(t, "", tt.script)
			rev := &store.Review{ReviewID: "R1", AuthorULID: "solo"}
			in := scripted(file, ApprovalInput{Repo: soloRepo, Review: rev, LGTMs: lgtms("w1"),
				ResolveUser: func(e string) (string, string, bool) { return e, e, true }, TouchesPolicy: touches(true)}, true)
			st, err := EvaluateApprovals(file, in, tt.caller)
			if err != nil {
				t.Fatal(err)
			}
			if st.SoleOwnerFix != tt.fix || st.Approved() != tt.fix {
				t.Fatalf("status = %+v; want sole owner fix and approved %v", st, tt.fix)
			}
			if !tt.fix && (st.Code != CodeOwnersApproval || !st.Unmeetable) {
				t.Fatalf("status = %+v; want owners_approval_required, unmeetable", st)
			}
		})
	}
}
