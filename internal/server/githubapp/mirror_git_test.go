package githubapp

import (
	"context"
	"github.com/alethi-dev/gitstack/internal/server/repos/mirrorgit"
	"os/exec"
	"sort"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// testGit is the git side for the mirror tests (gitserver/local imports this
// package, so they cannot use it): one bare repo at any path, pushing
// through PushMirrorMove with the remote the provider mints for the repo's
// registered link, as gitserver/local does with the app's
// MirrorCredentials. The provider is asked once per MirrorPush call.
type testGit struct {
	bare     string
	provider Provider
	repos    registry.Store
}

func newTestGit(bare string, provider Provider, repos registry.Store) *testGit {
	return &testGit{bare: bare, provider: provider, repos: repos}
}

func (g *testGit) MirrorPush(ctx context.Context, repo gitserver.RepoID, moves []gitserver.MirrorMove) ([]gitserver.MirrorOutcome, error) {
	// By the repo's id, as the real callbacks find it (MirrorCredentials).
	rec, ok := registry.Resolve(ctx, g.repos, repo)
	if !ok {
		return nil, gitserver.ErrRepoNotFound
	}
	remote, remoteErr := g.provider.RemoteURL(ctx, rec.GitHubLink)
	out := make([]gitserver.MirrorOutcome, len(moves))
	for i, mv := range moves {
		out[i] = gitserver.MirrorOutcome{Branch: mv.Branch, SHA: mv.New}
		err := remoteErr
		if err == nil {
			err = mirrorgit.PushMirrorMove(ctx, g.bare, remote, mv)
		}
		if err != nil {
			out[i].Error = err.Error()
			continue
		}
		out[i].OK = true
	}
	return out, nil
}

func (g *testGit) MirrorHeads(ctx context.Context, repo gitserver.RepoID) (map[string]string, error) {
	ns, name, _ := repo.NamespaceName()
	rec, ok := g.repos.Get(ctx, ns, name)
	if !ok {
		return nil, gitserver.ErrRepoNotFound
	}
	remote, err := g.provider.RemoteURL(ctx, rec.GitHubLink)
	if err != nil {
		return nil, err
	}
	return mirrorgit.RemoteHeads(ctx, g.bare, remote)
}

func (g *testGit) MirrorTags(ctx context.Context, repo gitserver.RepoID) (map[string]string, error) {
	ns, name, _ := repo.NamespaceName()
	rec, ok := g.repos.Get(ctx, ns, name)
	if !ok {
		return nil, gitserver.ErrRepoNotFound
	}
	remote, err := g.provider.RemoteURL(ctx, rec.GitHubLink)
	if err != nil {
		return nil, err
	}
	return mirrorgit.RemoteTags(ctx, g.bare, remote)
}

func (g *testGit) Tags(ctx context.Context, _ gitserver.RepoID) (map[string]string, error) {
	raw, err := exec.CommandContext(ctx, "git", "--git-dir", g.bare, "for-each-ref", "--format=%(refname) %(objectname)", "refs/tags").Output()
	if err != nil {
		return nil, err
	}
	tags := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if ref, sha, ok := strings.Cut(line, " "); ok {
			tags[strings.TrimPrefix(ref, "refs/tags/")] = sha
		}
	}
	return tags, nil
}

func (g *testGit) Refs(ctx context.Context, _ gitserver.RepoID) (gitserver.Refs, error) {
	raw, err := exec.CommandContext(ctx, "git", "--git-dir", g.bare, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads").Output()
	if err != nil {
		return gitserver.Refs{}, err
	}
	out := string(raw)
	var refs gitserver.Refs
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		ref, sha, ok := strings.Cut(line, " ")
		if ok && IsBranchUpdate(ref) {
			refs.Branches = append(refs.Branches, gitserver.Branch{Name: strings.TrimPrefix(ref, "refs/heads/"), SHA: sha})
		}
	}
	sort.Slice(refs.Branches, func(i, j int) bool { return refs.Branches[i].Name < refs.Branches[j].Name })
	return refs, nil
}

// testProvider and setTestProvider reach the provider behind a test
// mirror's git side.
func testProvider(m *Mirror) Provider { return m.Git.(*testGit).provider }

func setTestProvider(m *Mirror, p Provider) { m.Git.(*testGit).provider = p }
