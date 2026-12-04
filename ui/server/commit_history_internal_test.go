package server

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
)

func TestFirstParentNeighbors(t *testing.T) {
	t.Parallel()
	bare, shas := fixtures.RepoLinearHistoryWithLanding(t, 4)
	ctx := context.Background()
	tip := shas[3]
	cases := []struct {
		sha          string
		max          int
		newer, older string
		found        bool
	}{
		{shas[3], 100, "", shas[2], true},
		{shas[1], 100, shas[2], shas[0], true},
		{shas[0], 100, shas[1], "", true},
		// Past the walk's bound: not found, so no navigation.
		{shas[0], 2, "", "", false},
		// Not on the branch at all.
		{strings.Repeat("a", 40), 100, "", "", false},
		// Not a full SHA: refused before git runs.
		{"--output=x", 100, "", "", false},
	}
	for _, c := range cases {
		n, err := testLocal(t, bare).FirstParentNeighbors(ctx, testRepo(t, bare), tip, c.sha, c.max)
		newer, older, found := n.Newer, n.Older, n.Found
		if err != nil {
			t.Fatalf("firstParentNeighbors(%s): %v", c.sha, err)
		}
		if newer != c.newer || older != c.older || found != c.found {
			t.Errorf("firstParentNeighbors(%s, max %d) = %q, %q, %v; want %q, %q, %v",
				c.sha, c.max, newer, older, found, c.newer, c.older, c.found)
		}
	}
}
