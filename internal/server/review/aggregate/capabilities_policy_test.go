package aggregate

import (
	"context"
	"errors"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// policyUsers resolves the writers by ULID and by handle, as requested
// reviewers are often stored by handle.
type policyUsers struct {
	users.Store
	byULID map[string]*users.User
}

func (s policyUsers) ByULID(ctx context.Context, id string) (*users.User, bool) {
	u, ok := s.byULID[id]
	return u, ok
}

func (s policyUsers) ByULIDs(ctx context.Context, ids []string) (map[string]*users.User, error) {
	out := map[string]*users.User{}
	for _, id := range ids {
		if u, ok := s.ByULID(ctx, id); ok {
			out[id] = u
		}
	}
	return out, nil
}

func (s policyUsers) ByHandle(ctx context.Context, h string) (*users.User, bool) {
	for _, u := range s.byULID {
		if u.Handle == h {
			return u, true
		}
	}
	return nil, false
}

// depsWithPolicy is a tester/demo repo on disk owned by U_AUTHOR, with
// U_WRITER, U_REVIEWER, and U_DEV2 as writers and policyBody committed as
// .gitstack/policy.toml on main ("" for none).
func depsWithPolicy(t *testing.T, policyBody string) Deps {
	t.Helper()
	dir := repocachetest.Root(t)
	if err := repotest.Create(dir, "tester", "demo"); err != nil {
		t.Fatal(err)
	}
	bare := repotest.Path(dir, "tester", "demo")
	git := func(stdin string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
		cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x")
		if stdin != "" {
			cmd.Stdin = strings.NewReader(stdin)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	root := "100644 blob " + git("hi\n", "hash-object", "-w", "--stdin") + "\tREADME.md\n"
	if policyBody != "" {
		name := "policy.toml"
		if strings.Contains(policyBody, "def review") {
			name = "policy.star"
		}
		sub := git("100644 blob "+git(policyBody, "hash-object", "-w", "--stdin")+"\t"+name+"\n", "mktree")
		root += "040000 tree " + sub + "\t.gitstack\n"
	}
	git("", "update-ref", "refs/heads/main", git("", "commit-tree", git(root, "mktree"), "-m", "main"))
	us := map[string]*users.User{}
	for ulid, handle := range map[string]string{"U_AUTHOR": "owner", "U_WRITER": "dev", "U_REVIEWER": "dev1", "U_DEV2": "dev2"} {
		us[ulid] = &users.User{ULID: ulid, Handle: handle}
	}
	rec := &registry.Repo{
		ID:        repotest.ID("tester", "demo"),
		Namespace: "tester", Name: "demo", OwnerULID: "U_AUTHOR", DefaultBranch: "main",
		Visibility:   registry.VisibilityPrivate,
		WriteCollabs: []string{"U_WRITER", "U_REVIEWER", "U_DEV2"},
	}
	// GetReview takes the landing policy from its snapshot; capabilities
	// computed directly take it from the deps, read here the same way.
	f, err := reviewpolicy.LoadFile(context.Background(), bare, rec)
	if err != nil {
		t.Fatal(err)
	}
	return withEmptyChanges(Deps{RepoRoot: dir, Users: policyUsers{byULID: us}, Repos: &stubRepos{rec: rec}, repo: rec, landingPolicy: &f})
}

// starOf is a policy.star whose review(r) returns reqs.
func starOf(reqs string) string { return "def review(r):\n    return [" + reqs + "]\n" }

func policyReview(author string, reviewers ...string) *store.Review {
	return &store.Review{ReviewID: "R1", Repo: capabilityTestRepo, Status: store.StatusOpen,
		PositionInStack: 1, AuthorULID: author, ReviewerULIDs: reviewers,
		Patchsets: []store.Patchset{{Num: 1}}}
}

func activeLGTMs(reviewers ...string) map[string]projection.LGTM {
	m := map[string]projection.LGTM{}
	for _, r := range reviewers {
		m[r] = projection.LGTM{Reviewer: r, Status: "active"}
	}
	return m
}

func TestCapabilitiesFollowApprovalPolicy(t *testing.T) {
	writer := CallerUser{ULID: "U_WRITER"}
	owner := CallerUser{ULID: "U_AUTHOR"}
	for _, tt := range []struct {
		name     string
		policy   string
		off      bool
		rev      *store.Review
		lgtms    map[string]projection.LGTM
		caller   CallerUser
		blocked  string
		approval *LandApproval
	}{
		{name: "no file, one LGTM lands", rev: policyReview("U_WRITER"), lgtms: activeLGTMs("U_REVIEWER"), caller: writer},
		{name: "no file, owner lands unapproved", rev: policyReview("U_AUTHOR"), caller: owner},
		{name: "no file, no LGTM lands", rev: policyReview("U_WRITER"), caller: writer},
		{name: "lgtms(1), no LGTM", policy: starOf("lgtms(1)"), rev: policyReview("U_WRITER"), caller: writer, blocked: "no_lgtm",
			approval: &LandApproval{ReviewID: "R1", LGTMsNeeded: 1, WaitingOn: []string{}, Summary: "needs an LGTM"}},
		{name: "lgtms(2), one LGTM", policy: starOf("lgtms(2)"), rev: policyReview("U_WRITER"),
			lgtms: activeLGTMs("U_REVIEWER"), caller: writer, blocked: "no_lgtm",
			approval: &LandApproval{ReviewID: "R1", LGTMs: 1, LGTMsNeeded: 2, WaitingOn: []string{}, Summary: "needs 1 more LGTM (1 of 2)"}},
		{name: "lgtms(2), two LGTMs", policy: starOf("lgtms(2)"), rev: policyReview("U_WRITER"),
			lgtms: activeLGTMs("U_REVIEWER", "U_DEV2"), caller: writer},
		{name: "OWNERS_BYPASS = False, owner needs an LGTM", policy: starOf("lgtms(1)"), off: true,
			rev: policyReview("U_AUTHOR"), caller: owner, blocked: "no_lgtm",
			approval: &LandApproval{ReviewID: "R1", LGTMsNeeded: 1, WaitingOn: []string{}, Summary: "needs an LGTM"}},
		{name: "requested reviewer by handle", policy: starOf("reviewers()"),
			rev: policyReview("U_WRITER", "dev2"), lgtms: activeLGTMs("U_REVIEWER"), caller: writer, blocked: "reviewers_pending",
			approval: &LandApproval{ReviewID: "R1", LGTMs: 1, WaitingOn: []string{"dev2"}, Summary: "waiting on dev2"}},
		{name: "invalid policy blocks a writer", policy: "[approvals]\nmin_lgtms = 1\n", rev: policyReview("U_WRITER"),
			lgtms: activeLGTMs("U_REVIEWER"), caller: writer, blocked: "policy_invalid",
			approval: &LandApproval{ReviewID: "R1", WaitingOn: []string{}, Summary: "the landing policy is invalid"}},
		{name: "invalid policy, owner lands", policy: "[approvals]\nmin_lgtms = 1\n", rev: policyReview("U_AUTHOR"), caller: owner},
	} {
		t.Run(tt.name, func(t *testing.T) {
			deps := depsWithPolicy(t, tt.policy)
			if tt.off {
				deps = ownersBypassOff(deps, tt.rev)
			}
			caps := computeCapabilities(context.Background(), deps, tt.rev, nil, nil, tt.lgtms, nil, nil, tt.caller)
			if tt.approval != nil && tt.approval.Summary != "" && tt.approval.Needs == nil {
				// Each case misses one thing: Needs is the summary, named
				// as the policy package names it (its own tests check how).
				if caps.LandApproval == nil || len(caps.LandApproval.Needs) != 1 || caps.LandApproval.Needs[0].Text != tt.approval.Summary {
					t.Fatalf("land_approval = %+v; want one need, %q", caps.LandApproval, tt.approval.Summary)
				}
				tt.approval.Needs = caps.LandApproval.Needs
			}
			got := ""
			if caps.LandBlockedBy != nil {
				got = *caps.LandBlockedBy
			}
			if got != tt.blocked || caps.CanLand != (tt.blocked == "") {
				t.Fatalf("can_land %v blocked %q; want blocked %q", caps.CanLand, got, tt.blocked)
			}
			if !reflect.DeepEqual(caps.LandApproval, tt.approval) {
				t.Fatalf("land_approval = %+v; want %+v", caps.LandApproval, tt.approval)
			}
			if len(caps.LandTargets) != 1 || !reflect.DeepEqual(caps.LandTargets[0].LandApproval, tt.approval) {
				t.Fatalf("land target = %+v; want the same approval", caps.LandTargets)
			}
		})
	}
}

// A pull request's merge is offered by the approval rule a land of its
// review meets: a writer waits on lgtms(1), an LGTM from another writer
// meets it, and an owner may merge past it (the owner bypass), never by
// the "land anyway" native bypass flag.
func TestCanMergePRFollowsApprovalPolicy(t *testing.T) {
	deps := depsWithPolicy(t, starOf("lgtms(1)"))
	pr := policyReview("U_BOT")
	pr.Origin, pr.OriginRef, pr.BranchName = "github-pr", "12", "gh-pr/12"
	writer, owner := CallerUser{ULID: "U_WRITER"}, CallerUser{ULID: "U_AUTHOR"}
	if caps := computeCapabilities(context.Background(), deps, pr, nil, nil, nil, nil, nil, writer); caps.CanMergePR {
		t.Fatal("can_merge_pr = true for a writer on an unapproved pull request")
	}
	if caps := computeCapabilities(context.Background(), deps, pr, nil, nil, activeLGTMs("U_REVIEWER"), nil, nil, writer); !caps.CanMergePR {
		t.Fatal("can_merge_pr = false with another writer's LGTM")
	}
	caps := computeCapabilities(context.Background(), deps, pr, nil, nil, nil, nil, nil, owner)
	if !caps.CanMergePR || caps.CanBypassApprovals || caps.CanLand {
		t.Fatalf("owner caps = merge %v bypass %v land %v; want merge only", caps.CanMergePR, caps.CanBypassApprovals, caps.CanLand)
	}
}

// The page's approval verdict is the policy's, with no owner bypass: an
// owner's own unapproved review is not approved, and one LGTM under
// lgtms(2) is not enough.
func TestReviewApprovalIsCallerIndependent(t *testing.T) {
	deps := depsWithPolicy(t, starOf("lgtms(2)"))
	rec, _ := deps.Repos.Get(context.Background(), "tester", "demo")
	file := reviewPolicyFile(deps, rec)
	if st := reviewApproval(context.Background(), deps, rec, file, policyReview("U_WRITER"), activeLGTMs("U_REVIEWER")); st.Approved() || st.Summary() != "needs 1 more LGTM (1 of 2)" {
		t.Fatalf("one of two LGTMs = %+v; want not approved", st)
	}
	if st := reviewApproval(context.Background(), deps, rec, file, policyReview("U_WRITER"), activeLGTMs("U_REVIEWER", "U_DEV2")); !st.Approved() {
		t.Fatalf("two LGTMs = %+v; want approved", st)
	}
	one := *requireOneLGTM(deps).landingPolicy
	if st := reviewApproval(context.Background(), deps, rec, one, policyReview("U_AUTHOR"), nil); st.Approved() {
		t.Fatal("owner's own unapproved review reads approved; the badge must not apply the owner bypass")
	}
}

func TestGetReviewCarriesApproval(t *testing.T) {
	resetReviewAggregateCacheForTests()
	deps, callerULID := newDeps(t)
	agg, _, err := GetReview(context.Background(), deps, "tester", "demo", "R1", "", "", callerULID)
	if err != nil {
		t.Fatal(err)
	}
	// No policy file: the default needs no LGTM, so R1 is approved as is.
	if agg.Approval == nil || !agg.Approval.Approved || agg.Approval.LGTMsNeeded != 0 {
		t.Fatalf("approval = %+v; want approved, needs 0", agg.Approval)
	}
	if approved, ok := agg.StackApproved["R1"]; !ok || !approved {
		t.Fatalf("stack_approved = %v; want R1 true", agg.StackApproved)
	}
	// Approved with nobody's LGTM: the counts say so, so the page can tell
	// "meets the policy" from "has an LGTM".
	if agg.Approval.LGTMs != 0 {
		t.Fatalf("approval lgtms = %d; want 0", agg.Approval.LGTMs)
	}
	if n, ok := agg.StackLGTMs["R1"]; !ok || n != 0 {
		t.Fatalf("stack_lgtms = %v; want R1 0", agg.StackLGTMs)
	}
}

// A git failure reading the policy shows the land blocked with
// policy_unavailable, never the default rules; a failed policy-file diff
// (which the snapshot reports as touching one) needs an owner's LGTM.
func TestCapabilitiesFailTowardBlocked(t *testing.T) {
	writer := CallerUser{ULID: "U_WRITER"}
	bogus := depsWithPolicy(t, "")
	unavailable := reviewpolicy.UnavailableFile(errors.New("read landing policy: no repo"))
	bogus.landingPolicy = &unavailable
	caps := computeCapabilities(context.Background(), bogus, policyReview("U_WRITER"), nil, nil, activeLGTMs("U_REVIEWER"), nil, nil, writer)
	if caps.CanLand || caps.LandBlockedBy == nil || *caps.LandBlockedBy != "policy_unavailable" {
		t.Fatalf("unreadable policy: can_land %v blocked %v; want policy_unavailable", caps.CanLand, caps.LandBlockedBy)
	}
	if caps.LandApproval == nil || caps.LandApproval.Summary != "can't read the landing policy, try again" {
		t.Fatalf("land_approval = %+v", caps.LandApproval)
	}

	deps := depsWithPolicy(t, "")
	deps.touches = map[string]bool{"R1": true}
	deps.policyChanges = map[string]gitserver.PolicyChange{"R1": {}}
	rev := policyReview("U_WRITER")
	caps = computeCapabilities(context.Background(), deps, rev, nil, nil, activeLGTMs("U_REVIEWER"), nil, nil, writer)
	if caps.LandBlockedBy == nil || *caps.LandBlockedBy != "owners_approval_required" {
		t.Fatalf("failed policy-file diff: blocked %v; want owners_approval_required", caps.LandBlockedBy)
	}

	// The snapshot could not read what it changes for policy.star either,
	// so whether it brings a broken one is unknown: policy_unavailable.
	deps = depsWithPolicy(t, "")
	deps.touches = map[string]bool{"R1": true}
	deps.policyChanges = nil
	caps = computeCapabilities(context.Background(), deps, rev, nil, nil, activeLGTMs("U_REVIEWER"), nil, nil, writer)
	if caps.LandBlockedBy == nil || *caps.LandBlockedBy != "policy_unavailable" {
		t.Fatalf("unread policy.star change: blocked %v; want policy_unavailable", caps.LandBlockedBy)
	}
}

// An org member's LGTM counts on the org's repos once the deps list the
// org's members: the page's verdict, the land capability and the
// aggregate cache key all see it. A disabled member is never counted.
func TestReviewApprovalCountsOrgMembers(t *testing.T) {
	deps := depsWithPolicy(t, starOf("lgtms(1)"))
	us := deps.Users.(policyUsers).byULID
	us["U_ORG"] = &users.User{ULID: "U_ORG", Handle: "orgdev"}
	us["U_GONE"] = &users.User{ULID: "U_GONE", Handle: "gone", Disabled: true}
	rec, _ := deps.Repos.Get(context.Background(), "tester", "demo")
	file := reviewPolicyFile(deps, rec)
	if st := reviewApproval(context.Background(), deps, rec, file, policyReview("U_WRITER"), activeLGTMs("U_ORG")); st.Approved() {
		t.Fatalf("no org members wired: %+v; want not approved", st)
	}
	keyBefore := accessKey(context.Background(), deps, rec, "U_WRITER")

	deps.OrgMembersOf = func(_ context.Context, org string) ([]registry.OrgMember, error) {
		if org != "tester" {
			return nil, nil
		}
		return []registry.OrgMember{{OrgHandle: org, UserULID: "U_ORG", Role: registry.OrgRoleMember},
			{OrgHandle: org, UserULID: "U_GONE", Role: registry.OrgRoleMember}}, nil
	}
	if st := reviewApproval(context.Background(), deps, rec, file, policyReview("U_WRITER"), activeLGTMs("U_ORG")); !st.Approved() || st.LGTMs != 1 {
		t.Fatalf("org member LGTM: %+v; want approved with 1", st)
	}
	if st := reviewApproval(context.Background(), deps, rec, file, policyReview("U_WRITER"), activeLGTMs("U_GONE")); st.Approved() {
		t.Fatalf("disabled org member LGTM: %+v; want not approved", st)
	}
	caps := computeCapabilities(context.Background(), deps, policyReview("U_WRITER"), nil, nil, activeLGTMs("U_ORG"), nil, nil, CallerUser{ULID: "U_WRITER"})
	if !caps.CanLand {
		t.Fatalf("org member LGTM: can_land false, blocked %v", caps.LandBlockedBy)
	}
	if keyBefore == accessKey(context.Background(), deps, rec, "U_WRITER") {
		t.Fatal("access key ignores the org's members; a cached verdict would outlive a membership change")
	}
}

// A policy.star that fails on a review blocks its land for an owner too,
// bypass and all (with no result there is no OWNERS_BYPASS to read), and
// the land capability says why; a land that changes policy.star is the
// fix, which the owner may land under the defaults.
func TestCapabilitiesScriptErrorNeedsTheFix(t *testing.T) {
	owner := CallerUser{ULID: "U_AUTHOR"}
	deps := depsWithPolicy(t, "")
	f := reviewpolicy.FileFromConfig(map[string][]byte{policyscript.Path: []byte("def review(r):\n    return [r.nope]\n")}, deps.repo)
	if !f.HasScript() {
		t.Fatal("script file not read")
	}
	deps.landingPolicy = &f
	deps.policyChanges = map[string]gitserver.PolicyChange{"R1": {}, "R2": {TouchesScript: true}}
	r1, r2 := policyReview("U_WRITER"), policyReview("U_WRITER")
	r1.BranchName, r2.BranchName = "feat", "feat"
	r2.ReviewID, r2.PositionInStack = "R2", 2
	siblings := []*store.Review{r1, r2}

	caps := computeCapabilities(context.Background(), deps, r1, nil, nil, nil, nil, siblings, owner)
	if caps.CanLand || caps.LandBlockedBy == nil || *caps.LandBlockedBy != "policy_invalid" ||
		caps.LandApproval == nil || caps.LandApproval.Summary != "the landing policy fails: .gitstack/policy.star:2:14: review has no .nope field or method" {
		t.Fatalf("R1 alone: can_land %v blocked %v approval %+v; want policy_invalid", caps.CanLand, caps.LandBlockedBy, caps.LandApproval)
	}
	if caps.CanBypassApprovals {
		t.Error("can_bypass_approvals on; a failing script lets no owner past")
	}
	targets := map[string]LandTarget{}
	for _, lt := range caps.LandTargets {
		targets[lt.ReviewID] = lt
	}
	if lt := targets["R2"]; !lt.CanLand || lt.ReviewCount != 2 {
		t.Errorf("landing through R2, which fixes policy.star: %+v; want can_land with 2 reviews", lt)
	}
	if lt := targets["R1"]; lt.CanLand || lt.LandBlockedBy == nil || *lt.LandBlockedBy != "policy_invalid" {
		t.Errorf("landing R1 alone: %+v; want policy_invalid", lt)
	}
}

// A policy.star that could not run because the request was cancelled
// gives the context's error rather than a stack with no checks, which
// would hide Approve CI and offer Land. A script that fails otherwise
// still adds nothing; its approval shows the failure.
func TestStackScriptChecksCancelled(t *testing.T) {
	file := reviewpolicy.File{Script: []byte(oneLGTMScript)}
	rev := &store.Review{ReviewID: "R1", Status: store.StatusOpen}
	failing := func(run func() error) Deps {
		return Deps{scripts: map[string]reviewpolicy.ScriptFns{"R1": {Script: func() (policyscript.Result, error) {
			return policyscript.Result{}, run()
		}}}}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cut := failing(func() error { cancel(); return reviewpolicy.ErrChangeUnavailable })
	if _, _, _, err := stackScriptChecks(ctx, cut, file, []*store.Review{rev}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled run: err = %v; want context.Canceled", err)
	}

	broken := failing(func() error { return errors.New("script: boom") })
	names, _, _, err := stackScriptChecks(context.Background(), broken, file, []*store.Review{rev})
	if err != nil || len(names["R1"]) != 0 {
		t.Fatalf("failed run = %v, %v; want no checks and no error", names, err)
	}
}

// Under OWNERS_BYPASS = False the repo's only owner may land their own
// change to the policy once it meets the rest of the policy, here a
// writer's LGTM, so the review page offers them Land.
func TestCanLandOnlyOwnersPolicyChange(t *testing.T) {
	rev := policyReview("U_AUTHOR")
	deps := depsWithPolicy(t, starOf("lgtms(1)"))
	deps.touches = map[string]bool{rev.ReviewID: true}
	deps = ownersBypassOff(deps, rev)
	owner := CallerUser{ULID: "U_AUTHOR"}
	caps := computeCapabilities(context.Background(), deps, rev, nil, nil, nil, nil, nil, owner)
	if caps.CanLand || caps.LandBlockedBy == nil || *caps.LandBlockedBy != "no_lgtm" {
		t.Fatalf("with no LGTM: can_land %v blocked %v; want blocked no_lgtm", caps.CanLand, caps.LandBlockedBy)
	}
	caps = computeCapabilities(context.Background(), deps, rev, nil, nil, activeLGTMs("U_REVIEWER"), nil, nil, owner)
	if !caps.CanLand || caps.LandBlockedBy != nil {
		t.Fatalf("with a writer's LGTM: can_land %v blocked %v; want can_land", caps.CanLand, caps.LandBlockedBy)
	}
	// The org's member list could not be read: it may hold another owner,
	// so the change waits for an owner's LGTM.
	caps = computeCapabilities(context.Background(), withUnreadOrgMembers(deps), rev, nil, nil, activeLGTMs("U_REVIEWER"), nil, nil, owner)
	if caps.CanLand || caps.LandBlockedBy == nil || *caps.LandBlockedBy != "owners_approval_required" {
		t.Fatalf("with the member list unread: can_land %v blocked %v; want blocked owners_approval_required", caps.CanLand, caps.LandBlockedBy)
	}
}
