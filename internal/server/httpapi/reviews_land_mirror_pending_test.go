package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// gatedMirrorGit is a mirror git side whose pushes wait for a release and
// then succeed (or fail with fail's text), recording GitHub's tips.
type gatedMirrorGit struct {
	gate chan struct{}
	fail string

	mu    sync.Mutex
	heads map[string]string
}

func (g *gatedMirrorGit) MirrorPush(ctx context.Context, _ gitserver.RepoID, moves []gitserver.MirrorMove) ([]gitserver.MirrorOutcome, error) {
	select {
	case <-g.gate:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if g.fail != "" {
		return nil, errors.New(g.fail)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]gitserver.MirrorOutcome, 0, len(moves))
	for _, mv := range moves {
		g.heads[mv.Branch] = mv.New
		out = append(out, gitserver.MirrorOutcome{Branch: mv.Branch, SHA: mv.New, OK: true})
	}
	return out, nil
}

func (g *gatedMirrorGit) MirrorHeads(context.Context, gitserver.RepoID) (map[string]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	heads := make(map[string]string, len(g.heads))
	for b, sha := range g.heads {
		heads[b] = sha
	}
	return heads, nil
}

func (g *gatedMirrorGit) MirrorTags(context.Context, gitserver.RepoID) (map[string]string, error) {
	return nil, nil
}

func (g *gatedMirrorGit) Refs(context.Context, gitserver.RepoID) (gitserver.Refs, error) {
	return gitserver.Refs{}, nil
}

func (g *gatedMirrorGit) Tags(context.Context, gitserver.RepoID) (map[string]string, error) {
	return nil, nil
}

// queueFeatPush gives f's server a mirror queue over git and queues the
// push of feat to R1's tip, which waits in git until released. GitHub's
// copy of feat is behind (an older tip).
func queueFeatPush(t *testing.T, f dispatchLandFixture, git *gatedMirrorGit) *githubapp.Mirror {
	t.Helper()
	setGitHubFeat(t, f.srv, "0000000000000000000000000000000000000001")
	m := &githubapp.Mirror{Git: git, Repos: f.srv.repos}
	f.srv.WithGitHubApp(f.srv.ghAppProvider, f.srv.ghAppStates, m)
	t.Cleanup(func() {
		close(git.gate)
		m.WaitIdle(context.Background())
	})
	rec, _ := f.srv.repos.Get(context.Background(), "tester", "demo")
	if tickets := m.EnqueueRepo(context.Background(), *rec, []githubapp.RefUpdate{{
		Old: "0000000000000000000000000000000000000001", New: f.tip, Ref: "refs/heads/feat",
	}}); len(tickets) != 1 {
		t.Fatalf("queued %d pushes; want 1", len(tickets))
	}
	return m
}

// releasePush lets the queued push through and waits for its outcome.
func releasePush(t *testing.T, m *githubapp.Mirror, git *gatedMirrorGit) {
	t.Helper()
	git.gate <- struct{}{}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !m.WaitIdle(ctx) {
		t.Fatal("mirror push did not finish")
	}
}

// mirrorPendingCap reads R1's mirror_pending capability.
func mirrorPendingCap(t *testing.T, f dispatchLandFixture) bool {
	t.Helper()
	res := doAuthGET(t, f.ts, "/api/v1/repos/tester/demo/reviews/R1", "test-token")
	defer res.Body.Close()
	var out struct {
		Capabilities struct {
			MirrorPending bool `json:"mirror_pending"`
		} `json:"capabilities"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Capabilities.MirrorPending
}

// A land while the push of its tip to GitHub is still queued is refused
// mirror_pending, the review reads as waiting for GitHub, and nothing is
// dispatched yet. When the push lands, the checks start once, however many
// lands asked; the next land finds them started.
func TestLandMirrorPendingStartsChecksOnArrival(t *testing.T) {
	t.Parallel()
	f := seedDispatchLand(t, dispatchPolicy)
	git := &gatedMirrorGit{gate: make(chan struct{}), heads: map[string]string{}}
	m := queueFeatPush(t, f, git)

	for range 2 {
		status, e := postLand(t, f, `{}`)
		if status != 409 || e.Code != "mirror_pending" {
			t.Fatalf("land = %d %+v; want 409 mirror_pending", status, e)
		}
		if e.Message != mirrorPendingMsg || e.Details["review_id"] != "R1" || e.Details["forge_sha"] != f.tip ||
			e.Details["mirror_sha"] != "0000000000000000000000000000000000000001" {
			t.Fatalf("refusal = %+v", e)
		}
	}
	if got := readDispatches(t, f.actions); got != "" {
		t.Fatalf("dispatched before GitHub had the tip: %q", got)
	}
	if !mirrorPendingCap(t, f) {
		t.Fatal("mirror_pending capability off while the push is queued")
	}

	releasePush(t, m, git)
	if got := readDispatches(t, f.actions); got != "ci.yml feat\n" {
		t.Fatalf("dispatches after the push = %q; want one ci.yml on feat", got)
	}
	if mirrorPendingCap(t, f) {
		t.Fatal("mirror_pending capability still on after the push")
	}
	if status, e := postLand(t, f, `{}`); status != 409 || e.Code != "checks_started" {
		t.Fatalf("land after the push = %d %+v; want checks_started", status, e)
	}
	if got := readDispatches(t, f.actions); got != "ci.yml feat\n" {
		t.Fatalf("land after the push dispatched again: %q", got)
	}
}

// Without a dispatch workflow a pending push still answers mirror_pending,
// and its arrival starts nothing.
func TestLandMirrorPendingWithoutDispatch(t *testing.T) {
	t.Parallel()
	f := seedDispatchLand(t, "[checks]\nrequired = [\"ci\"]\n")
	git := &gatedMirrorGit{gate: make(chan struct{}), heads: map[string]string{}}
	m := queueFeatPush(t, f, git)
	if status, e := postLand(t, f, `{}`); status != 409 || e.Code != "mirror_pending" {
		t.Fatalf("land = %d %+v; want mirror_pending", status, e)
	}
	releasePush(t, m, git)
	if got := readDispatches(t, f.actions); got != "" {
		t.Fatalf("dispatches = %q; want none", got)
	}
	if status, e := postLand(t, f, `{}`); status != 409 || e.Code != "checks_missing" {
		t.Fatalf("land after the push = %d %+v; want checks_missing", status, e)
	}
}

// A push that fails starts nothing (a refused lease, which the queue does
// not retry), and the next land is the stale mirror
// refusal carrying the push's error.
func TestLandMirrorPendingPushFails(t *testing.T) {
	t.Parallel()
	f := seedDispatchLand(t, dispatchPolicy)
	git := &gatedMirrorGit{gate: make(chan struct{}), heads: map[string]string{}, fail: "! [rejected] feat -> feat (stale info)"}
	m := queueFeatPush(t, f, git)
	if status, e := postLand(t, f, `{}`); status != 409 || e.Code != "mirror_pending" {
		t.Fatalf("land = %d %+v; want mirror_pending", status, e)
	}
	releasePush(t, m, git)
	if got := readDispatches(t, f.actions); got != "" {
		t.Fatalf("dispatches = %q; want none after a failed push", got)
	}
	status, e := postLand(t, f, `{}`)
	if status != 409 || e.Code != "checks_missing" || e.Details["mirror_stale"] != true || e.Details["mirror_push"] != "failed" {
		t.Fatalf("land after the failure = %d %+v; want checks_missing mirror_stale failed", status, e)
	}
	if msg, _ := e.Details["mirror_error"].(string); !strings.Contains(msg, "stale info") {
		t.Fatalf("mirror_error = %q", msg)
	}
}

// Run checks while the push of the tip is queued answers 202 with
// mirror_pending, and the push starts the run when it lands.
func TestReviewsChecksRunWaitsForMirror(t *testing.T) {
	t.Parallel()
	f := seedDispatchLand(t, dispatchPolicy)
	git := &gatedMirrorGit{gate: make(chan struct{}), heads: map[string]string{}}
	m := queueFeatPush(t, f, git)
	res := doAuthPOST(t, f.ts, "/api/v1/repos/tester/demo/reviews/R1/checks/run", `{}`, "test-token")
	var out map[string]any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 202 || out["mirror_pending"] != true || out["tip_sha"] != f.tip {
		t.Fatalf("checks/run = %d %+v; want 202 mirror_pending", res.StatusCode, out)
	}
	if got := readDispatches(t, f.actions); got != "" {
		t.Fatalf("dispatched before GitHub had the tip: %q", got)
	}
	releasePush(t, m, git)
	if got := readDispatches(t, f.actions); got != "ci.yml feat\n" {
		t.Fatalf("dispatches = %q; want one ci.yml on feat", got)
	}
}
