package githubapp

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// RepoStats is what GitHub reports about a linked repository for display:
// its star count and whether it is public.
type RepoStats struct {
	Stars  int
	Public bool
	// Owner and Name are the repository's owner and name as GitHub has
	// them now, "" when the reading did not say (a webhook payload's stats).
	// A repository renamed or transferred on GitHub keeps its id, which the
	// link records, so a reading by id finds it under its new name.
	Owner string
	Name  string
}

// RepoStats reads the linked repository's star count and visibility with
// the installation's token. Webhook payloads carry the same two fields, so
// this is only the backstop for a repo that has had no deliveries lately.
func (p *gitHubProvider) RepoStats(ctx context.Context, link registry.GitHubLink) (RepoStats, error) {
	token, err := p.issueToken(ctx, link)
	if err != nil {
		return RepoStats{}, err
	}
	var out struct {
		Stars    int    `json:"stargazers_count"`
		Private  bool   `json:"private"`
		FullName string `json:"full_name"`
	}
	// By the repository's id when the link records it: the name GitStack
	// has may be one GitHub gave up (a rename there), and a repository
	// created under it since is another one.
	path := "/repos/" + url.PathEscape(link.Owner) + "/" + url.PathEscape(link.Repo)
	if link.RepoID != 0 {
		path = "/repositories/" + strconv.FormatInt(link.RepoID, 10)
	}
	status, err := p.getJSON(ctx, link.InstallationID, token, path, &out)
	if err != nil {
		return RepoStats{}, err
	}
	if status != http.StatusOK {
		return RepoStats{}, fmt.Errorf("repo stats: status %d", status)
	}
	stats := RepoStats{Stars: out.Stars, Public: !out.Private}
	if owner, name, ok := strings.Cut(out.FullName, "/"); ok && ValidateRepoRef(owner, name) == nil {
		stats.Owner, stats.Name = owner, name
	}
	return stats, nil
}
