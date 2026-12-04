package httpapi

import (
	"context"
	"errors"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"path/filepath"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// branchDeleteRepos resolves exactly one repo, by name and by GitHub repo id,
// which is all the branch-delete path and the webhook receiver ask of the
// registry.
type branchDeleteRepos struct {
	registry.Store
	rec registry.Repo
}

func (r branchDeleteRepos) Get(ctx context.Context, ns, name string) (*registry.Repo, bool) {
	if ns != r.rec.Namespace || name != r.rec.Name {
		return nil, false
	}
	rec := r.rec
	return &rec, true
}

func (r branchDeleteRepos) ByID(ctx context.Context, id string) (*registry.Repo, bool) {
	if id != r.rec.ID {
		return nil, false
	}
	rec := r.rec
	return &rec, true
}

func (r branchDeleteRepos) ByGitHubRepoID(ctx context.Context, id int64) (*registry.Repo, bool) {
	if id != r.rec.GitHubLink.RepoID {
		return nil, false
	}
	rec := r.rec
	return &rec, true
}

// newBranchDeleteFixture builds a GitHub-linked forge repo with main and a
// "feature" branch one commit above it, and returns the server, the bare path,
// and feature's tip (the before SHA a GitHub deletion of it would carry).
func newBranchDeleteFixture(t *testing.T) (s *Server, bare, featureTip string) {
	t.Helper()
	root := repocachetest.Root(t)
	bare = repotest.Path(root, "acme", "widgets")
	branchSyncMustGit(t, "init", "--bare", "--initial-branch=main", bare)
	base := branchSyncCommitEmpty(t, bare, "base")
	branchSyncGitCapture(t, bare, "update-ref", "refs/heads/main", base)
	featureTip = branchSyncCommitOnParent(t, bare, base, "feature work")
	branchSyncGitCapture(t, bare, "update-ref", "refs/heads/feature", featureTip)

	rec := registry.Repo{
		ID:        repotest.ID("acme", "widgets"),
		Namespace: "acme", Name: "widgets", DefaultBranch: "main",
		GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "widgets", RepoID: 42, InstallationID: 7},
	}
	s = withLocalGit(&Server{
		cfg:   &config.Config{RepoRoot: root},
		repos: branchDeleteRepos{rec: rec},
	})
	return s, bare, featureTip
}

func saveBranchReview(t *testing.T, bare, id, branch, status string) {
	t.Helper()
	r := &store.Review{
		ReviewID:         id,
		Repo:             "acme/widgets",
		BranchName:       branch,
		BaseBranch:       "main",
		PositionInStack:  1,
		AuthorULID:       "01HPABCDEFGHJKMNPQRSTVWXYZ",
		Title:            "demo",
		Status:           status,
		CreatedAt:        "2026-09-26T10:00:00Z",
		DefaultMergeKind: store.MergeKindSquash,
	}
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		t.Fatalf("save %s: %v", id, err)
	}
}

// TestGitHubBranchDeleteRemovesFinishedForgeBranch is issue #298: a branch
// merged and deleted on GitHub, whose GitStack reviews are all landed or
// abandoned and whose forge tip is exactly what GitHub deleted, goes from the
// forge too, and takes its stack description with it the way a forge-side
// branch delete does.
func TestGitHubBranchDeleteRemovesFinishedForgeBranch(t *testing.T) {
	t.Parallel()
	s, bare, tip := newBranchDeleteFixture(t)
	saveBranchReview(t, bare, "R1", "feature", store.StatusLanded)
	saveBranchReview(t, bare, "R2", "feature", store.StatusAbandoned)
	ctx := context.Background()
	if err := storetest.SetBranchDescription(ctx, bare, "feature", "the stack", "01HPABCDEFGHJKMNPQRSTVWXYZ"); err != nil {
		t.Fatalf("set description: %v", err)
	}

	if got := s.followGitHubBranchDelete(ctx, "acme", "widgets", "refs/heads/feature", tip); got != ghBranchDeleted {
		t.Fatalf("outcome = %q; want %q", got, ghBranchDeleted)
	}
	if sha, exists := branchSyncLocalRef(t, bare, "feature"); exists {
		t.Fatalf("forge still has refs/heads/feature at %s; want it deleted with GitHub's", sha)
	}
	if d, _, err := storetest.LoadBranchDescription(ctx, bare, "feature"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("stack description = %+v, err %v; want it retired with the branch", d, err)
	}
}

// TestGitHubBranchDeleteKeepsForgeBranch covers every reason to keep the
// forge copy. Each case must keep the branch for its own reason, so a guard
// that stops working cannot hide behind another one.
func TestGitHubBranchDeleteKeepsForgeBranch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(t *testing.T, bare, tip string) (branch, before string)
		want  string
	}{
		{
			name: "default branch",
			setup: func(t *testing.T, bare, tip string) (string, string) {
				main, _ := branchSyncLocalRef(t, bare, "main")
				return "main", main
			},
			want: ghBranchKeptDefault,
		},
		{
			name: "pull request mirror branch",
			setup: func(t *testing.T, bare, tip string) (string, string) {
				branchSyncGitCapture(t, bare, "update-ref", "refs/heads/gh-pr/7", tip)
				return "gh-pr/7", tip
			},
			want: ghBranchKeptManaged,
		},
		{
			name: "CI request branch",
			setup: func(t *testing.T, bare, tip string) (string, string) {
				branch := githubapp.CIBranchPrefix + "R1"
				branchSyncGitCapture(t, bare, "update-ref", "refs/heads/"+branch, tip)
				return branch, tip
			},
			want: ghBranchKeptManaged,
		},
		{
			name: "open review on the branch",
			setup: func(t *testing.T, bare, tip string) (string, string) {
				saveBranchReview(t, bare, "R1", "feature", store.StatusLanded)
				saveBranchReview(t, bare, "R2", "feature", store.StatusOpen)
				return "feature", tip
			},
			want: ghBranchKeptOpenReviews,
		},
		{
			name: "forge tip moved past what GitHub deleted",
			setup: func(t *testing.T, bare, tip string) (string, string) {
				ahead := branchSyncCommitOnParent(t, bare, tip, "forge-only work")
				branchSyncGitCapture(t, bare, "update-ref", "refs/heads/feature", ahead)
				return "feature", tip
			},
			want: ghBranchKeptTipMoved,
		},
		{
			name: "forge tip diverged from what GitHub deleted",
			setup: func(t *testing.T, bare, tip string) (string, string) {
				main, _ := branchSyncLocalRef(t, bare, "main")
				other := branchSyncCommitOnParent(t, bare, main, "github rewrote the branch")
				return "feature", other
			},
			want: ghBranchKeptTipMoved,
		},
		{
			name: "forge tip behind a deleted tip that cannot be fetched",
			setup: func(t *testing.T, bare, tip string) (string, string) {
				// No GitHub provider in this fixture, and the bare repo has
				// never seen this commit.
				return "feature", "1111111111111111111111111111111111111111"
			},
			want: ghBranchKeptUnverified,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, bare, tip := newBranchDeleteFixture(t)
			branch, before := tc.setup(t, bare, tip)
			wantSHA, _ := branchSyncLocalRef(t, bare, branch)

			got := s.followGitHubBranchDelete(context.Background(), "acme", "widgets", "refs/heads/"+branch, before)
			if got != tc.want {
				t.Fatalf("outcome = %q; want %q", got, tc.want)
			}
			if sha, exists := branchSyncLocalRef(t, bare, branch); !exists || sha != wantSHA {
				t.Fatalf("refs/heads/%s = %q (exists=%v); want kept at %s", branch, sha, exists, wantSHA)
			}
		})
	}
}

// TestGitHubBranchDeleteRemovesStaleForgeCopy: the push webhook only syncs the
// default branch, so a PR branch's forge copy is often a few commits behind
// when GitHub deletes it on merge. A forge tip that is an ancestor of the
// deleted tip holds nothing GitHub lacked, so it goes too.
func TestGitHubBranchDeleteRemovesStaleForgeCopy(t *testing.T) {
	t.Parallel()
	s, bare, tip := newBranchDeleteFixture(t)
	githubTip := branchSyncCommitOnParent(t, bare, tip, "review fix pushed to GitHub")

	if got := s.followGitHubBranchDelete(context.Background(), "acme", "widgets", "refs/heads/feature", githubTip); got != ghBranchDeleted {
		t.Fatalf("outcome = %q; want %q", got, ghBranchDeleted)
	}
	if sha, exists := branchSyncLocalRef(t, bare, "feature"); exists {
		t.Fatalf("forge still has refs/heads/feature at %s; want the stale copy deleted", sha)
	}
}

// TestGitHubBranchDeleteFetchesDeletedTip: when the forge never saw the tip
// GitHub deleted, it is fetched from GitHub by id to prove the forge copy is
// an ancestor of it.
func TestGitHubBranchDeleteFetchesDeletedTip(t *testing.T) {
	t.Parallel()
	s, bare, tip := newBranchDeleteFixture(t)
	ghRoot := t.TempDir()
	ghBare := filepath.Join(ghRoot, "acme", "widgets.git")
	branchSyncMustGit(t, "init", "--bare", "--initial-branch=main", ghBare)
	branchSyncMustGit(t, "--git-dir", bare, "push", ghBare, "refs/heads/main:refs/heads/main", "refs/heads/feature:refs/heads/feature")
	githubTip := branchSyncCommitOnParent(t, ghBare, tip, "review fix only GitHub has")
	// GitHub deletes the branch on merge; the PR ref keeps the commit reachable.
	branchSyncGitCapture(t, ghBare, "update-ref", "refs/pull/5/head", githubTip)
	branchSyncGitCapture(t, ghBare, "update-ref", "-d", "refs/heads/feature")
	prov, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot})
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}
	s.ghAppProvider = prov

	if got := s.followGitHubBranchDelete(context.Background(), "acme", "widgets", "refs/heads/feature", githubTip); got != ghBranchDeleted {
		t.Fatalf("outcome = %q; want %q", got, ghBranchDeleted)
	}
	if sha, exists := branchSyncLocalRef(t, bare, "feature"); exists {
		t.Fatalf("forge still has refs/heads/feature at %s; want it deleted", sha)
	}
}

// TestGitHubBranchDeleteOfAbsentForgeBranchIsANoOp: the forge deleting a
// branch itself (gs cleanup) mirrors the delete to GitHub, and GitHub then
// sends the deletion back. The echo finds nothing to do.
func TestGitHubBranchDeleteOfAbsentForgeBranchIsANoOp(t *testing.T) {
	t.Parallel()
	s, _, tip := newBranchDeleteFixture(t)
	if got := s.followGitHubBranchDelete(context.Background(), "acme", "widgets", "refs/heads/gone", tip); got != ghBranchAbsent {
		t.Fatalf("outcome = %q; want %q", got, ghBranchAbsent)
	}
}

// TestWebhookBranchDeletionFollowsOnForge drives the wiring: the receiver the
// synchronous handler and the async worker both build hands a GitHub branch
// deletion to followGitHubBranchDelete, which runs off the processing path.
func TestWebhookBranchDeletionFollowsOnForge(t *testing.T) {
	t.Parallel()
	s, bare, tip := newBranchDeleteFixture(t)
	payload := `{"ref":"refs/heads/feature","before":"` + tip +
		`","after":"0000000000000000000000000000000000000000","deleted":true,"repository":{"id":42},"installation":{"id":7}}`

	status, err := s.newWebhookReceiver().Process(context.Background(), "push", []byte(payload))
	if err != nil || status != 200 {
		t.Fatalf("Process = %d, %v; want 200, nil", status, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, exists := branchSyncLocalRef(t, bare, "feature"); !exists {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("forge still has refs/heads/feature after GitHub deleted it")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
