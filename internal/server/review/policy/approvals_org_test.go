package policy

import (
	"context"
	"errors"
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

func listAcme(_ context.Context, org string) ([]registry.OrgMember, error) {
	if org == "acme" {
		return acmeMembers, nil
	}
	return nil, nil
}

// orgApprovers is OrgApprovers for a test whose reads cannot fail.
func orgApprovers(t *testing.T, rec *registry.Repo) []registry.OrgMember {
	t.Helper()
	ms, err := OrgApprovers(context.Background(), rec, listAcme, orgUsers{})
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

// failingUsers is a users.Store whose batch read fails.
type failingUsers struct{ orgUsers }

func (failingUsers) ByULIDs(context.Context, []string) (map[string]*users.User, error) {
	return nil, errors.New("users read failed")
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

// TestOrgApprovers: every org member with a live account, with their
// role; no one for a personal repo or without the stores; an error, never
// a shorter list, when a read fails.
func TestOrgApprovers(t *testing.T) {
	ctx := context.Background()
	got := orgApprovers(t, orgRepo)
	want := acmeMembers[:5]
	if !reflect.DeepEqual(got, want) {
		t.Errorf("OrgApprovers = %v; want %v (disabled and deleted members left out)", got, want)
	}
	personal := &registry.Repo{Namespace: "creator", Name: "app", OwnerULID: "creator"}
	if got := orgApprovers(t, personal); got != nil {
		t.Errorf("personal repo: OrgApprovers = %v; want nil", got)
	}
	if got, err := OrgApprovers(ctx, orgRepo, nil, orgUsers{}); got != nil || err != nil {
		t.Errorf("no member list: OrgApprovers = %v, %v; want nil", got, err)
	}
	if got, err := OrgApprovers(ctx, orgRepo, listAcme, nil); got != nil || err != nil {
		t.Errorf("no users store: OrgApprovers = %v, %v; want nil", got, err)
	}
	if got, err := OrgApprovers(ctx, nil, listAcme, orgUsers{}); got != nil || err != nil {
		t.Errorf("nil repo: OrgApprovers = %v, %v; want nil", got, err)
	}
	failingList := func(context.Context, string) ([]registry.OrgMember, error) {
		return nil, errors.New("member list read failed")
	}
	if _, err := OrgApprovers(ctx, orgRepo, failingList, orgUsers{}); err == nil {
		t.Error("member list read fails: OrgApprovers err = nil; want the error")
	}
	if _, err := OrgApprovers(ctx, orgRepo, listAcme, failingUsers{}); err == nil {
		t.Error("accounts read fails: OrgApprovers err = nil; want the error")
	}
}

// On an org repo an org member's LGTM counts like a write collaborator's:
// toward lgtms(n), as a requested reviewer under reviewers(), and toward
// who could still approve.
// An org owner's or admin's LGTM is a repo owner's: it meets OWNERS and the
// owner LGTM a policy change needs. A plain member's never does, and no
// LGTM lets the author approve their own review.
func TestEvaluateApprovalsOrgMembers(t *testing.T) {
	members := orgApprovers(t, orgRepo)
	one, two, strict := minFile(t, 1, false), minFile(t, 2, false), minFile(t, 1, true)
	owners := fileWith(t, "", scriptOf("lgtms(1, by = OWNERS)"))

	for _, tt := range []struct {
		name       string
		file       File
		orgMembers []registry.OrgMember
		author     string
		lgtms      []string
		requested  []string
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
		{name: "two short a member", file: two, orgMembers: members, author: "m2", lgtms: []string{"m1"}, have: 1, code: CodeNoLGTM},
		{name: "OWNERS: an org owner's LGTM", file: owners, orgMembers: members, author: "m2", lgtms: []string{"lead"}, have: 1},
		{name: "OWNERS: an org admin's LGTM", file: owners, orgMembers: members, author: "m2", lgtms: []string{"admin"}, have: 1},
		{name: "OWNERS: a member's LGTM", file: owners, orgMembers: members, author: "m2", lgtms: []string{"m1"}, code: CodeOwnersApproval, ownerNeed: true},
		{name: "OWNERS: the creator's LGTM", file: owners, orgMembers: members, author: "m2", lgtms: []string{"creator"}, have: 1},
		{name: "OWNERS on the creator's review: an org owner approves", file: owners, orgMembers: members, author: "creator", lgtms: []string{"lead"}, have: 1},
		{name: "OWNERS on an org owner's review: the other owners remain", file: owners, orgMembers: members, author: "lead", lgtms: []string{"m1"}, code: CodeOwnersApproval, ownerNeed: true},
		{name: "OWNERS without the member list: only the creator owns it", file: owners, author: "creator", lgtms: []string{"lead"}, code: CodeOwnersApproval, ownerNeed: true, unmeetable: true},
		{name: "policy change: an org admin's LGTM is an owner's", file: one, orgMembers: members, author: "m2", lgtms: []string{"admin"}, touches: true, have: 1},
		{name: "policy change: an org owner's LGTM is an owner's", file: one, orgMembers: members, author: "m2", lgtms: []string{"lead"}, touches: true, have: 1},
		{name: "policy change: a member does not stand in for an owner", file: one, orgMembers: members, author: "m2", lgtms: []string{"m1"}, touches: true, have: 1, code: CodeOwnersApproval, ownerNeed: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rev := &store.Review{ReviewID: "R1", AuthorULID: tt.author, ReviewerULIDs: tt.requested}
			in := ApprovalInput{Repo: orgRepo, Review: rev, LGTMs: lgtms(tt.lgtms...), OrgMembers: tt.orgMembers,
				ResolveUser: func(e string) (string, string, bool) { return e, e, true }, TouchesPolicy: touches(tt.touches)}
			got, err := EvaluateApprovals(tt.file, scripted(tt.file, in, false), nil)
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

// An org owner or admin owns the org's repos: they land past the policy
// as the repo's recorded owner (the creator) does. A plain member does
// not, nor does an owner of another org.
func TestBypassesOrgRoles(t *testing.T) {
	for _, tt := range []struct {
		caller string
		roles  map[string]string
		want   bool
	}{
		{"creator", map[string]string{"acme": registry.OrgRoleMember}, true},
		{"lead", map[string]string{"acme": registry.OrgRoleOwner}, true},
		{"admin", map[string]string{"acme": registry.OrgRoleAdmin}, true},
		{"m1", map[string]string{"acme": registry.OrgRoleMember}, false},
		{"other", map[string]string{"globex": registry.OrgRoleOwner}, false},
	} {
		if got := Bypasses(DefaultFile(), orgRepo, &Approver{ULID: tt.caller, OrgRoles: tt.roles}, nil); got != tt.want {
			t.Errorf("%s: Bypasses = %v; want %v", tt.caller, got, tt.want)
		}
	}
}

// IsRepoOwner: a site admin, the recorded owner, an owner collaborator,
// and an owner or admin of the org that owns the repo. A plain member, a
// writer, an owner of another org and someone signed out are not.
func TestIsRepoOwner(t *testing.T) {
	rec := &registry.Repo{Namespace: "acme", Name: "app", OwnerULID: "creator", OwnerCollabs: []string{"oc"}, WriteCollabs: []string{"w"}}
	personal := &registry.Repo{Namespace: "creator", Name: "app", OwnerULID: "creator"}
	for _, tt := range []struct {
		name string
		rec  *registry.Repo
		u    *users.User
		want bool
	}{
		{"site admin", rec, &users.User{ULID: "root", IsAdmin: true}, true},
		{"recorded owner", rec, &users.User{ULID: "creator"}, true},
		{"owner collaborator", rec, &users.User{ULID: "oc"}, true},
		{"org owner", rec, &users.User{ULID: "lead", OrgMemberships: map[string]string{"acme": registry.OrgRoleOwner}}, true},
		{"org admin", rec, &users.User{ULID: "admin", OrgMemberships: map[string]string{"acme": registry.OrgRoleAdmin}}, true},
		{"org member", rec, &users.User{ULID: "m1", OrgMemberships: map[string]string{"acme": registry.OrgRoleMember}}, false},
		{"write collaborator", rec, &users.User{ULID: "w"}, false},
		{"owner of another org", rec, &users.User{ULID: "x", OrgMemberships: map[string]string{"globex": registry.OrgRoleOwner}}, false},
		{"personal repo ignores org roles", personal, &users.User{ULID: "lead", OrgMemberships: map[string]string{"acme": registry.OrgRoleOwner}}, false},
		{"signed out", rec, nil, false},
		{"no repo", nil, &users.User{ULID: "creator"}, false},
	} {
		if got := IsRepoOwner(tt.rec, tt.u); got != tt.want {
			t.Errorf("%s: IsRepoOwner = %v; want %v", tt.name, got, tt.want)
		}
	}
}

// A personal repo has no org members: the same LGTM that counts on the org
// repo does not count without a grant.
func TestEvaluateApprovalsPersonalRepoUnchanged(t *testing.T) {
	personal := &registry.Repo{Namespace: "creator", Name: "app", OwnerULID: "creator"}
	one := minFile(t, 1, false)
	in := ApprovalInput{Repo: personal, Review: &store.Review{AuthorULID: "creator"}, LGTMs: lgtms("m1"),
		OrgMembers: orgApprovers(t, personal)}
	st, err := EvaluateApprovals(one, scripted(one, in, false), nil)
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
