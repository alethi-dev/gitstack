package policy

import (
	"context"
	"reflect"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The org cast: acme/app was created by "creator" (its recorded owner)
// and grants no one anything. acme's members are "creator", "lead" (org
// owner), "admin" (org admin), "m1" and "m2" (members) and "gone" (a
// disabled member). "outsider" belongs to no org.
var orgRepo = &registry.Repo{Namespace: "acme", Name: "app", OwnerULID: "creator"}

var acmeMembers = []registry.OrgMember{
	{OrgHandle: "acme", UserULID: "creator", Role: registry.OrgRoleMember},
	{OrgHandle: "acme", UserULID: "lead", Role: registry.OrgRoleOwner},
	{OrgHandle: "acme", UserULID: "admin", Role: registry.OrgRoleAdmin},
	{OrgHandle: "acme", UserULID: "m1", Role: registry.OrgRoleMember},
	{OrgHandle: "acme", UserULID: "m2", Role: registry.OrgRoleMember},
	{OrgHandle: "acme", UserULID: "gone", Role: registry.OrgRoleMember},
	{OrgHandle: "acme", UserULID: "deleted", Role: registry.OrgRoleMember},
}

func listAcme(_ context.Context, org string) []registry.OrgMember {
	if org == "acme" {
		return acmeMembers
	}
	return nil
}

// orgUsers is a users.Store that knows the org cast by ULID; "gone" is
// disabled and "deleted" has no account.
type orgUsers struct{ users.Store }

func (orgUsers) ByULID(ctx context.Context, ulid string) (*users.User, bool) {
	switch ulid {
	case "creator", "lead", "admin", "m1", "m2", "outsider":
		return &users.User{ULID: ulid, Handle: ulid}, true
	case "gone":
		return &users.User{ULID: ulid, Handle: ulid, Disabled: true}, true
	}
	return nil, false
}

func (o orgUsers) ByULIDs(ctx context.Context, ids []string) (map[string]*users.User, error) {
	out := map[string]*users.User{}
	for _, id := range ids {
		if u, ok := o.ByULID(ctx, id); ok {
			out[id] = u
		}
	}
	return out, nil
}

func (orgUsers) ByHandle(ctx context.Context, h string) (*users.User, bool) {
	return orgUsers{}.ByULID(ctx, h)
}

// TestOrgApprovers: every org member with a live account, whatever their
// role; no one for a personal repo or without the stores.
func TestOrgApprovers(t *testing.T) {
	got := OrgApprovers(context.Background(), orgRepo, listAcme, orgUsers{})
	want := []string{"creator", "lead", "admin", "m1", "m2"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("OrgApprovers = %v; want %v (disabled and deleted members left out)", got, want)
	}
	personal := &registry.Repo{Namespace: "creator", Name: "app", OwnerULID: "creator"}
	if got := OrgApprovers(context.Background(), personal, listAcme, orgUsers{}); got != nil {
		t.Errorf("personal repo: OrgApprovers = %v; want nil", got)
	}
	if got := OrgApprovers(context.Background(), orgRepo, nil, orgUsers{}); got != nil {
		t.Errorf("no member list: OrgApprovers = %v; want nil", got)
	}
	if got := OrgApprovers(context.Background(), orgRepo, listAcme, nil); got != nil {
		t.Errorf("no users store: OrgApprovers = %v; want nil", got)
	}
	if got := OrgApprovers(context.Background(), nil, listAcme, orgUsers{}); got != nil {
		t.Errorf("nil repo: OrgApprovers = %v; want nil", got)
	}
}

// On an org repo an org member's LGTM counts like a write collaborator's:
// toward min_lgtms (top level and path rules), as a requested reviewer
// under require_requested_reviewers, and toward who could still approve.
// It never stands in for an owner's LGTM, org owners and admins included,
// and it never lets the author approve their own review.
func TestEvaluateApprovalsOrgMembers(t *testing.T) {
	members := OrgApprovers(context.Background(), orgRepo, listAcme, orgUsers{})
	withApprovals := func(a Approvals, rules ...ApprovalRule) File {
		f := DefaultFile()
		f.Approvals, f.ApprovalRules, f.HasApprovals = a, rules, true
		return f
	}
	one := withApprovals(Approvals{MinLGTMs: 1, OwnersBypass: true})
	two := withApprovals(Approvals{MinLGTMs: 2, OwnersBypass: true})
	strict := withApprovals(Approvals{MinLGTMs: 1, RequireRequestedReviewers: true, OwnersBypass: true})
	ruled := withApprovals(Approvals{MinLGTMs: 0, OwnersBypass: true},
		ApprovalRule{Paths: []string{"src/**"}, MinLGTMs: 2},
		ApprovalRule{Paths: []string{"deploy/**"}, OwnerLGTM: true})

	for _, tt := range []struct {
		name       string
		file       File
		orgMembers []string
		author     string
		lgtms      []string
		requested  []string
		files      []string
		touches    bool
		code       string
		have       int
		waiting    []string
		ownerNeed  bool
		unmeetable bool
	}{
		{name: "member LGTM meets min_lgtms", file: one, orgMembers: members, author: "m2", lgtms: []string{"m1"}, have: 1},
		{name: "two members meet min_lgtms = 2", file: two, orgMembers: members, author: "m2", lgtms: []string{"m1", "lead"}, have: 2},
		{name: "member LGTM on the creator's review", file: one, orgMembers: members, author: "creator", lgtms: []string{"m1"}, have: 1},
		{name: "without the member list it does not count", file: one, author: "m2", lgtms: []string{"m1"}, code: CodeNoLGTM},
		{name: "without the member list only the author's creator could approve", file: one, author: "creator", lgtms: []string{"m1"}, code: CodeNoLGTM, unmeetable: true},
		{name: "author's own LGTM never counts", file: one, orgMembers: members, author: "m1", lgtms: []string{"m1"}, code: CodeNoLGTM},
		{name: "outsider LGTM does not count", file: one, orgMembers: members, author: "m1", lgtms: []string{"outsider"}, code: CodeNoLGTM},
		{name: "disabled member LGTM does not count", file: one, orgMembers: members, author: "m1", lgtms: []string{"gone"}, code: CodeNoLGTM},
		{name: "members are who could still approve", file: two, orgMembers: members, author: "m1", code: CodeNoLGTM},
		{name: "requested member must approve", file: strict, orgMembers: members, author: "m2", lgtms: []string{"lead"}, requested: []string{"m1"}, have: 1, code: CodeReviewersPending, waiting: []string{"m1"}},
		{name: "requested member approved", file: strict, orgMembers: members, author: "m2", lgtms: []string{"m1"}, requested: []string{"m1"}, have: 1},
		{name: "requested outsider and disabled member skipped", file: strict, orgMembers: members, author: "m2", lgtms: []string{"m1"}, requested: []string{"outsider", "gone"}, have: 1},
		{name: "path rule counts members", file: ruled, orgMembers: members, author: "m2", lgtms: []string{"m1", "admin"}, files: []string{"src/a.go"}, have: 2},
		{name: "path rule short a member", file: ruled, orgMembers: members, author: "m2", lgtms: []string{"m1"}, files: []string{"src/a.go"}, have: 1, code: CodeNoLGTM},
		{name: "owner_lgtm: org owner and admin are not repo owners", file: ruled, orgMembers: members, author: "m2", lgtms: []string{"lead", "admin"}, files: []string{"deploy/x"}, have: 2, code: CodeOwnersApproval, ownerNeed: true},
		{name: "owner_lgtm: the creator's LGTM", file: ruled, orgMembers: members, author: "m2", lgtms: []string{"creator"}, files: []string{"deploy/x"}, have: 1},
		{name: "owner_lgtm on the creator's review: no other owner", file: ruled, orgMembers: members, author: "creator", lgtms: []string{"lead"}, files: []string{"deploy/x"}, have: 1, code: CodeOwnersApproval, ownerNeed: true, unmeetable: true},
		{name: "policy change: members do not stand in for an owner", file: one, orgMembers: members, author: "m2", lgtms: []string{"lead", "admin"}, touches: true, have: 2, code: CodeOwnersApproval, ownerNeed: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rev := &store.Review{ReviewID: "R1", AuthorULID: tt.author, ReviewerULIDs: tt.requested}
			in := ApprovalInput{Repo: orgRepo, Review: rev, LGTMs: lgtms(tt.lgtms...), OrgMembers: tt.orgMembers,
				ResolveUser: func(e string) (string, string, bool) { return e, e, true }, TouchesPolicy: touches(tt.touches),
				ChangedFiles: func() ([]string, error) { return tt.files, nil }}
			got, err := EvaluateApprovals(tt.file, in, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got.Code != tt.code || got.LGTMs != tt.have || got.OwnerLGTMNeeded != tt.ownerNeed ||
				!reflect.DeepEqual(got.Waiting, tt.waiting) || got.Unmeetable != tt.unmeetable {
				t.Fatalf("status = %+v; want code %q have %d waiting %v ownerNeed %v unmeetable %v",
					got, tt.code, tt.have, tt.waiting, tt.ownerNeed, tt.unmeetable)
			}
		})
	}
}

// Org roles grant no owner bypass: only the repo's owner (the creator) and
// site admins land past the policy, as IsRepoOwner has it.
func TestBypassesOrgRoles(t *testing.T) {
	for _, tt := range []struct {
		caller string
		want   bool
	}{{"creator", true}, {"lead", false}, {"admin", false}, {"m1", false}} {
		if got := Bypasses(DefaultFile(), orgRepo, &Approver{ULID: tt.caller}); got != tt.want {
			t.Errorf("%s: Bypasses = %v; want %v", tt.caller, got, tt.want)
		}
	}
}

// A personal repo has no org members: the same LGTM that counts on the org
// repo does not count without a grant.
func TestEvaluateApprovalsPersonalRepoUnchanged(t *testing.T) {
	personal := &registry.Repo{Namespace: "creator", Name: "app", OwnerULID: "creator"}
	one := DefaultFile()
	one.Approvals, one.HasApprovals = Approvals{MinLGTMs: 1, OwnersBypass: true}, true
	in := ApprovalInput{Repo: personal, Review: &store.Review{AuthorULID: "creator"}, LGTMs: lgtms("m1"),
		OrgMembers: OrgApprovers(context.Background(), personal, listAcme, orgUsers{})}
	st, err := EvaluateApprovals(one, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if st.Code != CodeNoLGTM || st.LGTMs != 0 || !st.Unmeetable {
		t.Fatalf("status = %+v; want no_lgtm, 0 LGTMs, unmeetable", st)
	}
	if got := Approvers(personal, in.OrgMembers); !reflect.DeepEqual(got, []string{"creator"}) {
		t.Errorf("Approvers = %v; want [creator]", got)
	}
}
