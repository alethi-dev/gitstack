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
		f.base = commitPolicy(t, f.bare, f.base, policyBody)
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
		tip = commitGitstackFile(t, f.bare, f.base, "policy.star", star("lgtms(2)"))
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
	f := newOrgApprovalFixture(t, star("lgtms(1)"))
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
	f := newOrgApprovalFixture(t, star("lgtms(1), reviewers()"))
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

// An org owner or admin owns the org's repos: an org admin's LGTM meets
// the owner LGTM a policy change needs, which a plain member's does not;
// an org admin lands past the policy (the owner bypass) and lands other
// people's reviews, which a plain member may not.
func TestLandApprovalPolicyOrgOwnersAreRepoOwners(t *testing.T) {
	t.Parallel()
	f := newOrgApprovalFixture(t, star("lgtms(1)"))
	byMember := f.review(t, f.bob, true)
	if status, ref := f.land(t, byMember, bobToken); status != http.StatusConflict || ref.Code != "owners_approval_required" {
		t.Fatalf("a member's policy change with no LGTM = %d %+v; want 409 owners_approval_required", status, ref)
	}
	seedLGTM(t, f.bare, byMember, f.eve.ULID)
	if status, ref := f.land(t, byMember, bobToken); status != http.StatusOK {
		t.Fatalf("a member's policy change with an org admin's LGTM = %d %+v; want 200", status, ref)
	}

	// The policy is lgtms(2) now.
	byAdmin := f.review(t, f.eve, false)
	if status, ref := f.land(t, byAdmin, bobToken); status != http.StatusForbidden {
		t.Fatalf("a member landing an org admin's review = %d %+v; want 403", status, ref)
	}
	if status, ref := f.land(t, byAdmin, eveToken); status != http.StatusOK {
		t.Fatalf("org admin landing their own unapproved review = %d %+v; want 200 (owner bypass)", status, ref)
	}
	other := f.review(t, f.bob, false)
	if status, ref := f.land(t, other, eveToken); status != http.StatusOK {
		t.Fatalf("org admin landing a member's unapproved review = %d %+v; want 200 (owner bypass)", status, ref)
	}
}

// Under OWNERS_BYPASS = False an org admin's LGTM meets lgtms(1, by =
// OWNERS); a plain member's does not.
func TestLandApprovalPolicyOrgAdminMeetsOwnersRule(t *testing.T) {
	t.Parallel()
	needsOwnersBypass(t)
	f := newOrgApprovalFixture(t, starStrict("lgtms(1, by = OWNERS)"))
	byAdmin := f.review(t, f.eve, false)
	seedLGTM(t, f.bare, byAdmin, f.bob.ULID)
	if status, ref := f.land(t, byAdmin, eveToken); status != http.StatusConflict || ref.Code != "owners_approval_required" {
		t.Fatalf("a member's LGTM = %d %+v; want 409 owners_approval_required", status, ref)
	}
	id := f.review(t, f.bob, false)
	seedLGTM(t, f.bare, id, f.eve.ULID)
	if status, ref := f.land(t, id, bobToken); status != http.StatusOK {
		t.Fatalf("an org admin's LGTM under lgtms(1, by = OWNERS) = %d %+v; want 200", status, ref)
	}
}

// A personal repo is unchanged: alice's acme colleague bob has no grant on
// alice/demo, so his LGTM there does not count.
func TestLandApprovalPolicyPersonalRepoIgnoresOrgMembers(t *testing.T) {
	t.Parallel()
	needsOwnersBypass(t)
	f := newOrgApprovalFixture(t, "")
	mustCreateRepo(t, f.srv, "alice", "demo")
	bare := registeredBare(t, f.srv, "alice", "demo")
	base := commitFile(t, bare, "", "base.txt", "base\n")
	base = commitGitstackFile(t, bare, base, "policy.star", starStrict("lgtms(1)"))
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
	var page struct {
		People []struct {
			Handle string `json:"handle"`
		} `json:"people"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatal(err)
	}
	got := page.People
	var handles []string
	for _, c := range got {
		handles = append(handles, c.Handle)
	}
	if want := []string{"alice", "bob", "eve"}; !reflect.DeepEqual(handles, want) {
		t.Errorf("candidates = %v; want %v (owner and org members; no outsider, no disabled member)", handles, want)
	}
}
