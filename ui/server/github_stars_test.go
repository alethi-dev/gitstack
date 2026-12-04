package server

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

func TestGitHubRepoStars(t *testing.T) {
	t.Parallel()
	linked := registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9, Stars: 12}
	public := linked
	public.Public = true
	unlinked := public
	unlinked.InstallationID = 0
	for name, tc := range map[string]struct {
		link registry.GitHubLink
		want int
	}{
		"public":   {public, 12},
		"private":  {linked, 0},
		"unlinked": {unlinked, 0},
	} {
		if got := githubRepoStars(tc.link); got != tc.want {
			t.Errorf("%s: githubRepoStars = %d; want %d", name, got, tc.want)
		}
	}
}
