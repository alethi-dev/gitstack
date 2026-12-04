package server

import (
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// GitStack merges a PR by squash or rebase only, so the Merge PR step never
// offers GitHub's merge commit, even on a repo that enables it.
func TestAllowedMergeMethodsNeverOffersMergeCommit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		link registry.GitHubLink
		want []string
	}{
		{registry.GitHubLink{AllowSquashMerge: true, AllowMergeCommit: true, AllowRebaseMerge: true}, []string{"squash", "rebase"}},
		{registry.GitHubLink{AllowMergeCommit: true, AllowRebaseMerge: true}, []string{"rebase"}},
		{registry.GitHubLink{AllowMergeCommit: true}, nil},
	} {
		if got := allowedMergeMethods(c.link); !slices.Equal(got, c.want) {
			t.Errorf("allowedMergeMethods(%+v) = %v; want %v", c.link, got, c.want)
		}
	}
}
