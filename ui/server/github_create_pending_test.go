package server

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// pendingCreateProvider finds every repository under one fixed id.
type pendingCreateProvider struct {
	githubapp.Provider
	repoID int64
}

func (p pendingCreateProvider) FindRepo(_ context.Context, _ []int64, owner, name string) (githubapp.RepoInfo, error) {
	return githubapp.RepoInfo{Owner: owner, Name: name, RepoID: p.repoID, InstallationID: 1}, nil
}

// linkRecordingStore records SetGitHubLink calls.
type linkRecordingStore struct {
	registry.Store
	set []registry.GitHubLink
}

func (s *linkRecordingStore) SetGitHubLink(_ context.Context, _, _ string, link registry.GitHubLink) error {
	s.set = append(s.set, link)
	return nil
}

// A pending create finishes only on the GitHub repository GitStack created:
// a repository under that name with another id is refused and the link is
// not written.
func TestTryCompletePendingGitHubCreateRefusesARecreatedRepo(t *testing.T) {
	t.Parallel()
	store := &linkRecordingStore{}
	s := &Server{opts: Options{GitHubAppProvider: pendingCreateProvider{repoID: 5}, Repos: store}}
	rec := &registry.Repo{Namespace: "alice", Name: "app", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "app", RepoID: 999999}}
	form := &views.ReposPageGitHubCreate{GitHubOwner: "acme", Name: "app"}

	if s.tryCompletePendingGitHubCreate(context.Background(), &users.User{}, rec, form, false) {
		t.Fatal("finished a pending create on a repository with another id")
	}
	if form.Error != "The GitHub repository acme/app is no longer the one GitStack created." {
		t.Errorf("form.Error = %q", form.Error)
	}
	if len(store.set) != 0 {
		t.Fatalf("link written: %+v; want it unchanged", store.set)
	}

	// The id GitStack recorded: it finishes.
	rec.GitHubLink.RepoID = 5
	form = &views.ReposPageGitHubCreate{GitHubOwner: "acme", Name: "app"}
	if !s.tryCompletePendingGitHubCreate(context.Background(), &users.User{}, rec, form, false) || form.Error != "" {
		t.Fatalf("matching id: finished = false, form.Error = %q; want it finished", form.Error)
	}
	if len(store.set) != 1 || store.set[0].InstallationID != 1 || store.set[0].RepoID != 5 {
		t.Fatalf("link written = %+v; want installation 1, repo id 5", store.set)
	}
}
