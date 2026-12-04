package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// orgApprovalFixture is acme/app, an org repo alice created (its recorded
// owner) that grants no one anything. acme's members are alice, bob
// (member), eve (org admin) and dana (a disabled member); zed belongs to
// no org. Every org member can write to acme/app (authz.CanWrite), so the
// approval policy counts their LGTMs; zed's and dana's never count.
type orgApprovalFixture struct {
	*approvalFixture
	dana, zed users.User
}

func newOrgApprovalFixture(t *testing.T, policyBody string) *orgApprovalFixture {
	t.Helper()
	f := &orgApprovalFixture{
		approvalFixture: &approvalFixture{alice: aliceUser(), bob: bobUser(), eve: eveUser(), admin: adminUser()},
		dana:            extraUser("dana", "Dana", true),
		zed:             extraUser("zed", "Zed", false),
	}
	srv, ts := newServerWithUsersAndRepos(t, []users.User{f.alice, f.bob, f.eve, f.admin, f.dana, f.zed}, nil)
	f.client, f.url, f.srv = ts.Client(), ts.URL, srv
	orgNS := registry.NewOrgNamespaceSQLiteStore(srv.sqlDB)
	if err := orgNS.Add(context.Background(), registry.OrgNamespace{Handle: "acme", CreatedByULID: f.alice.ULID, CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	members := registry.NewOrgMemberSQLiteStore(srv.sqlDB)
	for ulid, role := range map[string]string{
		f.alice.ULID: registry.OrgRoleOwner, f.bob.ULID: registry.OrgRoleMember,
		f.eve.ULID: registry.OrgRoleAdmin, f.dana.ULID: registry.OrgRoleMember,
	} {
		if err := members.Upsert(context.Background(), registry.OrgMember{OrgHandle: "acme", UserULID: ulid, Role: role, CreatedAt: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	srv.WithOrgNamespaces(orgNS)
	srv.WithOrgMembers(members)
	mustCreateBareRepo(t, srv.cfg.RepoRoot, "acme", "app")
	if err := srv.repos.Create(context.Background(), registry.Repo{ID: repotest.ID("acme", "app"), Namespace: "acme", Name: "app",
		OwnerULID: f.alice.ULID, CreatedAt: "t", Visibility: registry.VisibilityPrivate}); err != nil {
		t.Fatal(err)
	}
	f.bare = registeredBare(t, srv, "acme", "app")
	f.base = commitFile(t, f.bare, "", "base.txt", "base\n")
	if policyBody != "" {
		f.base = commitGitstackFile(t, f.bare, f.base, "policy.toml", policyBody)
	}
	mustUpdateRef(t, f.bare, "refs/heads/main", f.base)
	return f
}

// review opens a one-commit review on acme/app; touchPolicy makes it change
// .gitstack/policy.toml instead of a file of its own.
func (f *orgApprovalFixture) review(t *testing.T, author users.User, touchPolicy bool, reviewers ...string) string {
	t.Helper()
	f.reviewSeq++
	id := "R" + string(rune('0'+f.reviewSeq))
	tip := commitFile(t, f.bare, f.base, "change"+id+".txt", id+"\n")
	if touchPolicy {
		tip = commitGitstackFile(t, f.bare, f.base, "policy.toml", "[approvals]\nmin_lgtms = 1\nowners_bypass = true\n")
	}
	r := openReviewWithPatchsetTree(t, f.bare, id, "feat-"+id, 1, f.base, tip)
	r.Repo = "acme/app"
	r.AuthorULID = author.ULID
	r.ReviewerULIDs = reviewers
	if _, err := storetest.SaveReview(context.Background(), f.bare, r, ""); err != nil {
		t.Fatal(err)
	}
	mustUpdateRef(t, f.bare, "refs/heads/feat-"+id, tip)
	return id
}

func (f *orgApprovalFixture) land(t *testing.T, id, token string) (int, landRefusal) {
	t.Helper()
	req, err := http.NewRequest("POST", f.url+"/api/v1/repos/acme/app/reviews/"+id+"/land", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var env struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	_ = json.NewDecoder(res.Body).Decode(&env)
	return res.StatusCode, landRefusal{env.Error.Code, env.Error.Message, env.Error.Details}
}

// An org member's LGTM meets min_lgtms on the org's repo like a write
// collaborator's; an outsider's, a disabled member's and the author's own
// do not.
func TestLandApprovalPolicyOrgMemberLGTMCounts(t *testing.T) {
	t.Parallel()
	f := newOrgApprovalFixture(t, "[approvals]\nmin_lgtms = 1\n")
	id := f.review(t, f.bob, false)
	for _, who := range []users.User{f.bob, f.zed, f.dana} {
		seedLGTM(t, f.bare, id, who.ULID)
	}
	if status, ref := f.land(t, id, bobToken); status != http.StatusConflict || ref.Code != "no_lgtm" {
		t.Fatalf("author, outsider and disabled member LGTMs = %d %+v; want 409 no_lgtm", status, ref)
	}
	seedLGTM(t, f.bare, id, f.eve.ULID)
	if status, ref := f.land(t, id, bobToken); status != http.StatusOK {
		t.Fatalf("org member LGTM = %d %+v; want 200", status, ref)
	}
}

// Under require_requested_reviewers a requested org member can approve, so
// they must.
func TestLandApprovalPolicyOrgRequestedMember(t *testing.T) {
	t.Parallel()
	f := newOrgApprovalFixture(t, "[approvals]\nmin_lgtms = 1\nrequire_requested_reviewers = true\n")
	id := f.review(t, f.bob, false, "eve", "zed", "dana")
	seedLGTM(t, f.bare, id, f.alice.ULID)
	status, ref := f.land(t, id, bobToken)
	if status != http.StatusConflict || ref.Code != "reviewers_pending" || !reflect.DeepEqual(ref.Details["waiting_on"], []any{"eve"}) {
		t.Fatalf("waiting on eve = %d %+v; want 409 reviewers_pending on eve alone", status, ref)
	}
	seedLGTM(t, f.bare, id, f.eve.ULID)
	if status, ref := f.land(t, id, bobToken); status != http.StatusOK {
		t.Fatalf("requested member approved = %d %+v; want 200", status, ref)
	}
}

// Org roles never stand in for the repo owner: an org admin's LGTM does
// not meet the owner LGTM a policy change needs, and an org admin does not
// land past the policy. The repo's recorded owner does both.
func TestLandApprovalPolicyOrgRolesAreNotOwners(t *testing.T) {
	t.Parallel()
	f := newOrgApprovalFixture(t, "[approvals]\nmin_lgtms = 1\n")
	id := f.review(t, f.bob, true)
	seedLGTM(t, f.bare, id, f.eve.ULID)
	status, ref := f.land(t, id, bobToken)
	if status != http.StatusConflict || ref.Code != "owners_approval_required" {
		t.Fatalf("policy change with an org admin's LGTM = %d %+v; want 409 owners_approval_required", status, ref)
	}
	seedLGTM(t, f.bare, id, f.alice.ULID)
	if status, ref := f.land(t, id, bobToken); status != http.StatusOK {
		t.Fatalf("policy change with the owner's LGTM = %d %+v; want 200", status, ref)
	}

	own := f.review(t, f.eve, false)
	if status, ref := f.land(t, own, eveToken); status != http.StatusConflict || ref.Code != "no_lgtm" {
		t.Fatalf("org admin's own unapproved review = %d %+v; want 409 no_lgtm (no owner bypass)", status, ref)
	}
}

// A personal repo is unchanged: alice's acme colleague bob has no grant on
// alice/demo, so his LGTM there does not count.
func TestLandApprovalPolicyPersonalRepoIgnoresOrgMembers(t *testing.T) {
	t.Parallel()
	f := newOrgApprovalFixture(t, "")
	mustCreateRepo(t, f.srv, "alice", "demo")
	bare := registeredBare(t, f.srv, "alice", "demo")
	base := commitFile(t, bare, "", "base.txt", "base\n")
	base = commitGitstackFile(t, bare, base, "policy.toml", "[approvals]\nmin_lgtms = 1\nowners_bypass = false\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	f.bare, f.base = bare, base
	id := f.approvalFixture.review(t, f.alice)
	seedLGTM(t, bare, id, f.bob.ULID)
	if status, ref := f.approvalFixture.land(t, id, aliceToken); status != http.StatusConflict || ref.Code != "no_lgtm" {
		t.Fatalf("acme member's LGTM on a personal repo = %d %+v; want 409 no_lgtm", status, ref)
	}
}

// The reviewer picker on an org repo offers the org's members (any role,
// not disabled) beside the repo's owner; not someone outside the org.
func TestReviewerCandidatesOrgRepo(t *testing.T) {
	t.Parallel()
	f := newOrgApprovalFixture(t, "")
	req, err := http.NewRequest("GET", f.url+"/api/v1/repos/acme/app/reviewer-candidates", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+bobToken)
	res, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d (%s)", res.StatusCode, body)
	}
	var got []struct {
		Handle string `json:"handle"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	var handles []string
	for _, c := range got {
		handles = append(handles, c.Handle)
	}
	if want := []string{"alice", "bob", "eve"}; !reflect.DeepEqual(handles, want) {
		t.Errorf("candidates = %v; want %v (owner and org members; no outsider, no disabled member)", handles, want)
	}
}
