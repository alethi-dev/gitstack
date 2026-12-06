package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/webhook"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/pushpolicy"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// pushScript asks per ref kind: the base for build (reverting) and e2e,
// a tag for release from the hook builder, and release/* branches for a
// check named after who pushed and how many files the push changed.
const pushScript = `def review(r):
    return []

def push(p):
    if p.kind == "base":
        return [check("build", on_fail = "revert"), check("e2e")]
    if p.kind == "tag":
        return [check("release", by = "hook")]
    if p.ref.startswith("refs/heads/release/"):
        return [check("branch-%s-%d-%s" % (p.pusher.handle, len(p.files), p.pusher.agent))]
    return []
`

// pushTest is a server with tester/demo, push(p) on, and one webhook
// builder named hook whose deliveries land in a recorder.
type pushTest struct {
	c    ciTestServer
	rec  *registry.Repo
	bare string
	ulid string
	mu   sync.Mutex
	got  []webhook.ChecksDelivery
}

func newPushTest(t *testing.T) *pushTest {
	t.Helper()
	p := &pushTest{c: newCITestServer(t)}
	p.c.srv.WithCIRequests(cirequests.NewStore(p.c.db, p.c.db))
	p.c.srv.WithPushPolicy(pushpolicy.NewStore(p.c.db, p.c.db))
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var d webhook.ChecksDelivery
		if json.Unmarshal(b, &d) == nil {
			p.mu.Lock()
			p.got = append(p.got, d)
			p.mu.Unlock()
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(hook.Close)
	p.c.srv.ciConnectors["webhook"] = webhook.CI{PublicURL: "https://gitstack.test", AllowPrivate: true, AllowLoopback: true}
	status, got := p.c.do(t, "POST", "test-token", "/api/v1/repos/tester/demo/builders", map[string]any{"name": "hook", "kind": "webhook",
		"settings": map[string]string{"url": hook.URL + "/hook"}})
	if status != 201 {
		t.Fatalf("create builder = %d %v", status, got)
	}
	ctx := context.Background()
	p.rec, _ = p.c.srv.repos.Get(ctx, "tester", "demo")
	p.bare = registeredBare(t, p.c.srv, "tester", "demo")
	u, _ := p.c.srv.users.ByHandle(ctx, "tester")
	p.ulid = u.ULID
	return p
}

// move moves ref to sha, as the git side would, and publishes it.
func (p *pushTest) move(t *testing.T, e gitserver.BranchesMoved) {
	t.Helper()
	for _, m := range e.Moves {
		mustUpdateRef(t, p.bare, "refs/heads/"+m.Branch, m.New)
	}
	for _, tg := range e.Tags {
		mustUpdateRef(t, p.bare, "refs/tags/"+tg.Name, tg.New)
	}
	if e.ActorULID == "" {
		e.ActorULID = p.ulid
	}
	p.c.srv.RefsMoved(context.Background(), *p.rec, e)
	p.c.srv.evaluatePushes(context.Background())
}

func (p *pushTest) latest(t *testing.T, ref string) pushpolicy.Evaluation {
	t.Helper()
	e, ok, err := p.c.srv.pushPolicy.Latest(context.Background(), p.rec.ID, ref)
	if err != nil || !ok {
		t.Fatalf("no evaluation of %s: %v", ref, err)
	}
	return e
}

func (p *pushTest) deliveries() []webhook.ChecksDelivery {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]webhook.ChecksDelivery(nil), p.got...)
}

func checkNames(cs []pushpolicy.Check) string {
	var out []string
	for _, c := range cs {
		s := c.Name
		if c.OnFail != "" {
			s += "!" + c.OnFail
		}
		if c.Request == "" {
			s += "?" + c.Problem
		}
		out = append(out, s)
	}
	return strings.Join(out, ",")
}

// push(p) runs per ref kind (the base after a land, a tag, another
// branch), with the pusher and the push's files; a stack's branch and a
// deleted ref run nothing; each builder gets one push request.
func TestPushPolicyPerRefKind(t *testing.T) {
	t.Parallel()
	p := newPushTest(t)
	base, _, _, _ := seedTwoCommits(t, p.bare)
	main := commitFile(t, p.bare, base, policyscript.Path, pushScript)
	mustUpdateRef(t, p.bare, "refs/heads/main", main)
	landed := commitFile(t, p.bare, main, "landed.txt", "x\n")
	release := commitFiles(t, p.bare, landed, map[string]string{"a.txt": "a\n", "b.txt": "b\n"})

	p.move(t, gitserver.BranchesMoved{Cause: gitserver.CauseLand, Moves: []gitserver.BranchMove{
		{Branch: "main", Old: main, New: landed}, {Branch: "dana/stack", Old: main, New: landed}}})
	p.move(t, gitserver.BranchesMoved{Cause: gitserver.CausePush, ActorAgent: true, Moves: []gitserver.BranchMove{
		{Branch: "release/1", Old: zeroCommit, New: release}, {Branch: "feat", Old: zeroCommit, New: release}},
		Tags: []gitserver.TagMove{{Name: "v1.0", New: landed}}})
	p.move(t, gitserver.BranchesMoved{Cause: gitserver.CausePush, StackPush: true, Moves: []gitserver.BranchMove{
		{Branch: "dana/other", Old: zeroCommit, New: release}}})

	ctx := context.Background()
	if e := p.latest(t, "refs/heads/main"); e.State != pushpolicy.StateDone || e.Kind != policyscript.PushBase || e.Commit != landed ||
		checkNames(e.Checks) != "build!revert,e2e" || e.Checks[0].Request != e.Checks[1].Request || e.PolicySHA != landed {
		t.Fatalf("base = %+v", e)
	}
	if e := p.latest(t, "refs/tags/v1.0"); e.State != pushpolicy.StateDone || checkNames(e.Checks) != "release" {
		t.Fatalf("tag = %+v", e)
	}
	if e := p.latest(t, "refs/heads/release/1"); checkNames(e.Checks) != "branch-tester-2-True" || e.PolicySHA != landed {
		t.Fatalf("branch = %+v (%s)", e, checkNames(e.Checks))
	}
	if e := p.latest(t, "refs/heads/feat"); e.State != pushpolicy.StateDone || len(e.Checks) != 0 {
		t.Fatalf("feat = %+v", e)
	}
	for _, ref := range []string{"refs/heads/dana/stack", "refs/heads/dana/other"} {
		if _, ok, _ := p.c.srv.pushPolicy.Latest(ctx, p.rec.ID, ref); ok {
			t.Fatalf("%s, a stack's branch, ran push(p)", ref)
		}
	}
	if names, broken, found, err := p.c.srv.pushPolicy.RevertChecks(ctx, p.rec.ID, "refs/heads/main", landed); err != nil || !found || broken ||
		strings.Join(names, ",") != "build" {
		t.Fatalf("revert checks = %v %v %v %v", names, broken, found, err)
	}

	p.c.srv.deliverCIRequests(ctx)
	got := map[string]webhook.ChecksDelivery{}
	for _, d := range p.deliveries() {
		got[d.Target.Ref] = d
	}
	if len(got) != 3 {
		t.Fatalf("deliveries = %+v", p.deliveries())
	}
	d := got["refs/heads/main"]
	if d.Event != connect.EventChecks || d.Target.Kind != connect.TargetPush || d.Target.Before != main || d.Target.SHA != landed ||
		len(d.Checks) != 2 || d.Checks[0].Name != "build" {
		t.Fatalf("base delivery = %+v", d)
	}
	if d := got["refs/tags/v1.0"]; d.Target.Kind != connect.TargetPush || d.Target.SHA != landed || d.Target.Before != "" {
		t.Fatalf("tag delivery = %+v", d)
	}

	// The commit checks API lists each requested check with its builder,
	// target and on_fail.
	status, body := p.c.do(t, "GET", "test-token", "/api/v1/repos/tester/demo/commits/"+landed+"/checks", nil)
	if status != 200 {
		t.Fatalf("commit checks = %d %v", status, body)
	}
	rows := map[string]string{}
	for _, x := range body["requested"].([]any) {
		c := x.(map[string]any)
		on, _ := c["on_fail"].(string)
		rows[c["name"].(string)] = c["builder"].(string) + " " + c["target"].(string) + " " + c["ref"].(string) + " " + c["state"].(string) + " " + on
	}
	if rows["build"] != "hook push refs/heads/main requested revert" || rows["e2e"] != "hook push refs/heads/main requested " ||
		rows["release"] != "hook push refs/tags/v1.0 requested " || len(body["policy_broken"].([]any)) != 0 {
		t.Fatalf("requested = %v, policy_broken = %v", rows, body["policy_broken"])
	}
}

// A newer update of a ref cancels what the older one's requests still
// run, and an older update evaluated after a newer one asks for nothing.
func TestPushPolicyNewerPushCancelsOlder(t *testing.T) {
	t.Parallel()
	p := newPushTest(t)
	base, _, _, _ := seedTwoCommits(t, p.bare)
	main := commitFile(t, p.bare, base, policyscript.Path, pushScript)
	mustUpdateRef(t, p.bare, "refs/heads/main", main)
	first := commitFile(t, p.bare, main, "one.txt", "1\n")
	second := commitFile(t, p.bare, first, "two.txt", "2\n")
	ctx := context.Background()

	p.move(t, gitserver.BranchesMoved{Cause: gitserver.CausePush, Moves: []gitserver.BranchMove{{Branch: "main", Old: main, New: first}}})
	older := p.latest(t, "refs/heads/main")
	p.c.srv.deliverCIRequests(ctx)
	p.move(t, gitserver.BranchesMoved{Cause: gitserver.CausePush, Moves: []gitserver.BranchMove{{Branch: "main", Old: first, New: second}}})
	newer := p.latest(t, "refs/heads/main")
	if newer.Commit != second || newer.Checks[0].Request == older.Checks[0].Request {
		t.Fatalf("newer = %+v", newer)
	}
	r, _, _ := p.c.srv.ciRequests.GetCheckRequest(ctx, older.Checks[0].Request)
	if r.CancelState != cirequests.StatePending {
		t.Fatalf("older request = %+v; want its cancel queued", r)
	}
	p.c.srv.deliverCIRequests(ctx)
	var cancels int
	for _, d := range p.deliveries() {
		if d.Event == connect.EventCancel && d.Request == older.Checks[0].Request {
			cancels++
		}
	}
	if cancels != 1 {
		t.Fatalf("deliveries = %+v; want one cancel of the older request", p.deliveries())
	}
	if r, _, _ := p.c.srv.ciRequests.GetCheckRequest(ctx, newer.Checks[0].Request); r.Cancelled() {
		t.Fatal("the newer request was cancelled")
	}

	// An update queued before the newest but evaluated after it is
	// superseded.
	late, err := p.c.srv.pushPolicy.Enqueue(ctx, pushpolicy.Evaluation{RepoID: p.rec.ID, Ref: "refs/heads/main", Kind: policyscript.PushBase,
		SHA: first})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.c.db.ExecContext(ctx, `UPDATE push_evaluations SET created_at = created_at - interval '1 hour' WHERE id = $1`, late.ID); err != nil {
		t.Fatal(err)
	}
	p.c.srv.evaluatePushes(ctx)
	var state string
	_ = p.c.db.QueryRowContext(ctx, `SELECT state FROM push_evaluations WHERE id = $1`, late.ID).Scan(&state)
	if state != pushpolicy.StateSuperseded {
		t.Fatalf("late update state = %s; want superseded", state)
	}
}

// A push(p) that fails runs nothing and makes the ref "policy broken",
// with the error, its line and the review that landed the script when
// there is one; the next good evaluation clears it.
func TestPushPolicyBrokenStopsChecksAndClears(t *testing.T) {
	t.Parallel()
	p := newPushTest(t)
	base, _, _, _ := seedTwoCommits(t, p.bare)
	broken := commitFile(t, p.bare, base, policyscript.Path, "def review(r):\n    return []\n\ndef push(p):\n    return [check(\"build\")] + None\n")
	mustUpdateRef(t, p.bare, "refs/heads/main", base)
	ctx := context.Background()

	p.move(t, gitserver.BranchesMoved{Cause: gitserver.CauseLand, Moves: []gitserver.BranchMove{{Branch: "main", Old: base, New: broken}}})
	e := p.latest(t, "refs/heads/main")
	if e.State != pushpolicy.StateBroken || len(e.Checks) != 0 || e.Broken.LineNumber() != 5 || !strings.Contains(e.Broken.Line, "+ None") ||
		!strings.Contains(e.Broken.Error, policyscript.Path) || e.PolicySHA != broken {
		t.Fatalf("broken = %+v", e)
	}
	if reqs, _ := p.c.srv.ciRequests.CheckRequestsForRepoCommit(ctx, p.rec.ID, broken); len(reqs) != 0 {
		t.Fatalf("a broken push(p) requested %+v", reqs)
	}
	if bad, err := p.c.srv.pushPolicy.BaseBroken(ctx, p.rec.ID, "refs/heads/main"); err != nil || !bad {
		t.Fatalf("base broken = %v %v", bad, err)
	}
	if m, _ := p.c.srv.pushPolicy.BrokenBases(ctx, []string{p.rec.ID, "01OTHER"}); len(m) != 1 || m[p.rec.ID].Commit != broken {
		t.Fatalf("broken bases = %+v", m)
	}
	if _, broke, found, _ := p.c.srv.pushPolicy.RevertChecks(ctx, p.rec.ID, "refs/heads/main", broken); !found || !broke {
		t.Fatal("the watcher does not see the land's push(p) as broken")
	}

	brokenOn := func(sha string) []any {
		t.Helper()
		status, body := p.c.do(t, "GET", "test-token", "/api/v1/repos/tester/demo/commits/"+sha+"/checks", nil)
		if status != 200 {
			t.Fatalf("commit checks = %d %v", status, body)
		}
		return body["policy_broken"].([]any)
	}
	if got := brokenOn(broken); len(got) != 1 || got[0].(map[string]any)["current"] != true ||
		got[0].(map[string]any)["line"] != float64(5) || got[0].(map[string]any)["path"] != policyscript.Path ||
		got[0].(map[string]any)["ref"] != "refs/heads/main" || got[0].(map[string]any)["policy_sha"] != broken {
		t.Fatalf("policy_broken = %v", got)
	}

	fixed := commitFile(t, p.bare, broken, policyscript.Path, pushScript)
	p.move(t, gitserver.BranchesMoved{Cause: gitserver.CausePush, Moves: []gitserver.BranchMove{{Branch: "main", Old: broken, New: fixed}}})
	if e := p.latest(t, "refs/heads/main"); e.State != pushpolicy.StateDone || checkNames(e.Checks) != "build!revert,e2e" {
		t.Fatalf("fixed = %+v", e)
	}
	if bad, _ := p.c.srv.pushPolicy.BaseBroken(ctx, p.rec.ID, "refs/heads/main"); bad {
		t.Fatal("a good evaluation left the base policy broken")
	}
	if got := brokenOn(broken); len(got) != 1 || got[0].(map[string]any)["current"] != false {
		t.Fatalf("after the fix, policy_broken = %v", got)
	}

	// A base update that deletes policy.star runs the script it deleted.
	gone := gitDeleteFile(t, p.bare, fixed, policyscript.Path)
	p.move(t, gitserver.BranchesMoved{Cause: gitserver.CausePush, Moves: []gitserver.BranchMove{{Branch: "main", Old: fixed, New: gone}}})
	if e := p.latest(t, "refs/heads/main"); e.PolicySHA != fixed || checkNames(e.Checks) != "build!revert,e2e" {
		t.Fatalf("deleted script = %+v", e)
	}
}

// gitDeleteFile commits the removal of path on parent and returns it.
func gitDeleteFile(t *testing.T, bare, parent, path string) string {
	t.Helper()
	work := t.TempDir()
	idx := filepath.Join(work, "index")
	run := func(args ...string) string {
		t.Helper()
		cmd := newGitCmd(bare, args...)
		cmd.Env = append(cmd.Environ(), "GIT_INDEX_FILE="+idx, "GIT_WORK_TREE="+work, "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	run("read-tree", parent)
	run("update-index", "--force-remove", path)
	return run("commit-tree", run("write-tree"), "-p", parent, "-m", "drop "+path)
}

// The revert search's probe of a superseded update: push(p) runs on it on
// demand and asks for its checks, the ref's newest evaluation stays the
// newest, nothing the newer update runs is cancelled, and a commit with a
// finished evaluation is never asked again.
func TestPushPolicyProbesASupersededUpdate(t *testing.T) {
	t.Parallel()
	p := newPushTest(t)
	base, _, _, _ := seedTwoCommits(t, p.bare)
	main := commitFile(t, p.bare, base, policyscript.Path, pushScript)
	mustUpdateRef(t, p.bare, "refs/heads/main", main)
	first := commitFile(t, p.bare, main, "one.txt", "1\n")
	second := commitFile(t, p.bare, first, "two.txt", "2\n")
	ctx := context.Background()

	p.move(t, gitserver.BranchesMoved{Cause: gitserver.CausePush, Moves: []gitserver.BranchMove{{Branch: "main", Old: first, New: second}}})
	newer := p.latest(t, "refs/heads/main")
	late, err := p.c.srv.pushPolicy.Enqueue(ctx, pushpolicy.Evaluation{RepoID: p.rec.ID, Ref: "refs/heads/main", Kind: policyscript.PushBase,
		Cause: pushpolicy.CauseLand, Before: main, SHA: first})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.c.db.ExecContext(ctx, `UPDATE push_evaluations SET created_at = created_at - interval '1 hour' WHERE id = $1`, late.ID); err != nil {
		t.Fatal(err)
	}
	p.c.srv.evaluatePushes(ctx)
	if evals, _ := p.c.srv.pushPolicy.ForCommit(ctx, p.rec.ID, first); len(evals) != 0 {
		t.Fatalf("the superseded update has evaluations %+v", evals)
	}

	probe := autorevertPush{s: p.c.srv}
	if asked, err := probe.Probe(ctx, p.rec, first); err != nil || !asked {
		t.Fatalf("Probe = %v %v; want first's checks asked for", asked, err)
	}
	evals, err := p.c.srv.pushPolicy.ForCommit(ctx, p.rec.ID, first)
	if err != nil || len(evals) != 1 || evals[0].ID != late.ID || evals[0].State != pushpolicy.StateDone ||
		checkNames(evals[0].Checks) != "build!revert,e2e" {
		t.Fatalf("first's evaluation = %+v %v", evals, err)
	}
	rows, err := probe.RequestedRows(ctx, p.rec, []string{first})
	if err != nil || len(rows[first]) != 1 || rows[first][0].CheckName != "build" {
		t.Fatalf("the search's rows on first = %+v %v; want build, requested", rows, err)
	}
	if e := p.latest(t, "refs/heads/main"); e.ID != newer.ID {
		t.Fatalf("main's newest evaluation = %+v; want the newer update's", e)
	}
	if r, _, _ := p.c.srv.ciRequests.GetCheckRequest(ctx, newer.Checks[0].Request); r.Cancelled() {
		t.Fatal("the probe cancelled the newer update's checks")
	}
	if asked, err := probe.Probe(ctx, p.rec, first); err != nil || asked {
		t.Fatalf("a second Probe = %v %v; want nothing asked", asked, err)
	}
}
