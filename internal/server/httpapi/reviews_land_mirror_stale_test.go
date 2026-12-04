package httpapi

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
)

// checksMissingErr builds the refusal checksAllowLand emits for an untested
// tip, with the stock "wait for CI" advice.
func checksMissingErr() *landing.LandErr {
	return &landing.LandErr{Status: 409, Code: "checks_missing",
		Msg: "required checks have not reported for this review tip",
		Details: map[string]any{
			"review_id":       "R1",
			"required_action": "wait for CI to report checks for the exact review tip",
		}}
}

// branchTip is refs/heads/<branch> in bare, as the git side hands it to the
// land gate in LandPlan.BranchSHA.
func branchTip(t *testing.T, bare, branch string) string {
	t.Helper()
	return mustRevParse(t, bare, "refs/heads/"+branch)
}

// mirrorStaleFixture builds a bare repo whose refs/heads/feat sits at a tip,
// plus a registry row with a configured+enabled GitHub mirror.
func mirrorStaleFixture(t *testing.T) (bare, tip string, rec *registry.Repo, repos registry.Store) {
	t.Helper()
	bare = filepath.Join(t.TempDir(), "repo.git")
	must(t, exec.Command("git", "init", "--bare", bare))
	base := commitFile(t, bare, "", "m.txt", "m\n")
	tip = commitFile(t, bare, base, "a.txt", "a\n")
	mustUpdateRef(t, bare, "refs/heads/feat", tip)
	rec = &registry.Repo{ID: repotest.ID("dev", "repo"), Namespace: "dev", Name: "repo", OwnerULID: "01J000000000000000000000A0",
		CreatedAt: "t", Visibility: registry.VisibilityPrivate,
		GitHubLink: registry.GitHubLink{Owner: "dev", Repo: "upstream", InstallationID: 1, MirrorEnabled: true}}
	repos = registry.NewSQLiteStore(dbtest.Open(t))
	if err := repos.Create(context.Background(), *rec); err != nil {
		t.Fatal(err)
	}
	return bare, tip, rec, repos
}

// A checks_missing refusal on a mirrored repo whose forge tip was never
// successfully mirrored must be enriched with the real cause: GitHub never
// received the commits, so waiting for CI (or worse, --skip-checks) is the
// wrong advice — the remedy is gs repo resync-github (issue #243). The code
// stays checks_missing so older clients keep working.
func TestDecorateMirrorStaleEnrichesChecksMissing(t *testing.T) {
	t.Parallel()
	bare, tip, rec, repos := mirrorStaleFixture(t)
	// Last successful mirror push was an older SHA.
	if err := repos.SetGitHubMirrorRefStatus(context.Background(), "dev", "repo", "refs/heads/feat",
		"aaa", "2026-07-14T02:00:00Z", ""); err != nil {
		t.Fatal(err)
	}

	lerr := checksMissingErr()
	decorateMirrorStale(context.Background(), repos, nil, rec, branchTip(t, bare, "feat"), "feat", lerr)
	if lerr.Code != "checks_missing" {
		t.Fatalf("code changed to %q; older clients key on checks_missing", lerr.Code)
	}
	if lerr.Details["mirror_stale"] != true {
		t.Fatalf("details = %+v; want mirror_stale true", lerr.Details)
	}
	if lerr.Details["mirror_sha"] != "aaa" || lerr.Details["forge_sha"] != tip {
		t.Errorf("details = %+v; want mirror_sha aaa forge_sha %s", lerr.Details, tip)
	}
	action, _ := lerr.Details["required_action"].(string)
	if !strings.Contains(action, "gs repo resync-github") {
		t.Errorf("required_action = %q; must point at gs repo resync-github", action)
	}
	if strings.Contains(action, "skip-checks") {
		t.Errorf("required_action = %q; must not suggest --skip-checks", action)
	}
}

// A branch never pushed to the mirror at all (no status row) is stale too.
func TestDecorateMirrorStaleNeverPushed(t *testing.T) {
	t.Parallel()
	bare, tip, rec, repos := mirrorStaleFixture(t)
	lerr := checksMissingErr()
	decorateMirrorStale(context.Background(), repos, nil, rec, branchTip(t, bare, "feat"), "feat", lerr)
	if lerr.Details["mirror_stale"] != true || lerr.Details["mirror_sha"] != "" || lerr.Details["forge_sha"] != tip {
		t.Fatalf("details = %+v; want mirror_stale true with empty mirror_sha", lerr.Details)
	}
}

// A mirror in sync with the forge means checks_missing really is "wait for
// CI": the refusal must pass through untouched.
func TestDecorateMirrorStaleInSyncUntouched(t *testing.T) {
	t.Parallel()
	bare, tip, rec, repos := mirrorStaleFixture(t)
	if err := repos.SetGitHubMirrorRefStatus(context.Background(), "dev", "repo", "refs/heads/feat",
		tip, "2026-07-14T02:00:00Z", ""); err != nil {
		t.Fatal(err)
	}
	lerr := checksMissingErr()
	want := lerr.Details["required_action"]
	decorateMirrorStale(context.Background(), repos, nil, rec, branchTip(t, bare, "feat"), "feat", lerr)
	if _, ok := lerr.Details["mirror_stale"]; ok {
		t.Fatalf("details = %+v; in-sync mirror must not be flagged stale", lerr.Details)
	}
	if lerr.Details["required_action"] != want {
		t.Errorf("required_action changed to %q", lerr.Details["required_action"])
	}
}

// No configured mirror, or a refusal other than checks_missing, is not this
// feature's business.
func TestDecorateMirrorStaleGuards(t *testing.T) {
	t.Parallel()
	bare, _, rec, repos := mirrorStaleFixture(t)

	plain := *rec
	plain.GitHubLink = registry.GitHubLink{}
	lerr := checksMissingErr()
	decorateMirrorStale(context.Background(), repos, nil, &plain, branchTip(t, bare, "feat"), "feat", lerr)
	if _, ok := lerr.Details["mirror_stale"]; ok {
		t.Fatalf("details = %+v; unmirrored repo must not be flagged", lerr.Details)
	}

	pending := &landing.LandErr{Status: 409, Code: "checks_pending",
		Details: map[string]any{"required_action": "wait for required checks to finish"}}
	decorateMirrorStale(context.Background(), repos, nil, rec, branchTip(t, bare, "feat"), "feat", pending)
	if _, ok := pending.Details["mirror_stale"]; ok {
		t.Fatalf("details = %+v; checks_pending must pass through", pending.Details)
	}
}

// fakePending reports one branch's pending push.
type fakePending struct {
	branch string
	push   githubapp.PendingPush
}

func (f fakePending) PendingPush(_ registry.Repo, branch string) (githubapp.PendingPush, bool) {
	return f.push, branch == f.branch && f.push.SHA != ""
}

// A push of the forge tip that is queued or running turns the refusal into
// mirror_pending: the commit is on its way, so waiting is the remedy, not a
// resync.
func TestDecorateMirrorStalePushOnItsWay(t *testing.T) {
	t.Parallel()
	bare, tip, rec, repos := mirrorStaleFixture(t)
	if err := repos.SetGitHubMirrorRefStatus(context.Background(), "dev", "repo", "refs/heads/feat", "aaa", "2026-07-14T02:00:00Z", ""); err != nil {
		t.Fatal(err)
	}
	lerr := checksMissingErr()
	decorateMirrorStale(context.Background(), repos, fakePending{branch: "feat", push: githubapp.PendingPush{SHA: tip}}, rec, branchTip(t, bare, "feat"), "feat", lerr)
	if lerr.Code != "mirror_pending" || lerr.Msg != mirrorPendingMsg || lerr.Status != 409 {
		t.Fatalf("refusal = %d %s %q; want 409 mirror_pending", lerr.Status, lerr.Code, lerr.Msg)
	}
	if lerr.Details["review_id"] != "R1" || lerr.Details["forge_sha"] != tip || lerr.Details["mirror_sha"] != "aaa" {
		t.Fatalf("details = %+v", lerr.Details)
	}
	if _, ok := lerr.Details["mirror_stale"]; ok {
		t.Fatalf("details = %+v; a pending push is not stale", lerr.Details)
	}
	if action, _ := lerr.Details["required_action"].(string); strings.Contains(action, "resync") {
		t.Errorf("required_action = %q; a push on its way needs no resync", action)
	}
}

// A queued push of some other tip does not carry this one: the mirror is
// stale, and the refusal says nothing is on its way.
func TestDecorateMirrorStalePendingOtherTip(t *testing.T) {
	t.Parallel()
	bare, _, rec, repos := mirrorStaleFixture(t)
	lerr := checksMissingErr()
	decorateMirrorStale(context.Background(), repos, fakePending{branch: "feat", push: githubapp.PendingPush{SHA: "bbb"}}, rec, branchTip(t, bare, "feat"), "feat", lerr)
	if lerr.Code != "checks_missing" || lerr.Details["mirror_stale"] != true || lerr.Details["mirror_push"] != "none" {
		t.Fatalf("refusal = %s %+v; want checks_missing mirror_stale with mirror_push none", lerr.Code, lerr.Details)
	}
}

// A failed last push with nothing queued is stale, and the refusal carries
// the push's error.
func TestDecorateMirrorStaleFailedPush(t *testing.T) {
	t.Parallel()
	bare, tip, rec, repos := mirrorStaleFixture(t)
	if err := repos.SetGitHubMirrorRefStatus(context.Background(), "dev", "repo", "refs/heads/feat", "", "2026-07-14T02:00:00Z",
		"remote: Repository not found. https://x-access-token:secret@github.com/dev/upstream"); err != nil {
		t.Fatal(err)
	}
	lerr := checksMissingErr()
	decorateMirrorStale(context.Background(), repos, fakePending{}, rec, branchTip(t, bare, "feat"), "feat", lerr)
	if lerr.Code != "checks_missing" || lerr.Details["mirror_stale"] != true || lerr.Details["mirror_push"] != "failed" || lerr.Details["forge_sha"] != tip {
		t.Fatalf("refusal = %s %+v; want mirror_stale with mirror_push failed", lerr.Code, lerr.Details)
	}
	msg, _ := lerr.Details["mirror_error"].(string)
	if !strings.Contains(msg, "Repository not found") || strings.Contains(msg, "secret") {
		t.Fatalf("mirror_error = %q; want the push's error, redacted", msg)
	}
}
