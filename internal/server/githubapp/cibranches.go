package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// CIBranch is one branch of GitHub's gitstack/ci/ namespace: Name is the
// part after the prefix (a check request's id), SHA its commit.
type CIBranch struct {
	Name string
	SHA  string
}

// CIBranchLister lists a linked repo's gitstack/ci/ branches on GitHub,
// for the sweep that deletes those GitStack no longer needs (a deletion
// lost to a restart or a mirror outage). The github-mode provider
// implements it.
type CIBranchLister interface {
	ListCIBranches(ctx context.Context, link registry.GitHubLink) ([]CIBranch, error)
}

// ciBranchesMaxPages bounds ListCIBranches: 1,000 branches, far more than
// the requests one repo has open; the rest wait for the next sweep.
const ciBranchesMaxPages = 10

func (p *gitHubProvider) ListCIBranches(ctx context.Context, link registry.GitHubLink) ([]CIBranch, error) {
	token, err := p.issueToken(ctx, link)
	if err != nil {
		return nil, err
	}
	prefix := "heads/" + CIBranchPrefix
	path := fmt.Sprintf("/repos/%s/%s/git/matching-refs/%s?per_page=100", link.Owner, link.Repo, prefix)
	var out []CIBranch
	err = p.pagedGet(ctx, link.InstallationID, token, path, ciBranchesMaxPages, func(body []byte) error {
		var page []struct {
			Ref    string `json:"ref"`
			Object struct {
				SHA string `json:"sha"`
			} `json:"object"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		for _, r := range page {
			if name, ok := strings.CutPrefix(r.Ref, "refs/"+prefix); ok && name != "" {
				out = append(out, CIBranch{Name: name, SHA: r.Object.SHA})
			}
		}
		return nil
	})
	return out, err
}
