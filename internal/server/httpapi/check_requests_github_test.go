package httpapi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/githubactions"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// githubBuilder creates tester/demo's GitHub Actions builder gha, which
// dispatches checks.yml, and answers its id.
func githubBuilder(t *testing.T, c ciTestServer) string {
	t.Helper()
	status, got := c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/builders", map[string]any{"name": "gha", "kind": "github",
		"settings": map[string]string{"workflow": "checks.yml"}})
	if status != 201 {
		t.Fatalf("create builder = %d %v", status, got)
	}
	return got["builder"].(map[string]any)["id"].(string)
}

// readDispatches is the local GitHub's log of workflow dispatches, one
// "<workflow> <ref>" per line.
func readDispatches(t *testing.T, actions string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(actions, "dispatches"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Fields(strings.ReplaceAll(string(b), " ", "|"))
}

// mirrorRef is ref on the GitHub side, "" when it has none.
func mirrorRef(target, ref string) string {
	out, err := newGitCmd(target, "rev-parse", "--verify", "--quiet", ref).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// githubCITest is tester/demo mirrored to a local GitHub, with a GitHub
// Actions builder and a stack feat of two commits, c1 below c2.
type githubCITest struct {
	ciTestServer
	rec             *registry.Repo
	builder         string
	bare            string
	target, actions string
	main, c1, c2    string
}

func newGitHubCITest(t *testing.T) githubCITest {
	t.Helper()
	c := newCITestServer(t)
	c.srv.WithCIRequests(cirequests.NewStore(c.db, c.db))
	bare := registeredBare(t, c.srv, "tester", "demo")
	main := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", main)
	c1 := commitFile(t, bare, main, "a.txt", "a\n")
	c2 := commitFile(t, bare, c1, "b.txt", "b\n")
	mustUpdateRef(t, bare, "refs/heads/feat", c2)
	target, actions := installActionsMirror(t, c.srv, "tester", "demo")
	seedMirrorTarget(t, bare, target, "refs/heads/feat", c2)
	builder := githubBuilder(t, c)
	rec, _ := c.srv.repos.Get(context.Background(), "tester", "demo")
	return githubCITest{ciTestServer: c, rec: rec, builder: builder, bare: bare, target: target, actions: actions, main: main, c1: c1, c2: c2}
}

// request asks gha for lint on R1's range, base..sha, of stack feat.
func (g githubCITest) request(t *testing.T, sha string) cirequests.CheckRequest {
	t.Helper()
	r, err := g.srv.RequestChecks(context.Background(), g.rec, g.builder,
		connect.Target{Kind: connect.TargetReview, Review: "R1", Base: g.main, SHA: sha, Stack: "feat"}, []connect.CheckSpec{{Name: "lint"}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (g githubCITest) get(t *testing.T, id string) cirequests.CheckRequest {
	t.Helper()
	r, ok, err := g.srv.ciRequests.GetCheckRequest(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("request %s: %v %v", id, ok, err)
	}
	return r
}

// A GitHub Actions request runs on its own branch, gitstack/ci/<request>,
// which the mirror puts on GitHub at exactly the request's commit before
// the workflow is dispatched there: a review below the stack's top runs
// its own tip, never the stack branch's head. Only a run on that branch
// answers the request, and once its checks finish the branch goes; so
// does a cancelled request's and an expired one's. A request whose
// deadline passed before it was sent is never sent.
func TestGitHubCheckRequestRunsOnItsOwnBranch(t *testing.T) {
	t.Parallel()
	g := newGitHubCITest(t)
	ctx := context.Background()

	// R1's tip is below feat's head.
	r := g.request(t, g.c1)
	ref := githubapp.CheckRequestRef(r.ID)
	g.srv.deliverCIRequests(ctx)
	if got := mirrorRef(g.target, ref); got != g.c1 {
		t.Fatalf("GitHub's %s = %q; want R1's tip %s", ref, got, g.c1)
	}
	if got := readDispatches(t, g.actions); len(got) != 1 || got[0] != "checks.yml|gitstack/ci/"+r.ID {
		t.Fatalf("dispatches = %v; want checks.yml on the request's branch", got)
	}
	if got := g.get(t, r.ID); got.State != cirequests.StateSent {
		t.Fatalf("after delivery = %+v", got)
	}
	if got := mirrorRef(g.target, "refs/heads/feat"); got != g.c2 {
		t.Fatalf("feat on GitHub = %q; the request moved it", got)
	}

	// A run named for the request on any other branch answers nothing;
	// the one on its branch does, and finishing its only check deletes the
	// branch.
	writeRuns(t, g.actions, g.c1, []githubapp.ActionsRun{
		{ID: 1, CheckSuiteID: 10, DisplayTitle: githubactions.RunName(r.ID), HeadBranch: "feat", HeadSHA: g.c1},
		{ID: 2, CheckSuiteID: 20, DisplayTitle: githubactions.RunName(r.ID), HeadBranch: "gitstack/ci/" + r.ID, HeadSHA: g.c1},
	})
	report := func(suite int64) {
		g.srv.recordActionsResult(ctx, "tester", "demo", githubinbound.Check{Namespace: "tester", Name: "demo", CommitSHA: g.c1,
			CheckName: "lint", Kind: "check_run", GitHubID: suite * 100, Status: "completed", Conclusion: "success", ActionsSuiteID: suite})
	}
	report(10)
	if _, ok, _ := g.srv.checkResults().Result(ctx, r.ID, "lint"); ok {
		t.Fatal("a run on the stack's branch answered the request")
	}
	report(20)
	if res, ok, _ := g.srv.checkResults().Result(ctx, r.ID, "lint"); !ok || res.Outcome != checks.OutcomePass {
		t.Fatalf("result = %+v %v", res, ok)
	}
	waitMirrorRefGone(t, g.target, ref)

	// Cancelled: the cancel's delivery deletes the branch.
	cancelled := g.request(t, g.c2)
	g.srv.deliverCIRequests(ctx)
	waitMirrorRef(t, g.target, githubapp.CheckRequestRef(cancelled.ID), g.c2)
	if _, err := g.srv.CancelChecks(ctx, cancelled.ID); err != nil {
		t.Fatal(err)
	}
	g.srv.deliverCIRequests(ctx)
	waitMirrorRefGone(t, g.target, githubapp.CheckRequestRef(cancelled.ID))

	// Expired: the deadline job deletes it.
	expired := g.request(t, g.c1)
	g.srv.deliverCIRequests(ctx)
	waitMirrorRef(t, g.target, githubapp.CheckRequestRef(expired.ID), g.c1)
	if _, err := g.db.ExecContext(ctx, `UPDATE check_requests SET deadline = '2000-01-01T00:00:00Z' WHERE id = $1`, expired.ID); err != nil {
		t.Fatal(err)
	}
	g.srv.expireCheckRequests(ctx, time.Now())
	waitMirrorRefGone(t, g.target, githubapp.CheckRequestRef(expired.ID))

	// Past its deadline before it was sent: failed, never pushed or sent.
	late := g.request(t, g.c1)
	if _, err := g.db.ExecContext(ctx, `UPDATE check_requests SET deadline = '2000-01-01T00:00:00Z' WHERE id = $1`, late.ID); err != nil {
		t.Fatal(err)
	}
	g.srv.deliverCIRequests(ctx)
	if got := g.get(t, late.ID); got.State != cirequests.StateFailed || !strings.Contains(got.LastError, "deadline") {
		t.Fatalf("late request = %+v; want failed past its deadline", got)
	}
	if got := mirrorRef(g.target, githubapp.CheckRequestRef(late.ID)); got != "" {
		t.Fatalf("late request's branch = %s", got)
	}
	if got := readDispatches(t, g.actions); len(got) != 3 {
		t.Fatalf("dispatches = %v; want the three sent requests'", got)
	}
}

// A GitHub Actions request is dispatched only once the mirror confirmed
// GitHub holds its commit on its branch: while the push waits, the
// delivery sends nothing and the request is tried again later.
func TestGitHubCheckRequestWaitsForTheMirror(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	c.srv.WithCIRequests(cirequests.NewStore(c.db, c.db))
	c.srv.checkRefWaitFor = 50 * time.Millisecond
	ctx := context.Background()
	ghRoot := t.TempDir()
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.srv.repos.SetGitHubLink(ctx, "tester", "demo", registry.GitHubLink{Owner: "tester", Repo: "demo", InstallationID: 1, MirrorEnabled: true}); err != nil {
		t.Fatal(err)
	}
	git := &gatedMirrorGit{gate: make(chan struct{}), heads: map[string]string{}}
	m := &githubapp.Mirror{Git: git, Repos: c.srv.repos}
	c.srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), m)
	released := false
	t.Cleanup(func() {
		if !released {
			close(git.gate)
		}
		m.WaitIdle(context.Background())
	})
	builder := githubBuilder(t, c)
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	sha := strings.Repeat("c", 40)
	r, err := c.srv.RequestChecks(ctx, rec, builder, connect.Target{Kind: connect.TargetBatch, SHA: sha, Stack: "feat"}, []connect.CheckSpec{{Name: "lint"}})
	if err != nil {
		t.Fatal(err)
	}
	actions := filepath.Join(ghRoot, "tester", "demo.actions")

	c.srv.deliverCIRequests(ctx)
	if got := readDispatches(t, actions); len(got) != 0 {
		t.Fatalf("dispatched %v before GitHub had the commit", got)
	}
	got, _, _ := c.srv.ciRequests.GetCheckRequest(ctx, r.ID)
	if got.State != cirequests.StatePending || !strings.Contains(got.LastError, "GitHub does not have the commit yet") {
		t.Fatalf("while the push waits = %+v", got)
	}

	close(git.gate)
	released = true
	m.WaitIdle(ctx)
	if git.heads["gitstack/ci/"+r.ID] != sha {
		t.Fatalf("GitHub's heads = %v; want the request's branch at %s", git.heads, sha)
	}
	if _, err := c.db.ExecContext(ctx, `UPDATE check_requests SET next_at = $2 WHERE id = $1`, r.ID, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	c.srv.deliverCIRequests(ctx)
	if got := readDispatches(t, actions); len(got) != 1 || got[0] != "checks.yml|gitstack/ci/"+r.ID {
		after, _, _ := c.srv.ciRequests.GetCheckRequest(ctx, r.ID)
		t.Fatalf("dispatches = %v; want one on the request's branch (request %+v)", got, after)
	}
}

// pushRequest asks gha for lint on a push of main at sha.
func (g githubCITest) pushRequest(t *testing.T, sha string) cirequests.CheckRequest {
	t.Helper()
	r, err := g.srv.RequestChecks(context.Background(), g.rec, g.builder,
		connect.Target{Kind: connect.TargetPush, Ref: "refs/heads/main", SHA: sha}, []connect.CheckSpec{{Name: "lint"}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A push of the default branch runs on the branch itself when GitHub's
// copy of it is at the pushed commit, so the run is a run of main like any
// other (the deploy gate, ci-scope.sh and the main-only cache key on
// that), and a run on main at that commit answers it. Only the push's
// first request does: a later one for the same commit (auto-revert asking
// again for the checks that failed) lists only some checks, and its run
// would pass main with the rest skipped, so it runs on its own branch.
// While the mirror has not confirmed GitHub's main there, the request
// waits, then runs on its own branch; so does a push whose branch has
// already moved on. A run dispatched on main that tested a newer commit (a
// land came between the check and the dispatch) errors the request: it
// never passes.
func TestGitHubPushOfMainRunsOnMain(t *testing.T) {
	t.Parallel()
	g := newGitHubCITest(t)
	g.srv.checkRefWaitFor = 50 * time.Millisecond
	ctx := context.Background()
	mirrored := func(sha string) {
		t.Helper()
		if err := g.srv.repos.SetGitHubMirrorRefStatus(ctx, "tester", "demo", "refs/heads/main", sha, time.Now().UTC().Format(time.RFC3339), ""); err != nil {
			t.Fatal(err)
		}
	}
	// land moves main to a new commit on top of parent.
	land := func(parent, name string) string {
		t.Helper()
		sha := commitFile(t, g.bare, parent, name, name+"\n")
		mustUpdateRef(t, g.bare, "refs/heads/main", sha)
		return sha
	}
	due := func(id string) {
		t.Helper()
		if _, err := g.db.ExecContext(ctx, `UPDATE check_requests SET next_at = $2 WHERE id = $1`, id, time.Now().Add(-time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	// sent delivers request id until it is sent.
	sent := func(id string) {
		t.Helper()
		for range 50 {
			g.srv.deliverCIRequests(ctx)
			if g.get(t, id).State == cirequests.StateSent {
				return
			}
			due(id)
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("request %s was never sent: %+v", id, g.get(t, id))
	}
	report := func(sha string, suite int64) {
		g.srv.recordActionsResult(ctx, "tester", "demo", githubinbound.Check{Namespace: "tester", Name: "demo", CommitSHA: sha,
			CheckName: "lint", Kind: "check_run", GitHubID: suite * 100, Status: "completed", Conclusion: "success", ActionsSuiteID: suite})
	}

	// GitHub's main is not confirmed at the commit: the first attempt
	// waits and sends nothing, the last runs on the request's own branch.
	waited := g.pushRequest(t, g.main)
	g.srv.deliverCIRequests(ctx)
	if got := g.get(t, waited.ID); got.State != cirequests.StatePending || !strings.Contains(got.LastError, "GitHub's main is not at the commit yet") {
		t.Fatalf("while the mirror's push of main waits = %+v", got)
	}
	// The fallback waits for the mirror's push of the request's branch.
	sent(waited.ID)
	if got := readDispatches(t, g.actions); len(got) != 1 || got[0] != "checks.yml|gitstack/ci/"+waited.ID {
		t.Fatalf("dispatches = %v; want the waited request on its own branch", got)
	}
	waitMirrorRef(t, g.target, githubapp.CheckRequestRef(waited.ID), g.main)

	// GitHub's main is at the commit: dispatched on main, with no branch
	// of its own, and main's run at that commit answers it.
	landed := land(g.main, "l1.txt")
	mirrored(landed)
	r := g.pushRequest(t, landed)
	g.srv.deliverCIRequests(ctx)
	if got := readDispatches(t, g.actions); len(got) != 2 || got[1] != "checks.yml|main" {
		t.Fatalf("dispatches = %v; want the push of main on main", got)
	}
	if got := mirrorRef(g.target, githubapp.CheckRequestRef(r.ID)); got != "" {
		t.Fatalf("the push of main got a branch of its own at %s", got)
	}
	writeRuns(t, g.actions, landed, []githubapp.ActionsRun{
		{ID: 1, CheckSuiteID: 10, DisplayTitle: githubactions.RunName(r.ID), HeadBranch: "main", HeadSHA: landed},
	})
	report(landed, 10)
	if res, ok, _ := g.srv.checkResults().Result(ctx, r.ID, "lint"); !ok || res.Outcome != checks.OutcomePass {
		t.Fatalf("result = %+v %v", res, ok)
	}

	// Asked again for the same commit, as auto-revert asks for the checks
	// that failed: GitHub's main is still there, but the request runs on
	// its own branch.
	again := g.pushRequest(t, landed)
	sent(again.ID)
	if got := readDispatches(t, g.actions); len(got) != 3 || got[2] != "checks.yml|gitstack/ci/"+again.ID {
		t.Fatalf("dispatches = %v; want the second request for the commit on its own branch", got)
	}
	waitMirrorRef(t, g.target, githubapp.CheckRequestRef(again.ID), landed)

	// A land between the check and the dispatch: the run on main tested
	// newer, which no request asked for. It errors the request.
	racedSHA := land(landed, "l2.txt")
	mirrored(racedSHA)
	raced := g.pushRequest(t, racedSHA)
	g.srv.deliverCIRequests(ctx)
	if got := readDispatches(t, g.actions); len(got) != 4 || got[3] != "checks.yml|main" {
		t.Fatalf("dispatches = %v; want the raced push on main", got)
	}
	newer := commitFile(t, g.bare, racedSHA, "l3.txt", "l3\n")
	writeRuns(t, g.actions, newer, []githubapp.ActionsRun{
		{ID: 2, CheckSuiteID: 20, DisplayTitle: githubactions.RunName(raced.ID), HeadBranch: "main", HeadSHA: newer},
	})
	report(newer, 20)
	res, ok, _ := g.srv.checkResults().Result(ctx, raced.ID, "lint")
	if !ok || res.Outcome != checks.OutcomeError || !strings.Contains(res.Summary, "main moved before the run started") {
		t.Fatalf("raced result = %+v %v; want an error", res, ok)
	}
	// It stays an error: the run's later reports answer nothing.
	report(newer, 20)
	if res, _, _ := g.srv.checkResults().Result(ctx, raced.ID, "lint"); res.Outcome != checks.OutcomeError {
		t.Fatalf("raced result after another report = %+v", res)
	}

	// main has moved on: the push of main at an older commit runs on its
	// own branch.
	old := land(racedSHA, "l4.txt")
	mirrored(old)
	land(old, "l5.txt")
	moved := g.pushRequest(t, old)
	sent(moved.ID)
	if got := readDispatches(t, g.actions); len(got) != 5 || got[4] != "checks.yml|gitstack/ci/"+moved.ID {
		t.Fatalf("dispatches = %v; want the moved-on push on its own branch", got)
	}
	waitMirrorRef(t, g.target, githubapp.CheckRequestRef(moved.ID), old)
}
