package httpapi

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
)

// ghCheckReader reads a GitHub inbound source's raw check rows as the
// neutral checks table holds them (githubinbound.Neutral), for tests whose
// fixtures write GitHub-shaped rows.
type ghCheckReader struct {
	r interface {
		ChecksForCommits(ctx context.Context, ns, name string, shas []string) (map[string][]githubinbound.Check, error)
	}
}

func (g ghCheckReader) ChecksForCommits(ctx context.Context, ns, name string, shas []string) (map[string][]checks.Check, error) {
	by, err := g.r.ChecksForCommits(ctx, ns, name, shas)
	if err != nil {
		return nil, err
	}
	return githubinbound.NeutralByCommit(by), nil
}

func (g ghCheckReader) ChecksForRepoCommits(ctx context.Context, reqs []checks.RepoCommits) ([]map[string][]checks.Check, error) {
	out := make([]map[string][]checks.Check, len(reqs))
	for i, r := range reqs {
		got, err := g.ChecksForCommits(ctx, r.Namespace, r.Name, r.SHAs)
		if err != nil {
			return nil, err
		}
		out[i] = got
	}
	return out, nil
}

// setGHChecks serves src's GitHub-shaped rows as the repo's checks.
func (c *charRepo) setGHChecks(src charChecks) {
	c.srv.ghInbound = src
	c.srv.checks = ghCheckReader{src}
}
