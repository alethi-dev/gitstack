package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// approvalFixture is a repo alice owns, with bob and eve as writers and
// main at base, plus the landing policy body committed on main ("" for
// none).
type approvalFixture struct {
	client          *http.Client
	url             string
	srv             *Server
	bare            string
	base            string
	alice, bob, eve users.User
	admin           users.User
	reviewSeq       int
}

func newApprovalFixture(t *testing.T, policyBody string) *approvalFixture {
	t.Helper()
	f := &approvalFixture{alice: aliceUser(), bob: bobUser(), eve: eveUser(), admin: adminUser()}
	ts, srv := newServerWithUsers(t, []users.User{f.alice, f.bob, f.eve, f.admin})
	f.client, f.url, f.srv = ts.Client(), ts.URL, srv
	mustCreateRepo(t, srv, "alice", "demo")
	mustAddRepoWriter(t, srv, "alice", "demo", f.bob.ULID)
	mustAddRepoWriter(t, srv, "alice", "demo", f.eve.ULID)
	f.bare = registeredBare(t, srv, "alice", "demo")
	f.base = commitFile(t, f.bare, "", "base.txt", "base\n")
	if policyBody != "" {
		f.base = commitPolicy(t, f.bare, f.base, policyBody)
	}
	mustUpdateRef(t, f.bare, "refs/heads/main", f.base)
	return f
}

// review opens a one-commit review authored by author on its own branch,
// requesting reviewers, and returns its id.
func (f *approvalFixture) review(t *testing.T, author users.User, reviewers ...string) string {
	t.Helper()
	f.reviewSeq++
	id := "R" + string(rune('0'+f.reviewSeq))
	tip := commitFile(t, f.bare, f.base, "change"+id+".txt", id+"\n")
	r := openReviewWithPatchsetTree(t, f.bare, id, "feat-"+id, 1, f.base, tip)
	r.Repo = "alice/demo"
	r.AuthorULID = author.ULID
	r.ReviewerULIDs = reviewers
	if _, err := storetest.SaveReview(context.Background(), f.bare, r, ""); err != nil {
		t.Fatal(err)
	}
	mustUpdateRef(t, f.bare, "refs/heads/feat-"+id, tip)
	return id
}

type landRefusal struct {
	Code    string
	Message string
	Details map[string]any
}

func (f *approvalFixture) land(t *testing.T, id, token string) (int, landRefusal) {
	t.Helper()
	return f.landWith(t, id, token, `{}`)
}

func (f *approvalFixture) landWith(t *testing.T, id, token, body string) (int, landRefusal) {
	t.Helper()
	req, err := http.NewRequest("POST", f.url+"/api/v1/repos/alice/demo/reviews/"+id+"/land", strings.NewReader(body))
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

// star is a policy.star whose review(r) returns reqs.
func star(reqs string) string { return "def review(r):\n    return [" + reqs + "]\n" }

// starStrict is star(reqs) with OWNERS_BYPASS = False: owners land
// through the policy like anyone.
func starStrict(reqs string) string { return "OWNERS_BYPASS = False\n\n" + star(reqs) }

// needsOwnersBypass skips a test of OWNERS_BYPASS = False until the
// policy.star engine reports it (policyscript.Result.OwnersBypass); the
// policy package tests the bypass against that field directly.
func needsOwnersBypass(t *testing.T) {
	t.Helper()
	res, err := policyscript.Run(context.Background(), []byte(starStrict("")), policyscript.Input{ID: "R1"})
	if err != nil {
		t.Fatalf("run a strict policy.star: %v", err)
	}
	if res.OwnersBypass == nil {
		t.Skip("the policy.star engine does not report OWNERS_BYPASS yet")
	}
}

// gitstackFiles splits a fixture policy into its .gitstack files: a body
// that defines review(r) is policy.star, any other policy.toml.
func gitstackFiles(policy string) map[string]string {
	if strings.Contains(policy, "def review") {
		return map[string]string{"policy.star": policy}
	}
	return map[string]string{"policy.toml": policy}
}

// commitPolicy commits a fixture policy's .gitstack files onto parent.
func commitPolicy(t *testing.T, bare, parent, policy string) string {
	t.Helper()
	files := gitstackFiles(policy)
	for _, name := range []string{"policy.toml", "policy.star"} {
		if body, ok := files[name]; ok {
			parent = commitGitstackFile(t, bare, parent, name, body)
		}
	}
	return parent
}

func commitGitstackFile(t *testing.T, bare, parent, name, body string) string {
	t.Helper()
	hashObject := newGitCmd(bare, "hash-object", "-w", "--stdin")
	hashObject.Stdin = strings.NewReader(body)
	blob, err := hashObject.Output()
	if err != nil {
		t.Fatal(err)
	}
	var entries []string
	if existing, err := newGitCmd(bare, "ls-tree", parent+":.gitstack").Output(); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(existing)), "\n") {
			if parts := strings.SplitN(line, "\t", 2); len(parts) == 2 && parts[1] != name {
				entries = append(entries, line)
			}
		}
	}
	entries = append(entries, "100644 blob "+strings.TrimSpace(string(blob))+"\t"+name)
	mk := newGitCmd(bare, "mktree")
	mk.Stdin = strings.NewReader(strings.Join(entries, "\n") + "\n")
	sub, err := mk.Output()
	if err != nil {
		t.Fatal(err)
	}
	var root []string
	if existing, err := newGitCmd(bare, "ls-tree", parent).Output(); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(existing)), "\n") {
			if parts := strings.SplitN(line, "\t", 2); len(parts) == 2 && parts[1] != ".gitstack" {
				root = append(root, line)
			}
		}
	}
	root = append(root, "040000 tree "+strings.TrimSpace(string(sub))+"\t.gitstack")
	mk = newGitCmd(bare, "mktree")
	mk.Stdin = strings.NewReader(strings.Join(root, "\n") + "\n")
	tree, err := mk.Output()
	if err != nil {
		t.Fatal(err)
	}
	commit := newGitCmd(bare, "commit-tree", strings.TrimSpace(string(tree)), "-p", parent, "-m", name)
	commit.Env = append(commit.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x")
	out, err := commit.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// With no policy file a writer lands their own review with no LGTM.
func TestLandApprovalPolicyNoFileNeedsNoLGTM(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	unapproved := f.review(t, f.bob, "alice")
	if status, ref := f.land(t, unapproved, bobToken); status != http.StatusOK {
		t.Fatalf("writer, no LGTM = %d %+v; want 200", status, ref)
	}
	own := f.review(t, f.alice)
	if status, ref := f.land(t, own, aliceToken); status != http.StatusOK {
		t.Fatalf("owner, no LGTM = %d %+v; want 200", status, ref)
	}
}

// lgtms(1) is the rule every repo had before the default dropped to 0.
func TestLandApprovalPolicyOneLGTM(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, star("lgtms(1)"))
	unapproved := f.review(t, f.bob)
	status, ref := f.land(t, unapproved, bobToken)
	if status != http.StatusConflict || ref.Code != "no_lgtm" || ref.Message != "needs an LGTM" {
		t.Fatalf("writer, no LGTM = %d %+v; want 409 no_lgtm", status, ref)
	}
	if ref.Details["review_id"] != unapproved || ref.Details["required_action"] != "ask a writer or owner to lgtm" ||
		ref.Details["lgtms"] != float64(0) || ref.Details["lgtms_needed"] != float64(1) {
		t.Fatalf("details = %v", ref.Details)
	}
	// Requested reviewers do not gate without reviewers().
	approved := f.review(t, f.bob, "alice")
	seedLGTM(t, f.bare, approved, f.eve.ULID)
	if status, ref := f.land(t, approved, bobToken); status != http.StatusOK {
		t.Fatalf("writer, one LGTM = %d %+v; want 200", status, ref)
	}
	// Owners land with no LGTM.
	own := f.review(t, f.alice)
	if status, ref := f.land(t, own, aliceToken); status != http.StatusOK {
		t.Fatalf("owner, no LGTM = %d %+v; want 200", status, ref)
	}
}

func TestLandApprovalPolicyMinLGTMs(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, star("lgtms(2)"))
	id := f.review(t, f.bob)
	seedLGTM(t, f.bare, id, f.eve.ULID)
	status, ref := f.land(t, id, bobToken)
	if status != http.StatusConflict || ref.Code != "no_lgtm" {
		t.Fatalf("one of two LGTMs = %d %+v; want 409 no_lgtm", status, ref)
	}
	if !strings.Contains(ref.Message, "needs 1 more LGTM") || !strings.Contains(ref.Message, "1 of 2") {
		t.Fatalf("message %q does not say what is missing", ref.Message)
	}
	if ref.Details["lgtms"] != float64(1) || ref.Details["lgtms_needed"] != float64(2) {
		t.Fatalf("details = %v; want lgtms 1 of 2", ref.Details)
	}
	seedLGTM(t, f.bare, id, f.alice.ULID)
	if status, ref := f.land(t, id, bobToken); status != http.StatusOK {
		t.Fatalf("two LGTMs = %d %+v; want 200", status, ref)
	}
	// The owner bypass defaults on: the owner still lands without LGTMs.
	own := f.review(t, f.alice)
	if status, ref := f.land(t, own, aliceToken); status != http.StatusOK {
		t.Fatalf("owner with bypass = %d %+v; want 200", status, ref)
	}
}

func TestLandApprovalPolicyOwnersBypassOff(t *testing.T) {
	t.Parallel()
	needsOwnersBypass(t)
	f := newApprovalFixture(t, starStrict("lgtms(1)"))
	own := f.review(t, f.alice)
	status, ref := f.land(t, own, aliceToken)
	if status != http.StatusConflict || ref.Code != "no_lgtm" {
		t.Fatalf("owner without bypass = %d %+v; want 409 no_lgtm", status, ref)
	}
	// Landing someone else's review needs its LGTM too.
	other := f.review(t, f.bob)
	if status, ref := f.land(t, other, aliceToken); status != http.StatusConflict || ref.Code != "no_lgtm" {
		t.Fatalf("owner landing an unapproved writer review = %d %+v; want 409 no_lgtm", status, ref)
	}
	seedLGTM(t, f.bare, own, f.bob.ULID)
	if status, ref := f.land(t, own, aliceToken); status != http.StatusOK {
		t.Fatalf("owner with an LGTM = %d %+v; want 200", status, ref)
	}
	// Site admins keep the bypass as the operator escape hatch.
	if status, ref := f.land(t, other, adminToken); status != http.StatusOK {
		t.Fatalf("site admin = %d %+v; want 200", status, ref)
	}
}

func TestLandApprovalPolicyOwnersBypassOffPolicyChange(t *testing.T) {
	t.Parallel()
	needsOwnersBypass(t)
	f := newApprovalFixture(t, starStrict("lgtms(1)"))
	if err := f.srv.repos.SetGrant(context.Background(), "alice", "demo", f.eve.ULID, registry.RoleOwner, ""); err != nil {
		t.Fatal(err)
	}
	// alice changes the policy file itself; with eve, another owner, to
	// approve it, a writer's LGTM is not enough.
	tip := commitGitstackFile(t, f.bare, f.base, "policy.star", star(""))
	r := openReviewWithPatchsetTree(t, f.bare, "R1", "policy", 1, f.base, tip)
	r.Repo = "alice/demo"
	r.AuthorULID = f.alice.ULID
	if _, err := storetest.SaveReview(context.Background(), f.bare, r, ""); err != nil {
		t.Fatal(err)
	}
	mustUpdateRef(t, f.bare, "refs/heads/policy", tip)
	seedLGTM(t, f.bare, "R1", f.bob.ULID)
	status, ref := f.land(t, "R1", aliceToken)
	if status != http.StatusConflict || ref.Code != "owners_approval_required" || ref.Details["owner_lgtm_needed"] != true {
		t.Fatalf("owner's own policy change = %d %+v; want 409 owners_approval_required", status, ref)
	}
}

func TestLandApprovalPolicyRequestedReviewers(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, star("reviewers()"))
	// eve is requested by handle, alice by ULID; a reader-less ghost and
	// the author are skipped.
	id := f.review(t, f.bob, "eve", f.alice.ULID, "ghost", "bob")
	seedLGTM(t, f.bare, id, f.alice.ULID)
	status, ref := f.land(t, id, bobToken)
	if status != http.StatusConflict || ref.Code != "reviewers_pending" {
		t.Fatalf("waiting on eve = %d %+v; want 409 reviewers_pending", status, ref)
	}
	if !strings.Contains(ref.Message, "eve") || !reflect.DeepEqual(ref.Details["waiting_on"], []any{"eve"}) {
		t.Fatalf("refusal %+v does not name eve", ref)
	}
	if ref.Details["can_remove_reviewers"] != false {
		t.Fatalf("refusal %+v lets bob, the author, remove reviewers under reviewers()", ref)
	}
	seedLGTM(t, f.bare, id, f.eve.ULID)
	if status, ref := f.land(t, id, bobToken); status != http.StatusOK {
		t.Fatalf("every requested reviewer approved = %d %+v; want 200", status, ref)
	}
}

// TestLandRequestedReviewersOfferRemovalToAdmins: a reviewers_pending
// refusal says whether the caller may remove the reviewers it waits on,
// which under reviewers() only a repo admin may.
func TestLandRequestedReviewersOfferRemovalToAdmins(t *testing.T) {
	t.Parallel()
	needsOwnersBypass(t)
	f := newApprovalFixture(t, starStrict("reviewers()"))
	id := f.review(t, f.bob, "eve")
	status, ref := f.land(t, id, aliceToken)
	if status != http.StatusConflict || ref.Code != "reviewers_pending" || ref.Details["can_remove_reviewers"] != true {
		t.Fatalf("owner's land = %d %+v; want 409 reviewers_pending with can_remove_reviewers", status, ref)
	}
}

func TestLandApprovalPolicyInvalidFailsClosed(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "[approvals]\nmin_lgtm = 2\n")
	id := f.review(t, f.bob)
	seedLGTM(t, f.bare, id, f.eve.ULID)
	status, ref := f.land(t, id, bobToken)
	if status != http.StatusConflict || ref.Code != "policy_invalid" {
		t.Fatalf("writer under an invalid policy = %d %+v; want 409 policy_invalid", status, ref)
	}
	if !strings.Contains(ref.Message, ".gitstack/policy.toml") || !strings.Contains(ref.Message, "min_lgtm") {
		t.Fatalf("message %q does not name the file and the error", ref.Message)
	}
	// The owner lands under the default rules so the fix can land.
	own := f.review(t, f.alice)
	if status, ref := f.land(t, own, aliceToken); status != http.StatusOK {
		t.Fatalf("owner under an invalid policy = %d %+v; want 200", status, ref)
	}
}

// landFactsFor reads what the land gate is handed for each landing review
// of plan: its LGTMs and whether it changes an owner-controlled file.
func landFactsFor(t *testing.T, bare string, plan *landing.Plan) map[string]gitserver.LandingReview {
	t.Helper()
	out := map[string]gitserver.LandingReview{}
	for _, rev := range plan.Landing {
		lgtms, err := projection.LGTMState(context.Background(), storetest.MustOpen(t, bare), rev.ReviewID)
		if err != nil {
			t.Fatal(err)
		}
		touches, terr := reviewpolicy.ReviewTouchesOwnersFile(context.Background(), bare, rev)
		out[rev.ReviewID] = gitserver.LandingReview{Review: *rev, Signals: gitserver.ReviewSignals{LGTMs: lgtms},
			TouchesConfig: touches, TouchesConfigErr: terr}
	}
	return out
}

func TestAutomergeLandPolicyFollowsApprovals(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, starStrict("lgtms(2)"))
	id := f.review(t, f.alice)
	seedLGTM(t, f.bare, id, f.bob.ULID)
	ctx := context.Background()
	rec, _ := f.srv.repos.Get(ctx, "alice", "demo")
	file, err := reviewpolicy.LoadFile(ctx, f.bare, rec)
	if err != nil {
		t.Fatal(err)
	}
	plan, lerr := landing.BuildPlan(ctx, storetest.MustOpen(t, f.bare), f.bare, "alice/demo", "feat-"+id, id)
	if lerr != nil {
		t.Fatalf("plan: %+v", lerr)
	}
	ap := landApprovals{File: file, Resolve: reviewpolicy.UserResolver(ctx, f.srv.users), Facts: landFactsFor(t, f.bare, plan)}
	if lerr := automergeLandPolicy(ctx, rec, plan, ap); lerr == nil || lerr.Code != "no_lgtm" || lerr.Details["lgtms_needed"] != 2 {
		t.Fatalf("automerge with one of two LGTMs = %+v; want no_lgtm", lerr)
	}
	seedLGTM(t, f.bare, id, f.eve.ULID)
	ap.Facts = landFactsFor(t, f.bare, plan)
	if lerr := automergeLandPolicy(ctx, rec, plan, ap); lerr != nil {
		t.Fatalf("automerge with two LGTMs = %+v; want allowed", lerr)
	}
}

// A checks.toml is retired: it makes the policy invalid, which refuses a
// writer's land and names the fix, while the owner lands the fix under the
// default rules.
func TestLandChecksTomlIsRetired(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	f.base = commitGitstackFile(t, f.bare, f.base, "checks.toml", "required = [\"build\"]\n")
	mustUpdateRef(t, f.bare, "refs/heads/main", f.base)
	writer := f.review(t, f.bob)
	if status, ref := f.land(t, writer, bobToken); status != http.StatusConflict || ref.Code != "policy_invalid" ||
		!strings.Contains(ref.Message, "check(") {
		t.Fatalf("writer's land beside a checks.toml = %d %+v; want 409 policy_invalid naming check()", status, ref)
	}
	own := f.review(t, f.alice)
	if status, ref := f.land(t, own, aliceToken); status != http.StatusOK {
		t.Fatalf("owner's land beside a checks.toml = %d %+v; want 200", status, ref)
	}
}

// policyReview opens a review by author that changes .gitstack/policy.star,
// on its own branch with a manifest, and returns its id.
func (f *approvalFixture) policyReview(t *testing.T, author users.User) string {
	t.Helper()
	f.reviewSeq++
	id := "R" + string(rune('0'+f.reviewSeq))
	branch := "policy-" + id
	tip := commitGitstackFile(t, f.bare, f.base, "policy.star", star(""))
	r := openReviewWithPatchsetTree(t, f.bare, id, branch, 1, f.base, tip)
	r.Repo = "alice/demo"
	r.AuthorULID = author.ULID
	if _, err := storetest.SaveReview(context.Background(), f.bare, r, ""); err != nil {
		t.Fatal(err)
	}
	mustUpdateRef(t, f.bare, "refs/heads/"+branch, tip)
	blob, err := manifest.MarshalBlob(&manifest.Manifest{Branch: branch, BranchTip: tip,
		Reviews: []manifest.ManifestRow{{ReviewID: id, TipSHA: tip}}})
	if err != nil {
		t.Fatal(err)
	}
	hc := newGitCmd(f.bare, "hash-object", "-w", "--stdin")
	hc.Stdin = strings.NewReader(string(blob))
	out, err := hc.Output()
	if err != nil {
		t.Fatal(err)
	}
	mustUpdateRef(t, f.bare, "refs/gitstack/branches/"+branch+"/manifest", strings.TrimSpace(string(out)))
	return id
}

// manifestApproval is the approval verdict the stack view gets for the
// one review on branch, as token's user.
func (f *approvalFixture) manifestApproval(t *testing.T, branch, token string) apiApproval {
	t.Helper()
	req, err := http.NewRequest("GET", f.url+"/api/v1/repos/alice/demo/branches/"+branch+"/manifest?signals=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out struct {
		Reviews []struct {
			Approval *apiApproval `json:"approval"`
		} `json:"reviews"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK || len(out.Reviews) != 1 || out.Reviews[0].Approval == nil {
		t.Fatalf("manifest = %d %+v; want one review with an approval", res.StatusCode, out.Reviews)
	}
	return *out.Reviews[0].Approval
}

// The stack view's verdict is the same for everyone, but it tells an owner
// who may land past it (the owner bypass, or a site admin) so, and says when
// no one but the author could approve it: the owner who wrote a policy
// change can land it, though no one can give the owner LGTM it asks for.
func TestManifestApprovalOwnerBypass(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	id := f.policyReview(t, f.alice)
	branch := "policy-" + id
	for _, tc := range []struct {
		who    string
		token  string
		bypass bool
	}{
		{"owner", aliceToken, true},
		{"site admin", adminToken, true},
		{"writer", bobToken, false},
	} {
		a := f.manifestApproval(t, branch, tc.token)
		if a.Approved || a.BlockedBy != reviewpolicy.CodeOwnersApproval || !a.OwnerLGTMNeeded {
			t.Errorf("%s: verdict = %+v; want owners_approval_required for everyone", tc.who, a)
		}
		if a.OwnerBypass != tc.bypass {
			t.Errorf("%s: owner_bypass = %v; want %v", tc.who, a.OwnerBypass, tc.bypass)
		}
		if !a.Unmeetable {
			t.Errorf("%s: unmeetable = false; alice is the only owner, so no one can give the owner LGTM", tc.who)
		}
	}
	if status, ref := f.land(t, id, aliceToken); status != http.StatusOK {
		t.Fatalf("owner lands their policy change = %d %+v; want 200", status, ref)
	}
}

// With OWNERS_BYPASS = False only a site admin may land past the policy, and an
// approved review has nothing to bypass.
func TestManifestApprovalOwnerBypassOff(t *testing.T) {
	t.Parallel()
	needsOwnersBypass(t)
	f := newApprovalFixture(t, starStrict(""))
	id := f.policyReview(t, f.alice)
	branch := "policy-" + id
	if a := f.manifestApproval(t, branch, aliceToken); a.OwnerBypass {
		t.Errorf("owner under OWNERS_BYPASS = False: %+v; want no owner_bypass", a)
	}
	if a := f.manifestApproval(t, branch, adminToken); !a.OwnerBypass {
		t.Errorf("site admin: %+v; want owner_bypass", a)
	}
	approved := f.policyReview(t, f.bob)
	if a := f.manifestApproval(t, "policy-"+approved, bobToken); a.Approved || a.Unmeetable {
		t.Errorf("a writer's policy change: %+v; want unapproved, and alice can approve it", a)
	}
	seedLGTM(t, f.bare, approved, f.alice.ULID)
	if a := f.manifestApproval(t, "policy-"+approved, aliceToken); !a.Approved || a.OwnerBypass {
		t.Errorf("approved review as the owner: %+v; want approved, no owner_bypass", a)
	}
}

// The stack view tells each caller whether their access lets them land
// the review, so gs stack suggests no submit the land would refuse: the
// repo owner and the author with write may, another writer may not.
func TestManifestMayLand(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	id := f.policyReview(t, f.bob)
	branch := "policy-" + id
	for _, tc := range []struct {
		who   string
		token string
		want  bool
	}{
		{"owner", aliceToken, true},
		{"author", bobToken, true},
		{"another writer", eveToken, false},
		{"site admin", adminToken, true},
	} {
		req, err := http.NewRequest("GET", f.url+"/api/v1/repos/alice/demo/branches/"+branch+"/manifest", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tc.token)
		res, err := f.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Reviews []struct {
				MayLand *bool `json:"may_land"`
			} `json:"reviews"`
		}
		err = json.NewDecoder(res.Body).Decode(&out)
		res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != http.StatusOK || len(out.Reviews) != 1 || out.Reviews[0].MayLand == nil || *out.Reviews[0].MayLand != tc.want {
			t.Errorf("%s: manifest = %d %+v; want one review with may_land %v", tc.who, res.StatusCode, out.Reviews, tc.want)
		}
	}
}

// Under OWNERS_BYPASS = False a repo's only owner lands their own policy
// change without another owner's LGTM, since there is no other owner to
// give it. The rest of the policy still holds, here a writer's LGTM, which
// the writer may give since no owner can. The stack view tells the owner,
// and no one else, that they may land it.
func TestLandSoleOwnerPolicyChange(t *testing.T) {
	t.Parallel()
	needsOwnersBypass(t)
	f := newApprovalFixture(t, starStrict("lgtms(1)"))
	id := f.policyReview(t, f.alice)
	branch := "policy-" + id
	if status, ref := f.land(t, id, aliceToken); status != http.StatusConflict || ref.Code != "no_lgtm" || strings.Contains(ref.Message, "owner") {
		t.Fatalf("the only owner's policy change with no LGTM = %d %+v; want 409 no_lgtm, no owner LGTM asked", status, ref)
	}
	// Before a writer's LGTM the owner's row says what they still need,
	// and no other owner's LGTM is among it.
	if a := f.manifestApproval(t, branch, aliceToken); a.SoleOwnerFix || a.BlockedBy != "no_lgtm" || a.OwnerLGTMNeeded || a.Summary != "needs an LGTM" {
		t.Errorf("the only owner's view before a writer's LGTM: %+v; want no_lgtm, \"needs an LGTM\", no sole_owner_fix", a)
	}
	if a := f.manifestApproval(t, branch, bobToken); a.BlockedBy != reviewpolicy.CodeOwnersApproval {
		t.Errorf("a writer's view before an LGTM: %+v; want owners_approval_required", a)
	}
	if status := f.post(t, "/reviews/"+id+"/submit", bobToken, `{"verdict":"lgtm","ops":[]}`); status != http.StatusOK {
		t.Fatalf("a writer's LGTM on the only owner's policy change = %d; want 200", status)
	}
	a := f.manifestApproval(t, branch, aliceToken)
	if a.Approved || a.BlockedBy != reviewpolicy.CodeOwnersApproval || !a.Unmeetable || !a.SoleOwnerFix || a.OwnerBypass {
		t.Errorf("the only owner's view: %+v; want owners_approval_required, unmeetable, sole_owner_fix, no owner_bypass", a)
	}
	if a := f.manifestApproval(t, branch, bobToken); a.SoleOwnerFix {
		t.Errorf("a writer's view: %+v; want no sole_owner_fix", a)
	}
	if status, ref := f.land(t, id, aliceToken); status != http.StatusOK {
		t.Fatalf("the only owner lands their policy change = %d %+v; want 200", status, ref)
	}
}

// With a second owner there is someone to give the owner LGTM, so the
// waiver is gone: the policy change needs that owner's LGTM, and a
// writer's LGTM is refused as before.
func TestLandPolicyChangeWithSecondOwner(t *testing.T) {
	t.Parallel()
	needsOwnersBypass(t)
	f := newApprovalFixture(t, starStrict("lgtms(1)"))
	if err := f.srv.repos.SetGrant(context.Background(), "alice", "demo", f.eve.ULID, registry.RoleOwner, ""); err != nil {
		t.Fatal(err)
	}
	id := f.policyReview(t, f.alice)
	if status := f.post(t, "/reviews/"+id+"/submit", bobToken, `{"verdict":"lgtm","ops":[]}`); status != http.StatusForbidden {
		t.Fatalf("a writer's LGTM with a second owner = %d; want 403", status)
	}
	seedLGTM(t, f.bare, id, f.bob.ULID)
	if a := f.manifestApproval(t, "policy-"+id, aliceToken); a.SoleOwnerFix || a.Unmeetable {
		t.Errorf("with a second owner: %+v; want no sole_owner_fix, meetable", a)
	}
	if status, ref := f.land(t, id, aliceToken); status != http.StatusConflict || ref.Code != "owners_approval_required" {
		t.Fatalf("policy change with a second owner and no owner LGTM = %d %+v; want 409 owners_approval_required", status, ref)
	}
	seedLGTM(t, f.bare, id, f.eve.ULID)
	if status, ref := f.land(t, id, aliceToken); status != http.StatusOK {
		t.Fatalf("with the second owner's LGTM = %d %+v; want 200", status, ref)
	}
}

// unreadOrgMembers is an org membership store in which no one belongs to
// an org and whose member list read fails, as a database error would.
// The fixture has no org store, so the methods a request calls are its
// own.
type unreadOrgMembers struct{ registry.OrgMemberStore }

func (unreadOrgMembers) ListByOrgChecked(context.Context, string) ([]registry.OrgMember, error) {
	return nil, errors.New("org member list read failed")
}

func (unreadOrgMembers) ListByOrg(context.Context, string) []registry.OrgMember { return nil }

func (unreadOrgMembers) MembershipsFor(context.Context, string) map[string]string { return nil }

func (unreadOrgMembers) OrgHandlesFor(context.Context, string) []string { return nil }

// When the member list cannot be read, it may hold an owner the server
// cannot see, so no one is the repo's only owner: a writer's LGTM on the
// owner's policy change is refused, and the owner may not land it without
// another owner's LGTM.
func TestSoleOwnerFailsClosedOnUnreadMembers(t *testing.T) {
	t.Parallel()
	needsOwnersBypass(t)
	f := newApprovalFixture(t, starStrict("lgtms(1)"))
	f.srv.orgMembers = unreadOrgMembers{}
	id := f.policyReview(t, f.alice)
	if status := f.post(t, "/reviews/"+id+"/submit", bobToken, `{"verdict":"lgtm","ops":[]}`); status != http.StatusForbidden {
		t.Fatalf("a writer's LGTM with the member list unread = %d; want 403", status)
	}
	seedLGTM(t, f.bare, id, f.bob.ULID)
	if a := f.manifestApproval(t, "policy-"+id, aliceToken); a.SoleOwnerFix || a.Unmeetable || a.BlockedBy != reviewpolicy.CodeOwnersApproval {
		t.Errorf("the owner's view with the member list unread: %+v; want owners_approval_required, no sole_owner_fix", a)
	}
	if status, ref := f.land(t, id, aliceToken); status != http.StatusConflict || ref.Code != "owners_approval_required" {
		t.Fatalf("the owner's land with the member list unread = %d %+v; want 409 owners_approval_required", status, ref)
	}
}
