package gitcallbacks

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// MirrorRemote answers gitserver.Callbacks.MirrorCredentials from the
// registry's GitHub link and the GitHub App provider, which mints the
// installation token into the remote URL. It is what the git side's
// GitHub operations ask on every mirror push, pull, prune and fetch.
type MirrorRemote struct {
	Repos    registry.Store
	Provider githubapp.Provider
}

// MirrorCredentials returns repo's mirror remote with a fresh token. A repo
// with no GitHub link answers Enabled false; an unknown repo is
// gitserver.ErrRepoNotFound; without a provider it is githubapp.ErrDisabled.
// The provider's own error passes through unwrapped, so a failed push
// records the same text it always has.
func (m MirrorRemote) MirrorCredentials(ctx context.Context, repo gitserver.RepoID) (gitserver.Remote, error) {
	// By the repo's id: a push queued before a rename asks for the renamed
	// repo's remote, never that of a repo created at its old name since.
	rec, ok := registry.Resolve(ctx, m.Repos, repo)
	if !ok || rec == nil {
		return gitserver.Remote{}, gitserver.ErrRepoNotFound
	}
	if !rec.GitHubLink.Configured() {
		return gitserver.Remote{}, nil
	}
	if m.Provider == nil {
		return gitserver.Remote{}, githubapp.ErrDisabled
	}
	url, err := m.Provider.RemoteURL(ctx, rec.GitHubLink)
	if err != nil {
		return gitserver.Remote{}, err
	}
	return gitserver.Remote{URL: url, Enabled: true}, nil
}
