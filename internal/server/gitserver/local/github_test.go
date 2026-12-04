package local

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// fixedRemote is a Credentials that hands out one remote for every repo.
type fixedRemote struct {
	remote gitserver.Remote
	err    error
	calls  int
}

func (f *fixedRemote) MirrorCredentials(context.Context, gitserver.RepoID) (gitserver.Remote, error) {
	f.calls++
	return f.remote, f.err
}

// mirrorFixture is a forge repo dev/repo and a bare "GitHub" mirror that
// share base on main; c1 and c2 extend base on the forge only. The forge
// repo is in the truth of the test's storage core, bare its workbench
// (storeOnCore). The truth stores only what a ref reaches, so c2 and x1
// (and c1 under c2) are kept there under refs of the fixture's own, as
// the volume repo held them as objects no ref named.
type mirrorFixture struct {
	srv        *Server
	creds      *fixedRemote
	bare, gh   string
	base       string
	c1, c2, x1 string // x1 diverges from base
}

func newMirrorFixture(t *testing.T) mirrorFixture {
	t.Helper()
	onCore(t)
	root := t.TempDir()
	f := mirrorFixture{
		bare: repotest.Path(root, "dev", "repo"),
		gh:   filepath.Join(t.TempDir(), "gh.git"),
	}
	for _, dir := range []string{f.bare, f.gh} {
		if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", dir).CombinedOutput(); err != nil {
			t.Fatalf("init: %v\n%s", err, out)
		}
	}
	ids := gittest.WriteCommits(t, f.bare,
		gittest.Commit{Ref: "refs/heads/main", Files: map[string]string{"a": "a\n"}, Message: "base"},
		gittest.Commit{Parent: ":1", Files: map[string]string{"b": "b\n"}, Message: "c1"},
		gittest.Commit{Parent: ":2", Files: map[string]string{"c": "c\n"}, Message: "c2"},
		gittest.Commit{Parent: ":1", Files: map[string]string{"x": "x\n"}, Message: "x1"},
	)
	f.base, f.c1, f.c2, f.x1 = ids[0], ids[1], ids[2], ids[3]
	git(t, f.bare, "update-ref", "refs/fixture/c2", f.c2)
	git(t, f.bare, "update-ref", "refs/fixture/x1", f.x1)
	git(t, f.bare, "push", f.gh, "refs/heads/main:refs/heads/main")
	f.creds = &fixedRemote{remote: gitserver.Remote{URL: f.gh, Enabled: true}}
	f.srv = New(root, WithCredentials(f.creds))
	storeOnCore(t, f.bare)
	return f
}

var devRepo = repotest.RepoID("dev", "repo")

func tipOf(t *testing.T, bare, ref string) string {
	t.Helper()
	out, err := exec.Command("git", "--git-dir", bare, "rev-parse", "--verify", "--quiet", ref).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func pushOne(t *testing.T, f mirrorFixture, mv gitserver.MirrorMove) gitserver.MirrorOutcome {
	t.Helper()
	outs, err := f.srv.MirrorPush(context.Background(), devRepo, []gitserver.MirrorMove{mv})
	if err != nil || len(outs) != 1 {
		t.Fatalf("MirrorPush = %v, %v", outs, err)
	}
	return outs[0]
}

// MirrorPush leases, refuses a stale lease even when the mirror sits at an
// ancestor of the new commit, converges when the mirror already has it,
// forces when told to, creates only an absent branch and treats deleting an
// absent branch as done.
func TestMirrorPushLeases(t *testing.T) {
	f := newMirrorFixture(t)

	// Leased on what the mirror has: fast-forward.
	if out := pushOne(t, f, gitserver.MirrorMove{Branch: "main", New: f.c1, Lease: f.base}); !out.OK || out.SHA != f.c1 {
		t.Fatalf("leased push = %+v", out)
	}
	// A stale lease is refused even though the mirror (at c1) is an
	// ancestor of c2: that is also what a rollback on GitHub looks like.
	if out := pushOne(t, f, gitserver.MirrorMove{Branch: "main", New: f.c2, Lease: f.base}); out.OK {
		t.Fatalf("stale-lease push over an ancestor = %+v; want refused", out)
	}
	if got := tipOf(t, f.gh, "refs/heads/main"); got != f.c1 {
		t.Fatalf("mirror main = %s; want it left at %s", got, f.c1)
	}
	// Leased on what the mirror has, it lands; repeated with the stale
	// lease once the mirror has c2, it converges.
	if out := pushOne(t, f, gitserver.MirrorMove{Branch: "main", New: f.c2, Lease: f.c1}); !out.OK {
		t.Fatalf("leased push = %+v", out)
	}
	if out := pushOne(t, f, gitserver.MirrorMove{Branch: "main", New: f.c2, Lease: f.base}); !out.OK {
		t.Fatalf("push of what the mirror already has = %+v; want converged", out)
	}
	// A diverged target with a stale lease is refused, untouched.
	out := pushOne(t, f, gitserver.MirrorMove{Branch: "main", New: f.x1, Lease: f.base})
	if out.OK || !strings.Contains(out.Error, "stale info") {
		t.Fatalf("diverged push = %+v; want stale-info refusal", out)
	}
	if got := tipOf(t, f.gh, "refs/heads/main"); got != f.c2 {
		t.Fatalf("refused push moved the mirror to %s", got)
	}
	// Force overrides.
	if out := pushOne(t, f, gitserver.MirrorMove{Branch: "main", New: f.x1, Force: true}); !out.OK {
		t.Fatalf("forced push = %+v", out)
	}
	// An empty lease creates only an absent branch: an existing one is
	// refused.
	if out := pushOne(t, f, gitserver.MirrorMove{Branch: "feat", New: f.c1}); !out.OK {
		t.Fatalf("create = %+v", out)
	}
	if out := pushOne(t, f, gitserver.MirrorMove{Branch: "feat", New: f.x1}); out.OK {
		t.Fatalf("create over a diverged branch = %+v; want refused", out)
	}
	// Deletes, twice: the second finds nothing and counts as done.
	for i := 0; i < 2; i++ {
		if out := pushOne(t, f, gitserver.MirrorMove{Branch: "feat"}); !out.OK {
			t.Fatalf("delete %d = %+v", i, out)
		}
	}
	if got := tipOf(t, f.gh, "refs/heads/feat"); got != "" {
		t.Fatalf("mirror feat = %s after delete", got)
	}
}

// A credentials failure is every move's outcome, with the callback's text.
func TestMirrorPushCredentialsFailure(t *testing.T) {
	f := newMirrorFixture(t)
	f.creds.err = errors.New("installation token: 401")
	outs, err := f.srv.MirrorPush(context.Background(), devRepo, []gitserver.MirrorMove{
		{Branch: "main", New: f.c1, Lease: f.base}, {Branch: "x", New: f.c1},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, out := range outs {
		if out.OK || out.Error != "installation token: 401" {
			t.Fatalf("outcome = %+v; want the credentials error", out)
		}
	}
	if f.creds.calls != 1 {
		t.Fatalf("credentials asked %d times; want once per call", f.creds.calls)
	}
	if _, err := f.srv.MirrorPush(context.Background(), gitserver.RepoID{Namespace: "nope"}, nil); !errors.Is(err, gitserver.ErrRepoNotFound) {
		t.Fatalf("bad repo err = %v", err)
	}
}

// Pull fast-forwards and forces only what it is told; prune deletes a
// merged branch on both sides and keeps protected ones.
func TestPullAndPrune(t *testing.T) {
	f := newMirrorFixture(t)
	ctx := context.Background()
	git(t, f.bare, "push", f.gh, f.c1+":refs/heads/main", f.x1+":refs/heads/side")
	git(t, f.bare, "update-ref", "refs/heads/side", f.c2)
	sendToCore(t, f.bare, "refs/heads/side")

	acts, err := f.srv.Pull(ctx, gitserver.PullBranchesRequest{Repo: devRepo, Force: []string{"side"}})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, a := range acts {
		got[a.Branch] = a.Action
	}
	if got["main"] != gitserver.PullFastForward || got["side"] != gitserver.PullForced {
		t.Fatalf("pull actions = %v", got)
	}
	if tipOf(t, coreDir(t, f.bare), "refs/heads/side") != f.x1 || tipOf(t, coreDir(t, f.bare), "refs/heads/main") != f.c1 {
		t.Fatal("pull did not apply")
	}

	git(t, f.bare, "update-ref", "refs/heads/merged", f.base)
	git(t, f.bare, "update-ref", "refs/heads/kept", f.base)
	git(t, f.bare, "push", f.gh, f.base+":refs/heads/merged")
	sendToCore(t, f.bare, "refs/heads/merged", "refs/heads/kept")
	prune, err := f.srv.PruneMerged(ctx, gitserver.PruneRequest{Repo: devRepo, BaseBranch: "main", Keep: []string{"kep*"}})
	if err != nil {
		t.Fatal(err)
	}
	got = map[string]string{}
	for _, a := range prune.Actions {
		got[a.Branch] = a.Action
	}
	if got["merged"] != "deleted" || got["kept"] != "kept-protected" || got["main"] != "kept-protected" {
		t.Fatalf("prune actions = %v", got)
	}
	if tipOf(t, coreDir(t, f.bare), "refs/heads/merged") != "" || tipOf(t, f.gh, "refs/heads/merged") != "" {
		t.Fatal("merged branch survived")
	}

	// The base branch's [prune] keep globs protect too; an invalid
	// policy.toml refuses the prune.
	// On the pulled main (c1, which the workbench holds too).
	withPolicy := gittest.WriteCommits(t, f.bare, gittest.Commit{
		Ref: "refs/heads/main", Parent: tipOf(t, coreDir(t, f.bare), "refs/heads/main"),
		Files: map[string]string{".gitstack/policy.toml": "[prune]\nkeep = [\"rel*\"]\n"}, Message: "policy",
	})[0]
	git(t, f.bare, "update-ref", "refs/heads/release", f.base)
	sendToCore(t, f.bare, "refs/heads/main", "refs/heads/release")
	prune, err = f.srv.PruneMerged(ctx, gitserver.PruneRequest{Repo: devRepo, BaseBranch: "main", DryRun: true})
	if err != nil || len(prune.PolicyKeep) != 1 {
		t.Fatalf("prune with policy = %+v, %v", prune, err)
	}
	for _, a := range prune.Actions {
		if a.Branch == "release" && a.Action != "kept-policy" {
			t.Fatalf("release = %q; want kept-policy", a.Action)
		}
	}
	gittest.WriteCommits(t, f.bare, gittest.Commit{
		Ref: "refs/heads/main", Parent: withPolicy,
		Files: map[string]string{".gitstack/policy.toml": "[prune\n"}, Message: "broken policy",
	})
	sendToCore(t, f.bare, "refs/heads/main")
	var refusal *gitserver.Refusal
	if _, err := f.srv.PruneMerged(ctx, gitserver.PruneRequest{Repo: devRepo, BaseBranch: "main", DryRun: true}); !errors.As(err, &refusal) || refusal.Code != "policy_invalid" {
		t.Fatalf("prune with invalid policy = %v; want policy_invalid", err)
	}

	f.creds.err = errors.New("no token")
	var step *gitserver.StepError
	if _, err := f.srv.Pull(ctx, gitserver.PullBranchesRequest{Repo: devRepo}); !errors.As(err, &step) || step.Step != "remote_url" {
		t.Fatalf("pull without credentials = %v; want remote_url step", err)
	}
}

// FollowBranchDelete deletes a finished branch whose tip GitHub had, and
// keeps the base branch, managed branches, open stacks and moved tips.
func TestFollowBranchDelete(t *testing.T) {
	f := newMirrorFixture(t)
	ctx := context.Background()
	follow := func(branch, deleted string, allowFetch bool) string {
		t.Helper()
		got, err := f.srv.FollowBranchDelete(ctx, gitserver.FollowBranchDeleteRequest{
			Repo: devRepo, Branch: branch, DeletedSHA: deleted, BaseBranch: "main", AllowFetch: allowFetch,
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, b := range []string{"done", "behind", "moved", "open", "gh-pr/3"} {
		git(t, f.bare, "update-ref", "refs/heads/"+b, f.c1)
		sendToCore(t, f.bare, "refs/heads/"+b)
	}
	if _, err := storetest.SaveReview(ctx, f.bare, &store.Review{
		ReviewID: "R1", Repo: "dev/repo", BranchName: "open", BaseBranch: "main", PositionInStack: 1,
		Status: store.StatusOpen, CreatedAt: "2026-05-17T10:00:00Z", DefaultMergeKind: "squash",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: f.c1}},
	}, ""); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		branch, deleted, want string
	}{
		{"main", f.base, gitserver.BranchDeleteKeptDefault},
		{"gh-pr/3", f.c1, gitserver.BranchDeleteKeptManaged},
		{"gitstack/ci/R1", f.c1, gitserver.BranchDeleteKeptManaged},
		{"open", f.c1, gitserver.BranchDeleteKeptOpenReviews},
		{"moved", f.base, gitserver.BranchDeleteKeptTipMoved},
		{"behind", f.c2, gitserver.BranchDeleteDeleted},
		{"done", f.c1, gitserver.BranchDeleteDeleted},
		{"done", f.c1, gitserver.BranchDeleteAbsent},
	}
	for _, c := range cases {
		if got := follow(c.branch, c.deleted, false); got != c.want {
			t.Errorf("follow %s at %s = %q; want %q", c.branch, c.deleted, got, c.want)
		}
	}

	// A deleted tip the forge lacks is fetched only when allowed.
	ghOnly := gittest.WriteCommits(t, f.gh, gittest.Commit{Parent: f.base, Files: map[string]string{"g": "g\n"}, Message: "gh only"})[0]
	git(t, f.bare, "update-ref", "refs/heads/stale", f.base)
	sendToCore(t, f.bare, "refs/heads/stale")
	if got := follow("stale", ghOnly, false); got != gitserver.BranchDeleteKeptUnverified {
		t.Fatalf("unfetchable tip = %q", got)
	}
	git(t, f.gh, "update-ref", "refs/pull/1/head", ghOnly)
	if got := follow("stale", ghOnly, true); got != gitserver.BranchDeleteDeleted {
		t.Fatalf("fetched tip = %q", got)
	}
}

// RequestCI records the latest tip of an open, non-head review, reports a
// repeat, and refuses the rest; the reads and the drop see the record.
func TestCIRequests(t *testing.T) {
	f := newMirrorFixture(t)
	ctx := context.Background()
	git(t, f.bare, "update-ref", "refs/heads/feat", f.c2)
	sendToCore(t, f.bare, "refs/heads/feat")
	save := func(id, status, tip, origin string) {
		t.Helper()
		if _, err := storetest.SaveReview(ctx, f.bare, &store.Review{
			ReviewID: id, Repo: "dev/repo", BranchName: "feat", BaseBranch: "main", PositionInStack: 1,
			Status: status, Origin: origin, CreatedAt: "2026-05-17T10:00:00Z", DefaultMergeKind: "squash",
			Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: tip}},
		}, ""); err != nil {
			t.Fatal(err)
		}
	}
	save("R1", store.StatusOpen, f.c1, "")
	save("R2", store.StatusOpen, f.c2, "")
	save("R3", store.StatusLanded, f.c1, "")
	save("R4", store.StatusOpen, f.c1, "github-pr")
	// A lane's code reaches GitHub only through a land: gs review ci would
	// push it to the mirror, where its workflows run with the repo's
	// secrets.
	if _, err := storetest.SaveReview(ctx, f.bare, &store.Review{
		ReviewID: "R5", Repo: "dev/repo", BranchName: refs.LaneStack(laneULID, "feat").Key(), BaseBranch: "main", PositionInStack: 1,
		Status: store.StatusOpen, CreatedAt: "2026-05-17T10:00:00Z", DefaultMergeKind: "squash",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: f.c1}},
	}, ""); err != nil {
		t.Fatal(err)
	}

	req, err := f.srv.RequestCI(ctx, devRepo, "R1")
	if err != nil || req.TipSHA != f.c1 || req.Already {
		t.Fatalf("first request = %+v, %v", req, err)
	}
	if req, err := f.srv.RequestCI(ctx, devRepo, "R1"); err != nil || !req.Already {
		t.Fatalf("repeat request = %+v, %v; want already", req, err)
	}
	for id, code := range map[string]string{"R2": "ci_branch_head", "R3": "not_open", "R4": "pr_ci", "R5": "lane_ci"} {
		var refusal *gitserver.Refusal
		if _, err := f.srv.RequestCI(ctx, devRepo, id); !errors.As(err, &refusal) || refusal.Code != code {
			t.Errorf("request %s = %v; want %s", id, err, code)
		}
	}
	if _, err := f.srv.RequestCI(ctx, devRepo, "R9"); !errors.Is(err, gitserver.ErrReviewNotFound) {
		t.Errorf("request R9 = %v; want ErrReviewNotFound", err)
	}
	// A writer's land or CI approval may request a lane's CI, but only at
	// the tip they let run: a patchset pushed since is refused.
	var refusal *gitserver.Refusal
	if _, err := f.srv.RequestLandCI(ctx, devRepo, "R5", f.c2); !errors.As(err, &refusal) || refusal.Code != "tip_moved" {
		t.Errorf("lane request at a stale tip = %v; want tip_moved", err)
	} else if want := "R5 has a new patchset since its CI was approved; approve it again"; refusal.Message != want {
		t.Errorf("lane request at a stale tip says %q; want %q", refusal.Message, want)
	}
	if req, err := f.srv.RequestLandCI(ctx, devRepo, "R5", f.c1); err != nil || req.TipSHA != f.c1 {
		t.Errorf("lane request at its tip = %+v, %v", req, err)
	}
	if err := f.srv.DropCIRequest(ctx, devRepo, "R5", f.c1); err != nil {
		t.Fatal(err)
	}
	// A pull request's review is an outsider's code too: a writer's
	// approval requests its CI at the tip they approved, and only then.
	// Its gh-pr/<n> branch is never mirrored, so its head is no reason
	// to refuse (R6 is the head of feat).
	save("R6", store.StatusOpen, f.c2, "github-pr")
	if _, err := f.srv.RequestLandCI(ctx, devRepo, "R4", f.c2); !errors.As(err, &refusal) || refusal.Code != "tip_moved" {
		t.Errorf("pull request request at a stale tip = %v; want tip_moved", err)
	}
	if _, err := f.srv.RequestLandCI(ctx, devRepo, "R4", ""); !errors.As(err, &refusal) || refusal.Code != "tip_required" {
		t.Errorf("pull request request with no tip = %v; want tip_required", err)
	}
	for id, tip := range map[string]string{"R4": f.c1, "R6": f.c2} {
		if req, err := f.srv.RequestLandCI(ctx, devRepo, id, tip); err != nil || req.TipSHA != tip {
			t.Errorf("pull request %s request at its tip = %+v, %v", id, req, err)
		}
		if err := f.srv.DropCIRequest(ctx, devRepo, id, tip); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.srv.RequestLandCI(ctx, devRepo, "R1", ""); !errors.As(err, &refusal) || refusal.Code != "not_a_lane" {
		t.Errorf("land request on an owner stack = %v; want not_a_lane", err)
	}

	reqs, err := f.srv.CIRequests(ctx, devRepo)
	if err != nil || len(reqs) != 1 || reqs["R1"] != f.c1 {
		t.Fatalf("requests = %v, %v", reqs, err)
	}
	if stale, err := f.srv.StaleCIRequests(ctx, devRepo); err != nil || len(stale) != 0 {
		t.Fatalf("stale = %v, %v; want none", stale, err)
	}
	if err := storetest.Mutate(ctx, f.bare, "R1", func(r *store.Review) error {
		r.Status = store.StatusLanded
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if stale, err := f.srv.StaleCIRequests(ctx, devRepo); err != nil || stale["R1"] != f.c1 {
		t.Fatalf("stale after land = %v, %v", stale, err)
	}
	if err := f.srv.DropCIRequest(ctx, devRepo, "R1", f.c2); err == nil {
		t.Fatal("drop at the wrong sha succeeded")
	}
	if err := f.srv.DropCIRequest(ctx, devRepo, "R1", f.c1); err != nil {
		t.Fatal(err)
	}
	if reqs, _ := f.srv.CIRequests(ctx, devRepo); len(reqs) != 0 {
		t.Fatalf("requests after drop = %v", reqs)
	}
}

// A forced pull never takes GitHub's version of the default branch (landed
// commits would be dropped) or of a branch with open reviews (their stack
// sits on GitStack's version); both are reported as kept. Other named
// branches are forced.
func TestForcedPullKeepsDefaultAndOpenReviewBranches(t *testing.T) {
	f := newMirrorFixture(t)
	ctx := context.Background()
	// GitHub moved main, review and other back to base; GitStack has c1.
	for _, b := range []string{"review", "other"} {
		git(t, f.bare, "update-ref", "refs/heads/"+b, f.c1)
		git(t, f.bare, "push", f.gh, f.base+":refs/heads/"+b)
	}
	git(t, f.bare, "update-ref", "refs/heads/main", f.c1)
	sendToCore(t, f.bare, "refs/heads/main", "refs/heads/review", "refs/heads/other")
	if _, err := storetest.SaveReview(ctx, f.bare, &store.Review{
		ReviewID: "R1", Repo: "dev/repo", BranchName: "review", BaseBranch: "main", PositionInStack: 1,
		Status: store.StatusOpen, CreatedAt: "2026-05-17T10:00:00Z", DefaultMergeKind: "squash",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: f.c1}},
	}, ""); err != nil {
		t.Fatal(err)
	}
	acts, err := f.srv.Pull(ctx, gitserver.PullBranchesRequest{
		Repo: devRepo, Force: []string{"main", "review", "other"}, DefaultBranch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, a := range acts {
		got[a.Branch] = a.Action
	}
	if got["main"] != gitserver.PullKeptDefault || got["review"] != gitserver.PullKeptOpenReviews || got["other"] != gitserver.PullForced {
		t.Fatalf("actions = %v", got)
	}
	dir := coreDir(t, f.bare)
	if tipOf(t, dir, "refs/heads/main") != f.c1 || tipOf(t, dir, "refs/heads/review") != f.c1 || tipOf(t, dir, "refs/heads/other") != f.base {
		t.Fatal("pull moved a kept branch, or did not force the other")
	}
}
