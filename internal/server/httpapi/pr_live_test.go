package httpapi

import (
	"context"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// expectQuiet fails if sub holds any event: a materialize that changed
// nothing must not wake the review page.
func expectQuiet(t *testing.T, sub *events.Subscription, step string) {
	t.Helper()
	select {
	case ev := <-sub.Ch():
		t.Errorf("%s: published %q; want nothing", step, ev.Name)
	case <-time.After(50 * time.Millisecond):
	}
}

// A PR-synced review page listens on its review and gh-pr/<n> branch
// topics. Each move GitHub reports (the PR opened, a new head, the merge)
// must reach it the way the native paths' moves do, and a re-sync of an
// unchanged PR must stay quiet, since the poller re-materializes PRs on
// every cycle.
func TestPRMaterializeAnnouncesMoves(t *testing.T) {
	t.Parallel()
	const number = 12
	srv, _, gstore := newPRWriteBackServer(t, &fakePRProvider{})
	mustCreateRepo(t, srv, "root", "site")
	if err := srv.repos.SetGitHubLink(context.Background(), "root", "site", registry.GitHubLink{
		Owner: "root", Repo: "site", RepoID: 4242, InstallationID: 9,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	serverBare := registeredBare(t, srv, "root", "site")
	source := filepath.Join(t.TempDir(), "source.git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", source).CombinedOutput(); err != nil {
		t.Fatalf("init source: %v\n%s", err, out)
	}
	base := ejectCommitInBare(t, source, "refs/heads/main", "README.md", "base\n", "")
	ejectMustGit(t, serverBare, "fetch", source, "+refs/heads/main:refs/heads/main")
	pullRef := "refs/pull/" + strconv.Itoa(number) + "/head"
	head := ejectCommitInBare(t, source, pullRef, "feature.txt", "hi\n", base)

	ctx := context.Background()
	pr := githubinbound.PullRequest{
		Namespace: "root", Name: "site", Number: number, State: "open", Title: "wip",
		BaseRef: "main", BaseSHA: base, HeadSHA: head, HeadRef: "feature",
		CreatedAt: "2026-06-13T00:00:00Z", UpdatedAt: "2026-06-13T00:00:00Z",
	}
	upsert := func() {
		t.Helper()
		if err := gstore.UpsertPullRequest(ctx, pr); err != nil {
			t.Fatalf("upsert pr: %v", err)
		}
	}
	upsert()

	cb := gitcallbacks.NewPullRequests(gstore, func(context.Context, string, string) (string, error) { return source, nil })
	prs := local.NewPullRequests(srv.cfg.RepoRoot, "00000000000000000000SYSTEM", cb)
	prs.SetRunGit(ejectRunGit)
	srv.WithGitHubMaterializer(prs, cb)
	materialize := MaterializeFunc(srv.repos, prs, srv.prMaterialized)
	run := func(step string) {
		t.Helper()
		if err := materialize(ctx, "root", "site", number, nil); err != nil {
			t.Fatalf("%s: materialize: %v", step, err)
		}
	}

	sub := srv.bus.Subscribe(events.BranchTopic(repotest.ID("root", "site"), "gh-pr/"+strconv.Itoa(number)))
	defer sub.Close()

	run("open")
	if got := awaitEvent(t, sub, "review.stack_changed"); got["review_id"] == "" {
		t.Errorf("open: stack_changed payload = %v", got)
	}
	run("open again")
	expectQuiet(t, sub, "open again")

	pr.HeadSHA = ejectCommitInBare(t, source, pullRef, "feature.txt", "hi again\n", head)
	pr.UpdatedAt = "2026-06-13T01:00:00Z"
	upsert()
	run("new head")
	got := awaitEvent(t, sub, "review.updated")
	for got["patchset"] == nil {
		got = awaitEvent(t, sub, "review.updated")
	}
	if got["patchset"] != float64(2) || got["kind"] != "fast_forward" {
		t.Errorf("new head: payload = %v; want patchset 2, fast_forward", got)
	}
	expectQuiet(t, sub, "after new head")

	pr.State, pr.Merged, pr.MergedAt, pr.UpdatedAt = "closed", true, "2026-06-13T02:00:00Z", "2026-06-13T02:00:00Z"
	upsert()
	run("merged")
	if got := awaitEvent(t, sub, "review.landed"); got["status"] != "landed" {
		t.Errorf("merged: payload = %v", got)
	}
	run("merged again")
	expectQuiet(t, sub, "merged again")
}
