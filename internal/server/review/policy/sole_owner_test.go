package policy

import (
	"errors"
	"reflect"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// A repo with one owner, "solo", and a writer, "w1".
var soloRepo = &registry.Repo{Namespace: "solo", Name: "app", OwnerULID: "solo", WriteCollabs: []string{"w1"}}

// TestEvaluateApprovalsSoleOwnerFix: under OWNERS_BYPASS = False a
// repo's only owner lands their own change to an owner-controlled file
// without another owner's LGTM, since there is no other owner to give it.
// Everything else the policy asks still holds, and the waiver is the
// owner's alone: not automerge's, not a writer's, not on a repo with a
// second owner (an owner collaborator or an org owner or admin), and not
// on a contributor's review.
func TestEvaluateApprovalsSoleOwnerFix(t *testing.T) {
	solo := &Approver{ULID: "solo"}
	twoOwners := &registry.Repo{Namespace: "solo", Name: "app", OwnerULID: "solo", OwnerCollabs: []string{"o2"}, WriteCollabs: []string{"w1"}}
	orgRepo := &registry.Repo{Namespace: "acme", Name: "app", OwnerULID: "creator"}
	orgCreator := &Approver{ULID: "creator", OrgRoles: map[string]string{"acme": registry.OrgRoleMember}}
	acme := []registry.OrgMember{
		{OrgHandle: "acme", UserULID: "creator", Role: registry.OrgRoleMember},
		{OrgHandle: "acme", UserULID: "m1", Role: registry.OrgRoleMember},
	}
	acmeWithAdmin := append([]registry.OrgMember{{OrgHandle: "acme", UserULID: "admin", Role: registry.OrgRoleAdmin}}, acme...)
	one := fileWith(t, "", "OWNERS_BYPASS = False\n\n"+scriptOf("lgtms(1)"))
	ownersRule := fileWith(t, "", "OWNERS_BYPASS = False\n\n"+scriptOf("lgtms(1, by = OWNERS)"))
	for _, tt := range []struct {
		name       string
		file       File
		rec        *registry.Repo
		org        []registry.OrgMember
		unread     bool
		author     string
		branch     string
		origin     string
		lgtms      []string
		caller     *Approver
		code       string
		fix        bool
		missing    []string
		unmeetable bool
	}{
		{name: "the only owner lands with a writer's LGTM", file: one, rec: soloRepo, author: "solo", lgtms: []string{"w1"}, caller: solo, fix: true},
		{name: "the policy's own LGTM still counts", file: one, rec: soloRepo, author: "solo", caller: solo, fix: true,
			code: CodeNoLGTM, missing: []string{"needs an LGTM"}},
		{name: "the policy's own owner rule still counts", file: ownersRule, rec: soloRepo, author: "solo", lgtms: []string{"w1"}, caller: solo, fix: true,
			code: CodeOwnersApproval, missing: []string{"needs an owner's LGTM"}, unmeetable: true},
		{name: "default rules", file: DefaultFile(), rec: soloRepo, author: "solo", caller: &Approver{ULID: "solo"}},
		{name: "automerge has no waiver", file: one, rec: soloRepo, author: "solo", lgtms: []string{"w1"},
			code: CodeOwnersApproval, missing: []string{"needs an owner's LGTM"}, unmeetable: true},
		{name: "a writer has no waiver", file: one, rec: soloRepo, author: "solo", lgtms: []string{"w1"}, caller: &Approver{ULID: "w1"},
			code: CodeOwnersApproval, missing: []string{"needs an owner's LGTM"}, unmeetable: true},
		{name: "a writer's change needs the owner's LGTM", file: one, rec: soloRepo, author: "w1", caller: solo,
			code: CodeOwnersApproval, missing: []string{"needs an owner's LGTM"}},
		{name: "a second owner gives the LGTM", file: one, rec: twoOwners, author: "solo", lgtms: []string{"w1"}, caller: solo,
			code: CodeOwnersApproval, missing: []string{"needs an owner's LGTM"}},
		{name: "the only owner of an org repo", file: one, rec: orgRepo, org: acme, author: "creator", lgtms: []string{"m1"}, caller: orgCreator, fix: true},
		{name: "no waiver when the org's member list could not be read", file: one, rec: orgRepo, org: acme, unread: true,
			author: "creator", lgtms: []string{"m1"}, caller: orgCreator,
			code: CodeOwnersApproval, missing: []string{"needs an owner's LGTM"}},
		{name: "an org admin is a second owner", file: one, rec: orgRepo, org: acmeWithAdmin, author: "creator", lgtms: []string{"m1"}, caller: orgCreator,
			code: CodeOwnersApproval, missing: []string{"needs an owner's LGTM"}},
		{name: "an org member whose org list was not read has no waiver", file: one, rec: &registry.Repo{Namespace: "acme", Name: "app", OwnerULID: "lead"},
			author: "lead", lgtms: []string{"m1"}, caller: &Approver{ULID: "lead", OrgRoles: map[string]string{"acme": registry.OrgRoleOwner}},
			code: CodeOwnersApproval, missing: []string{"needs an owner's LGTM"}, unmeetable: true},
		{name: "no waiver in a lane", file: one, rec: soloRepo, author: "solo", branch: "@01HPABCDEFGHJKMNPQRSTVWXYZ/fix", lgtms: []string{"w1"}, caller: solo,
			code: CodeOwnersApproval, missing: []string{"needs an owner's LGTM"}, unmeetable: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rev := &store.Review{ReviewID: "R1", AuthorULID: tt.author, BranchName: tt.branch, Origin: tt.origin}
			in := ApprovalInput{Repo: tt.rec, Review: rev, LGTMs: lgtms(tt.lgtms...), OrgMembers: tt.org, OrgMembersUnread: tt.unread,
				ResolveUser: func(e string) (string, string, bool) { return e, e, true }, TouchesPolicy: touches(true)}
			if tt.file.HasScript() {
				in = scripted(tt.file, in, true)
			}
			st, err := EvaluateApprovals(tt.file, in, tt.caller)
			if err != nil {
				t.Fatal(err)
			}
			if st.Code != tt.code || st.SoleOwnerFix != tt.fix || !reflect.DeepEqual(st.Missing(), tt.missing) || st.Unmeetable != tt.unmeetable {
				t.Fatalf("status = %+v\nmissing %q; want code %q sole owner fix %v missing %q unmeetable %v",
					st, st.Missing(), tt.code, tt.fix, tt.missing, tt.unmeetable)
			}
		})
	}
}

// MayLGTMOwnerFile: an owner's LGTM is always taken on a change to an
// owner-controlled file; a writer's only when every owner is one of its
// authors, and never when the org's member list could not be read, as it
// may hold an owner who could give the owner's LGTM.
func TestMayLGTMOwnerFile(t *testing.T) {
	orgRepo := &registry.Repo{Namespace: "acme", Name: "app", OwnerULID: "creator"}
	acme := []registry.OrgMember{{OrgHandle: "acme", UserULID: "m1", Role: registry.OrgRoleMember}}
	unread := errors.New("read failed")
	for _, tt := range []struct {
		name    string
		rec     *registry.Repo
		org     []registry.OrgMember
		readErr error
		caller  *users.User
		authors []string
		want    bool
	}{
		{"a writer on the only owner's change", soloRepo, nil, nil, &users.User{ULID: "w1"}, []string{"solo"}, true},
		{"a writer on a writer's change", soloRepo, nil, nil, &users.User{ULID: "w1"}, []string{"w2"}, false},
		{"the owner on a writer's change", soloRepo, nil, nil, &users.User{ULID: "solo"}, []string{"w1"}, true},
		{"an org member on the only owner's change", orgRepo, acme, nil, &users.User{ULID: "m1"}, []string{"creator"}, true},
		{"an org member, the member list unread", orgRepo, acme, unread, &users.User{ULID: "m1"}, []string{"creator"}, false},
		{"the owner, the member list unread", orgRepo, nil, unread, &users.User{ULID: "creator"}, []string{"m1"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := MayLGTMOwnerFile(tt.rec, tt.org, tt.readErr, tt.caller, tt.authors); got != tt.want {
				t.Errorf("MayLGTMOwnerFile = %v; want %v", got, tt.want)
			}
		})
	}
}
