package httpapi

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// withLocalGit gives a Server built as a struct literal the in-process git
// side New wires, asking s for mirror credentials at call time.
func withLocalGit(s *Server) *Server {
	gs := local.New(s.cfg.RepoRoot, local.WithCredentials(serverMirrorRemote{s}), local.WithPublisher(serverPublisher{s}))
	s.git, s.reviews, s.reviewWrites = gs, gs, gs
	s.github, s.lifecycle, s.settings = gs, gs, gs
	return s
}

// testMirror is a mirror queue pushing through the in-process git side
// over root, with credentials from repos and provider. Its pushes run in the
// background after the request that queued them returns, so cleanup waits
// for them: otherwise a push still writing into the mirror target races the
// TempDir removal registered before this call, and its outcome write races
// the store closing.
func testMirror(t *testing.T, root string, repos registry.Store, provider githubapp.Provider) *githubapp.Mirror {
	t.Helper()
	m := &githubapp.Mirror{
		Git:   local.New(root, local.WithCredentials(gitcallbacks.MirrorRemote{Repos: repos, Provider: provider})),
		Repos: repos,
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if !m.WaitIdle(ctx) {
			t.Errorf("mirror pushes still running at cleanup (%d pending)", m.Depth())
		}
	})
	return m
}
