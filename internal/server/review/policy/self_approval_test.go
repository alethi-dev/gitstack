package policy

import (
	"reflect"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// pushed is a content patchset num of kind pushed by ulid, with an agent's
// token when agent is set.
func pushed(num int, kind, ulid string, agent bool) store.Patchset {
	return store.Patchset{Num: num, Kind: kind, PushedByULID: ulid, PushedByAgent: agent}
}

func TestAgentOnlyAuthors(t *testing.T) {
	for _, tt := range []struct {
		name      string
		patchsets []store.Patchset
		pr        []string
		want      []string
	}{
		{"every push an agent's", []store.Patchset{pushed(1, store.PatchsetKindInitial, "author", true), pushed(2, store.PatchsetKindForcePush, "author", true)}, nil, []string{"author"}},
		{"a person's push ends it", []store.Patchset{pushed(1, store.PatchsetKindInitial, "author", true), pushed(2, store.PatchsetKindFastForward, "author", false)}, nil, nil},
		{"a person's rebase is not content", []store.Patchset{pushed(1, store.PatchsetKindInitial, "author", true), pushed(2, store.PatchsetKindRebase, "author", false)}, nil, []string{"author"}},
		{"an abandon's absorb is not content", []store.Patchset{pushed(1, store.PatchsetKindInitial, "author", true),
			{Num: 2, Kind: store.PatchsetKindForcePush, PushedByULID: "author", BranchPushID: AbandonAbsorbPushIDPrefix + "R0"}}, nil, []string{"author"}},
		{"a pull request or absorbed review's author is not", []store.Patchset{pushed(1, store.PatchsetKindInitial, "author", true)}, []string{"author"}, nil},
		{"pushed nothing", []store.Patchset{pushed(1, store.PatchsetKindInitial, "w1", true)}, nil, []string{"w1"}},
		{"a person's push only", []store.Patchset{pushed(1, store.PatchsetKindInitial, "author", false)}, nil, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rev := &store.Review{ReviewID: "R1", AuthorULID: "author", Patchsets: tt.patchsets}
			if got := AgentOnlyAuthors(rev, tt.pr); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("AgentOnlyAuthors = %q, want %q", got, tt.want)
			}
		})
	}
	if got := AgentOnlyAuthors(nil, nil); got != nil {
		t.Errorf("AgentOnlyAuthors(nil) = %q", got)
	}
}

// The person behind an agent approves, as a person, what their agent
// pushed: it counts only where the requirement says self = True.
func TestEvaluateApprovalsSelfApproval(t *testing.T) {
	agentPushed := []store.Patchset{pushed(1, store.PatchsetKindInitial, "author", true)}
	personPushed := []store.Patchset{pushed(1, store.PatchsetKindInitial, "author", true), pushed(2, store.PatchsetKindFastForward, "author", false)}
	solo := &registry.Repo{OwnerULID: "author"}
	for _, tt := range []struct {
		name      string
		repo      *registry.Repo
		reqs      string
		patchsets []store.Patchset
		lgtms     map[string]projection.LGTM
		pr        []string
		touches   bool
		code      string
		missing   []string
		self      []string
		have      int
		unmeet    bool
	}{
		{name: "self = True, the person's LGTM", reqs: "lgtms(1, by = HUMANS, self = True)", patchsets: agentPushed,
			lgtms: map[string]projection.LGTM{"author": lg("human")}, self: []string{"author"}, have: 1},
		{name: "self = True, a CLI person token's LGTM", reqs: "lgtms(1, by = HUMANS, self = True)", patchsets: agentPushed,
			lgtms: map[string]projection.LGTM{"author": lg("")}, self: []string{"author"}, have: 1},
		{name: "self = True, the agent's own LGTM", reqs: "lgtms(1, by = HUMANS, self = True)", patchsets: agentPushed,
			lgtms: map[string]projection.LGTM{"author": lg("agent")}, code: CodeNoLGTM, missing: []string{"needs an LGTM (humans)"}},
		{name: "self = True, a system LGTM", reqs: "lgtms(1, by = HUMANS, self = True)", patchsets: agentPushed,
			lgtms: map[string]projection.LGTM{"author": lg("system")}, code: CodeNoLGTM, missing: []string{"needs an LGTM (humans)"}},
		{name: "self = True, the person pushed too", reqs: "lgtms(1, by = HUMANS, self = True)", patchsets: personPushed,
			lgtms: map[string]projection.LGTM{"author": lg("human")}, code: CodeNoLGTM, missing: []string{"needs an LGTM (humans)"}},
		{name: "self = True, a pull request's author", reqs: "lgtms(1, by = HUMANS, self = True)", patchsets: agentPushed, pr: []string{"author"},
			lgtms: map[string]projection.LGTM{"author": lg("human")}, code: CodeNoLGTM, missing: []string{"needs an LGTM (humans)"}},
		{name: "self = True, another person still counts", reqs: "lgtms(1, by = HUMANS, self = True)", patchsets: agentPushed,
			lgtms: map[string]projection.LGTM{"w1": lg("human")}, have: 1},
		{name: "without self, the person's LGTM", reqs: "lgtms(1, by = HUMANS)", patchsets: agentPushed,
			lgtms: map[string]projection.LGTM{"author": lg("human")}, code: CodeNoLGTM, missing: []string{"needs an LGTM (humans)"}},
		{name: "plain lgtms(1) is someone else's", reqs: "lgtms(1), lgtms(1, by = HUMANS, self = True)", patchsets: agentPushed,
			lgtms: map[string]projection.LGTM{"author": lg("human")}, code: CodeNoLGTM, missing: []string{"needs an LGTM"}, self: []string{"author"}},
		{name: "a self requirement never hides a plain one", reqs: "lgtms(1), lgtms(1, by = HUMANS, self = True)", patchsets: agentPushed,
			code: CodeNoLGTM, missing: []string{"needs an LGTM", "needs an LGTM (humans)"}},
		{name: "owners and humans, self, a solo owner", repo: solo, reqs: "lgtms(1, by = [OWNERS, HUMANS], self = True)", patchsets: agentPushed,
			lgtms: map[string]projection.LGTM{"author": lg("human")}, self: []string{"author"}, have: 1},
		{name: "a solo owner's agent work is not unmeetable", repo: solo, reqs: "lgtms(1, by = HUMANS, self = True)", patchsets: agentPushed,
			code: CodeNoLGTM, missing: []string{"needs an LGTM (humans)"}},
		{name: "after the agent's LGTM, the solo owner can still approve", repo: solo, reqs: "lgtms(1, by = HUMANS, self = True)", patchsets: agentPushed,
			lgtms: map[string]projection.LGTM{"author": lg("agent")}, code: CodeNoLGTM, missing: []string{"needs an LGTM (humans)"}},
		{name: "a solo owner who pushed by hand can't", repo: solo, reqs: "lgtms(1, by = HUMANS, self = True)", patchsets: personPushed,
			code: CodeNoLGTM, missing: []string{"needs an LGTM (humans)"}, unmeet: true},
		{name: "never the owner rule for policy files", repo: solo, reqs: "lgtms(1, by = HUMANS, self = True)", patchsets: agentPushed, touches: true,
			lgtms: map[string]projection.LGTM{"author": lg("human")}, code: CodeOwnersApproval, missing: []string{"needs an owner's LGTM"}, self: []string{"author"}, have: 1, unmeet: true},
		{name: "inside any_of", reqs: "any_of(lgtms(2), lgtms(1, by = HUMANS, self = True))", patchsets: agentPushed,
			lgtms: map[string]projection.LGTM{"author": lg("human")}, self: []string{"author"}, have: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := fileWith(t, "", scriptOf(tt.reqs))
			if f.Invalid != nil {
				t.Fatalf("script invalid: %v", f.Invalid)
			}
			rev := &store.Review{ReviewID: "R1", AuthorULID: "author", BaseBranch: "main", BranchName: "fix", Patchsets: tt.patchsets}
			in := judgeInput(f, rev, tt.lgtms)
			if tt.repo != nil {
				in.Repo = tt.repo
			}
			in.PRAuthors, in.TouchesPolicy = tt.pr, touches(tt.touches)
			in.ScriptPaths = func() ([]string, error) { return nil, nil }
			st, err := EvaluateApprovals(f, in, nil)
			if err != nil {
				t.Fatal(err)
			}
			if st.Code != tt.code || !reflect.DeepEqual(st.Missing(), tt.missing) || !reflect.DeepEqual(st.SelfApproved, tt.self) ||
				st.LGTMs != tt.have || st.Unmeetable != tt.unmeet {
				t.Fatalf("status = %+v\nmissing %q\nwant code %q missing %q self %q have %d unmeetable %v",
					st, st.Missing(), tt.code, tt.missing, tt.self, tt.have, tt.unmeet)
			}
		})
	}
}

func TestSelfApprovedHandles(t *testing.T) {
	resolve := func(entry string) (string, string, bool) {
		if entry == "01DANA" {
			return entry, "dana", true
		}
		return "", "", false
	}
	st := ApprovalStatus{SelfApproved: []string{"01DANA", "01GONE"}}
	if got := SelfApprovedHandles(st, resolve); !reflect.DeepEqual(got, []string{"dana", "01GONE"}) {
		t.Errorf("SelfApprovedHandles = %q; want dana, then the ULID it can't name", got)
	}
	if got := SelfApprovedHandles(ApprovalStatus{}, resolve); got != nil {
		t.Errorf("none = %q; want nil", got)
	}
	if got := SelfApprovedHandles(st, nil); !reflect.DeepEqual(got, st.SelfApproved) {
		t.Errorf("no resolver = %q; want the ULIDs", got)
	}
}
