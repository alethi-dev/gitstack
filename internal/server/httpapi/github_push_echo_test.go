package httpapi

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
)

// A push GitHub reports is an echo when its tip is reachable from the
// forge's branch (the tip or an ancestor of it), or, for a deletion, the
// forge already lacks the branch. Anything the forge cannot confirm is synced as usual.
func TestForgeMatchesPush(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base, c1, c2 := seedLandStack(t, bare)
	ctx := context.Background()
	for _, tc := range []struct {
		name, ref, after string
		want             bool
	}{
		{"at the tip", "refs/heads/main", base, true},
		{"behind the tip", "refs/heads/feat", c1, true},
		{"not on that branch", "refs/heads/main", c2, false},
		{"unknown commit", "refs/heads/main", "1234567890123456789012345678901234567890", false},
		{"branch the forge lacks", "refs/heads/gone", base, false},
		{"deletion of a branch the forge lacks", "refs/heads/gone", githubapp.ZeroSHA, true},
		{"deletion of a branch the forge has", "refs/heads/feat", githubapp.ZeroSHA, false},
	} {
		if got := srv.forgeMatchesPush(ctx, "tester", "demo", tc.ref, tc.after); got != tc.want {
			t.Errorf("%s: got %v; want %v", tc.name, got, tc.want)
		}
	}
	if srv.forgeMatchesPush(ctx, "tester", "nope", "refs/heads/main", base) {
		t.Error("unknown repo: got true")
	}
}
