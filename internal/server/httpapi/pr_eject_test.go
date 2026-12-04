package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// ejectRunGit shells out to git against a real bare repo so the materializer's
// fetch/ref/manifest plumbing exercises true git behavior without any network.
func ejectRunGit(ctx context.Context, bare string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--git-dir", bare}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return out.Bytes(), &ejectGitError{args: args, stderr: errb.String(), err: err}
	}
	return out.Bytes(), nil
}

type ejectGitError struct {
	args   []string
	stderr string
	err    error
}

func (e *ejectGitError) Error() string {
	return "git " + strings.Join(e.args, " ") + ": " + e.err.Error() + "\n" + e.stderr
}

func ejectMustGit(t *testing.T, bare string, args ...string) string {
	t.Helper()
	out, err := ejectRunGit(context.Background(), bare, args...)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// ejectCommitInBare authors a commit object directly in a bare repo and points
// refName at it. Returns the commit SHA. parent may be "".
func ejectCommitInBare(t *testing.T, bare, refName, fileName, content, parent string) string {
	t.Helper()
	// blob
	blobCmd := exec.Command("git", "--git-dir", bare, "hash-object", "-w", "--stdin")
	blobCmd.Stdin = strings.NewReader(content)
	blobOut, err := blobCmd.Output()
	if err != nil {
		t.Fatalf("hash-object: %v", err)
	}
	blob := strings.TrimSpace(string(blobOut))
	mkCmd := exec.Command("git", "--git-dir", bare, "mktree")
	mkCmd.Stdin = strings.NewReader("100644 blob " + blob + "\t" + fileName + "\n")
	treeOut, err := mkCmd.Output()
	if err != nil {
		t.Fatalf("mktree: %v", err)
	}
	tree := strings.TrimSpace(string(treeOut))
	args := []string{"--git-dir", bare, "commit-tree", tree, "-m", "msg " + content}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	ctCmd := exec.Command("git", args...)
	ctCmd.Env = append(ctCmd.Environ(),
		"GIT_AUTHOR_NAME=tester", "GIT_AUTHOR_EMAIL=tester@example.com",
		"GIT_AUTHOR_DATE=2026-06-13T00:00:00Z",
		"GIT_COMMITTER_NAME=tester", "GIT_COMMITTER_EMAIL=tester@example.com",
		"GIT_COMMITTER_DATE=2026-06-13T00:00:00Z",
	)
	commitOut, err := ctCmd.Output()
	if err != nil {
		t.Fatalf("commit-tree: %v", err)
	}
	commit := strings.TrimSpace(string(commitOut))
	ejectMustGit(t, bare, "update-ref", refName, commit)
	return commit
}

// ejectFixture is a server whose repo root/site is linked to GitHub
// repo root/site and carries a PR-synced review: a real Materializer over
// the server's own bare repo (the same path repo.Path resolves) has
// materialized pull request number, whose head lives in headRepo
// ("root/site" for a same-repo pull request, another repo for a fork).
type ejectFixture struct {
	srv        *Server
	ts         *httptest.Server
	gstore     *githubinbound.SQLiteStore
	serverBare string
	reviewID   string
}

func newEjectFixture(t *testing.T, number int, headRepo string) ejectFixture {
	t.Helper()
	prov := &fakePRProvider{}
	srv, ts, gstore := newPRWriteBackServer(t, prov)
	mustCreateRepo(t, srv, "root", "site")
	if err := srv.repos.SetGitHubLink(context.Background(), "root", "site", registry.GitHubLink{
		Owner: "root", Repo: "site", RepoID: 4242, InstallationID: 9, AllowSquashMerge: true,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}

	// Server bare repo (created by mustCreateRepo). Resolve via repo.Path so the
	// materializer's bareOf matches exactly what the handlers use.
	serverBare := registeredBare(t, srv, "root", "site")

	// Source ("GitHub") bare carrying refs/pull/<n>/head, the ref the
	// materializer fetches.
	source := filepath.Join(t.TempDir(), "source.git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", source).CombinedOutput(); err != nil {
		t.Fatalf("init source: %v\n%s", err, out)
	}
	base := ejectCommitInBare(t, source, "refs/heads/main", "README.md", "base\n", "")
	ejectMustGit(t, serverBare, "fetch", source, "+refs/heads/main:refs/heads/main")
	head := ejectCommitInBare(t, source, "refs/pull/"+strconv.Itoa(number)+"/head", "feature.txt", "hi\n", base)

	// Seed the PR projection row and materialize a PR-synced review.
	ctx := context.Background()
	if err := gstore.UpsertPullRequest(ctx, githubinbound.PullRequest{
		Namespace: "root", Name: "site", Number: number, State: "open", Title: "wip",
		BaseRef: "main", BaseSHA: base, HeadSHA: head, HeadRef: "feature", HeadRepoFullName: headRepo,
		CreatedAt: "2026-06-13T00:00:00Z", UpdatedAt: "2026-06-13T00:00:00Z",
	}); err != nil {
		t.Fatalf("seed pr: %v", err)
	}

	remoteOf := func(context.Context, string, string) (string, error) { return source, nil }
	cb := gitcallbacks.NewPullRequests(gstore, remoteOf)
	prs := local.NewPullRequests(srv.cfg.RepoRoot, "00000000000000000000SYSTEM", cb)
	prs.SetRunGit(ejectRunGit)
	srv.WithGitHubMaterializer(prs, cb)

	if err := MaterializeFunc(srv.repos, prs, nil)(ctx, "root", "site", number, nil); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	pr, ok, err := gstore.GetPullRequest(ctx, "root", "site", number)
	if err != nil || !ok || pr.ReviewID == "" {
		t.Fatalf("pr not materialized: ok=%v err=%v reviewID=%q", ok, err, pr.ReviewID)
	}
	return ejectFixture{srv: srv, ts: ts, gstore: gstore, serverBare: serverBare, reviewID: pr.ReviewID}
}

// TestEjectHandlerDetachesPRSyncedReview drives POST /reviews/{id}/eject
// through the HTTP layer on a same-repo pull request.
func TestEjectHandlerDetachesPRSyncedReview(t *testing.T) {
	t.Parallel()
	const number = 12
	f := newEjectFixture(t, number, "root/site")
	srv, ts, gstore, serverBare, reviewID := f.srv, f.ts, f.gstore, f.serverBare, f.reviewID
	ctx := context.Background()

	// Observers on the review topic must hear about the eject (issue #126).
	evSub := srv.bus.Subscribe(events.ReviewTopic(repotest.ID("root", "site"), reviewID))
	defer evSub.Close()

	// POST eject → 200 + new branch name off gh-pr/*.
	res := authedPost(t, ts.URL+"/api/v1/repos/root/site/reviews/"+reviewID+"/eject", `{}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("eject status = %d; want 200", res.StatusCode)
	}
	ejectEvent := awaitEvent(t, evSub, "review.stack_changed")
	if ejectEvent["review_id"] != reviewID {
		t.Errorf("eject event payload = %v", ejectEvent)
	}
	var body struct {
		OK     bool   `json:"ok"`
		Branch string `json:"branch"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !body.OK {
		t.Errorf("ok=false; want true")
	}
	if body.Branch == "" || strings.HasPrefix(body.Branch, "gh-pr/") {
		t.Errorf("branch=%q; want a native (non gh-pr/*) name", body.Branch)
	}

	// Reload review from the bare: detached.
	rev, _, err := storetest.LoadReview(ctx, serverBare, reviewID)
	if err != nil {
		t.Fatalf("load after eject: %v", err)
	}
	if rev.Origin != "" || rev.OriginRef != "" {
		t.Errorf("origin not cleared: Origin=%q OriginRef=%q", rev.Origin, rev.OriginRef)
	}
	if strings.HasPrefix(rev.BranchName, "gh-pr/") {
		t.Errorf("branch still gh-pr/*: %q", rev.BranchName)
	}
	if rev.BranchName != body.Branch {
		t.Errorf("response branch %q != review branch %q", body.Branch, rev.BranchName)
	}

	// Projection pointer cleared.
	prAfter, _, _ := gstore.GetPullRequest(ctx, "root", "site", number)
	if prAfter.ReviewID != "" {
		t.Errorf("pr.ReviewID not cleared: %q", prAfter.ReviewID)
	}

	// Ejecting again is a 200 no-op (already native).
	res2 := authedPost(t, ts.URL+"/api/v1/repos/root/site/reviews/"+reviewID+"/eject", `{}`)
	if res2.StatusCode != http.StatusOK {
		t.Fatalf("eject #2 status = %d; want 200 (idempotent)", res2.StatusCode)
	}
}

// TestEjectDisabledWhenNoMaterializer asserts the disabled guard returns a
// 503-style error (mirroring the other PR handlers) when no materializer is
// wired.
func TestEjectDisabledWhenNoMaterializer(t *testing.T) {
	t.Parallel()
	prov := &fakePRProvider{}
	srv, ts, _ := newPRWriteBackServer(t, prov)
	mustCreateRepo(t, srv, "root", "site")
	if err := srv.repos.SetGitHubLink(context.Background(), "root", "site", registry.GitHubLink{
		Owner: "root", Repo: "site", RepoID: 4242, InstallationID: 9, AllowSquashMerge: true,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	// No materializer wired → 503.
	res := authedPost(t, ts.URL+"/api/v1/repos/root/site/reviews/R1/eject", `{}`)
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d; want 503", res.StatusCode)
	}
}

// TestEjectRefusesForkPR: ejecting a pull request from a fork would make
// the fork's code a native branch the mirror pushes to GitHub as a branch
// of the base repo, where its workflows run with the repo's secrets. The
// eject is refused and the review stays PR-synced. A same-repo pull
// request (GitHub already has its code) still ejects.
func TestEjectRefusesForkPR(t *testing.T) {
	t.Parallel()
	// A fork, and a fork GitHub no longer names (deleted): both refused.
	for name, headRepo := range map[string]string{"fork": "outsider/site", "deleted fork": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newEjectFixture(t, 14, headRepo)
			res := authedPost(t, f.ts.URL+"/api/v1/repos/root/site/reviews/"+f.reviewID+"/eject", `{}`)
			var body struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if res.StatusCode != http.StatusConflict || body.Error.Code != "eject_fork_pr" {
				t.Fatalf("eject = %d %q; want 409 eject_fork_pr", res.StatusCode, body.Error.Code)
			}
			rev, _, err := storetest.LoadReview(context.Background(), f.serverBare, f.reviewID)
			if err != nil {
				t.Fatalf("load after refused eject: %v", err)
			}
			if rev.Origin != "github-pr" {
				t.Errorf("Origin = %q; want github-pr", rev.Origin)
			}
			if out, err := ejectRunGit(context.Background(), f.serverBare, "rev-parse", "--verify", "--quiet", "refs/heads/pr-14-synced"); err == nil {
				t.Errorf("refs/heads/pr-14-synced exists at %s", strings.TrimSpace(string(out)))
			}
		})
	}

	t.Run("same repo", func(t *testing.T) {
		t.Parallel()
		f := newEjectFixture(t, 15, "Root/Site")
		res := authedPost(t, f.ts.URL+"/api/v1/repos/root/site/reviews/"+f.reviewID+"/eject", `{}`)
		var body struct {
			Branch string `json:"branch"`
		}
		if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if res.StatusCode != http.StatusOK || body.Branch != "pr-15-synced" {
			t.Fatalf("eject = %d branch %q; want 200 pr-15-synced", res.StatusCode, body.Branch)
		}
	})
}
