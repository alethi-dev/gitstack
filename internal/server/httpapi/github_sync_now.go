package httpapi

import (
	"context"
	"fmt"
)

// SyncGitHubNow runs one synchronous inbound sync for a GitHub-linked repo:
// issues, pull requests, the advance-only branch fast-forward backstop, and
// the repo's star count. It is the seam behind the SSR repo page's "Sync GitHub" button, so a user
// can pick up commits pushed straight to GitHub without waiting for a webhook
// delivery or the reconcile poll. Synchronous so the caller can surface
// failure; it deliberately does not touch the reconcile schedule -- an extra
// backstop sync later is harmless.
func (s *Server) SyncGitHubNow(ctx context.Context, ns, name string) error {
	if s.ghPoller == nil {
		return fmt.Errorf("github inbound is not configured")
	}
	rec, ok := s.repos.Get(ctx, ns, name)
	if !ok {
		return fmt.Errorf("no such repo: %s/%s", ns, name)
	}
	if !rec.GitHubLink.Configured() {
		return fmt.Errorf("%s/%s has no linked GitHub repository", ns, name)
	}
	_, err := s.ghPoller.Sync(ctx, *rec)
	s.refreshGitHubStats(ctx, *rec)
	return err
}
