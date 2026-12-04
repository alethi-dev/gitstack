package httpapi

import (
	"context"
	"fmt"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

// redirectPullRequest is the GitHub App's answer to a pull request opened (or
// reopened) on the GitHub mirror of a public repo whose landing policy sets
// [mirror] pull_requests = "close": the repo takes contributions only on
// GitStack, and a merge on GitHub would bypass lanes, the landing policy and
// the CLA, so the App comments with the way to contribute and closes the PR.
// It reports whether it closed the PR. Every other repo (the default, a
// private repo, a policy that can't be read) keeps the PR import, and so does
// a PR GitHub refuses to close.
func (s *Server) redirectPullRequest(ctx context.Context, ns, name string, pr githubinbound.PullRequest) bool {
	rec, ok := s.repos.Get(ctx, ns, name)
	if !ok || rec == nil || rec.Visibility != registry.VisibilityPublic || !rec.GitHubLink.Configured() || s.ghAppProvider == nil {
		return false
	}
	f, err := s.mirrorPolicy(ctx, rec)
	if err != nil {
		log.WarnContext(ctx, "pull request redirect: landing policy unreadable; pull request left open", "repo", rec.QualifiedName(), "pr", pr.Number, "err", err)
		return false
	}
	if f.PullRequests != reviewpolicy.PullRequestsClose {
		return false
	}
	if _, err := s.ghAppProvider.CreatePRComment(ctx, rec.GitHubLink, pr.Number, prRedirectComment(s.cfg.PublicURL, rec), ""); err != nil {
		log.WarnContext(ctx, "pull request redirect: comment", "repo", rec.QualifiedName(), "pr", pr.Number, "err", err)
	}
	if _, err := s.ghAppProvider.ClosePR(ctx, rec.GitHubLink, pr.Number, ""); err != nil {
		log.WarnContext(ctx, "pull request redirect: close", "repo", rec.QualifiedName(), "pr", pr.Number, "err", err)
		return false
	}
	return true
}

// prRedirectComment is the comment a redirected pull request gets.
func prRedirectComment(publicURL string, rec *registry.Repo) string {
	base := strings.TrimRight(publicURL, "/")
	return fmt.Sprintf("Thanks for the pull request. This repository takes contributions on GitStack, and this GitHub repository is a read-only mirror, so pull requests here are closed.\n\n"+
		"To send this change through your own lane:\n\n"+
		"1. Install gs: `curl -fsSL https://gitstack.sh/install.sh | sh`\n"+
		"2. Sign in: `gs login`\n"+
		"3. Clone: `gs clone %s`\n"+
		"4. Commit your change on a branch, then run `gs submit`.\n\n"+
		"The guide: %s/docs/contributing-through-a-lane. The maintainers review it at %s/%s.",
		rec.QualifiedName(), base, base, rec.QualifiedName())
}
