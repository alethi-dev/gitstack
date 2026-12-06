package githubapp

import (
	"context"
	"sync/atomic"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Swap is a Provider that forwards each call to the Provider it holds,
// which Set replaces: the server hands one Swap to every consumer at
// boot, and the GitHub App the setup wizard stores takes effect without a
// restart (docs/design/2026-11-11-setup-wizard.md). A call already under
// way finishes on the provider it started on.
type Swap struct {
	p atomic.Pointer[providerBox]
}

type providerBox struct{ Provider }

// NewSwap is a Swap holding p.
func NewSwap(p Provider) *Swap {
	s := &Swap{}
	s.Set(p)
	return s
}

// Set replaces the provider later calls go to.
func (s *Swap) Set(p Provider) { s.p.Store(&providerBox{p}) }

// Current is the provider calls go to now.
func (s *Swap) Current() Provider { return s.p.Load().Provider }

var _ Provider = (*Swap)(nil)

func (s *Swap) InstallURL(state string) (string, error) {
	return s.Current().InstallURL(state)
}

func (s *Swap) UserAuthURL(state string) (string, error) {
	return s.Current().UserAuthURL(state)
}

func (s *Swap) VerifyInstallation(ctx context.Context, installationID int64) error {
	return s.Current().VerifyInstallation(ctx, installationID)
}

func (s *Swap) ExchangeUserCode(ctx context.Context, code string) (UserToken, error) {
	return s.Current().ExchangeUserCode(ctx, code)
}

func (s *Swap) RefreshUserToken(ctx context.Context, refreshToken string) (UserToken, error) {
	return s.Current().RefreshUserToken(ctx, refreshToken)
}

func (s *Swap) ListUserInstallations(ctx context.Context, userAccessToken string) ([]UserInstallation, error) {
	return s.Current().ListUserInstallations(ctx, userAccessToken)
}

func (s *Swap) OwnerInstallation(ctx context.Context, userAccessToken, owner string) (UserInstallation, error) {
	return s.Current().OwnerInstallation(ctx, userAccessToken, owner)
}

func (s *Swap) AuthenticatedUser(ctx context.Context, userAccessToken string) (UserAccount, error) {
	return s.Current().AuthenticatedUser(ctx, userAccessToken)
}

func (s *Swap) UserEmails(ctx context.Context, userAccessToken string) ([]UserEmail, error) {
	return s.Current().UserEmails(ctx, userAccessToken)
}

func (s *Swap) ConfirmOrgMembership(ctx context.Context, userAccessToken string, org string) (OrgMembership, error) {
	return s.Current().ConfirmOrgMembership(ctx, userAccessToken, org)
}

func (s *Swap) UserRepo(ctx context.Context, userAccessToken, owner, name string) (UserRepo, error) {
	return s.Current().UserRepo(ctx, userAccessToken, owner, name)
}

func (s *Swap) ListUserOrgs(ctx context.Context, userAccessToken string) ([]UserOrg, error) {
	return s.Current().ListUserOrgs(ctx, userAccessToken)
}

func (s *Swap) ListInstallationRepos(ctx context.Context, userAccessToken string, installationID int64) ([]InstallationRepo, error) {
	return s.Current().ListInstallationRepos(ctx, userAccessToken, installationID)
}

func (s *Swap) CreateRepo(ctx context.Context, accessToken string, req CreateRepoRequest) (RepoInfo, error) {
	return s.Current().CreateRepo(ctx, accessToken, req)
}

func (s *Swap) FindRepo(ctx context.Context, installationIDs []int64, owner string, name string) (RepoInfo, error) {
	return s.Current().FindRepo(ctx, installationIDs, owner, name)
}

func (s *Swap) RemoteURL(ctx context.Context, link registry.GitHubLink) (string, error) {
	return s.Current().RemoteURL(ctx, link)
}

func (s *Swap) ListIssues(ctx context.Context, link registry.GitHubLink, since string) ([]GitHubIssue, error) {
	return s.Current().ListIssues(ctx, link, since)
}

func (s *Swap) ListChecksForRef(ctx context.Context, link registry.GitHubLink, ref string) ([]GitHubCheck, error) {
	return s.Current().ListChecksForRef(ctx, link, ref)
}

func (s *Swap) ListStatusesForRef(ctx context.Context, link registry.GitHubLink, ref string) ([]GitHubCheck, error) {
	return s.Current().ListStatusesForRef(ctx, link, ref)
}

func (s *Swap) CreateIssueComment(ctx context.Context, link registry.GitHubLink, issueNumber int, body string, actingToken string) (GitHubIssueComment, error) {
	return s.Current().CreateIssueComment(ctx, link, issueNumber, body, actingToken)
}

func (s *Swap) SetIssueState(ctx context.Context, link registry.GitHubLink, issueNumber int, state string, reason string, actingToken string) (GitHubIssue, error) {
	return s.Current().SetIssueState(ctx, link, issueNumber, state, reason, actingToken)
}

func (s *Swap) CreateIssue(ctx context.Context, link registry.GitHubLink, title, body string, labels []string, actingToken string) (GitHubIssue, error) {
	return s.Current().CreateIssue(ctx, link, title, body, labels, actingToken)
}

func (s *Swap) ListPullRequests(ctx context.Context, link registry.GitHubLink, since string) ([]GitHubPullRequest, error) {
	return s.Current().ListPullRequests(ctx, link, since)
}

func (s *Swap) ListPRReviews(ctx context.Context, link registry.GitHubLink, prNumber int) ([]GitHubPRReview, error) {
	return s.Current().ListPRReviews(ctx, link, prNumber)
}

func (s *Swap) ListPRReviewComments(ctx context.Context, link registry.GitHubLink, prNumber int) ([]GitHubPRReviewComment, error) {
	return s.Current().ListPRReviewComments(ctx, link, prNumber)
}

func (s *Swap) CreatePRComment(ctx context.Context, link registry.GitHubLink, prNumber int, body string, actingToken string) (GitHubIssueComment, error) {
	return s.Current().CreatePRComment(ctx, link, prNumber, body, actingToken)
}

func (s *Swap) CreatePRReviewCommentReply(ctx context.Context, link registry.GitHubLink, prNumber int, inReplyToID int64, body string, actingToken string) (GitHubPRReviewComment, error) {
	return s.Current().CreatePRReviewCommentReply(ctx, link, prNumber, inReplyToID, body, actingToken)
}

func (s *Swap) CreatePRReviewComment(ctx context.Context, link registry.GitHubLink, prNumber int, body string, commitID string, path string, line int, side string, actingToken string) (GitHubPRReviewComment, error) {
	return s.Current().CreatePRReviewComment(ctx, link, prNumber, body, commitID, path, line, side, actingToken)
}

func (s *Swap) CreatePRReview(ctx context.Context, link registry.GitHubLink, prNumber int, in PRReviewInput, actingToken string) (GitHubPRReview, error) {
	return s.Current().CreatePRReview(ctx, link, prNumber, in, actingToken)
}

func (s *Swap) MergePR(ctx context.Context, link registry.GitHubLink, prNumber int, headSHA, mergeMethod, commitTitle, commitMessage, actingToken string) (string, error) {
	return s.Current().MergePR(ctx, link, prNumber, headSHA, mergeMethod, commitTitle, commitMessage, actingToken)
}

func (s *Swap) ClosePR(ctx context.Context, link registry.GitHubLink, prNumber int, actingToken string) (GitHubPullRequest, error) {
	return s.Current().ClosePR(ctx, link, prNumber, actingToken)
}

func (s *Swap) RepoStats(ctx context.Context, link registry.GitHubLink) (RepoStats, error) {
	return s.Current().RepoStats(ctx, link)
}

func (s *Swap) BranchProtection(ctx context.Context, link registry.GitHubLink, branch string) (BranchProtection, error) {
	return s.Current().BranchProtection(ctx, link, branch)
}

func (s *Swap) PeekBranchProtection(link registry.GitHubLink, branch string) (BranchProtection, bool) {
	return s.Current().PeekBranchProtection(link, branch)
}

func (s *Swap) ForgetBranchProtection(installationID int64, owner string, repo string) {
	s.Current().ForgetBranchProtection(installationID, owner, repo)
}

func (s *Swap) ForgetInstallation(installationID int64) {
	s.Current().ForgetInstallation(installationID)
}

func (s *Swap) RateLimitSnapshot(installationID int64) RateLimit {
	return s.Current().RateLimitSnapshot(installationID)
}

// ActionsSuiteFromFork asks the current provider; one that can't tell
// answers fork, known, since asking again won't change that.
func (s *Swap) ActionsSuiteFromFork(ctx context.Context, link registry.GitHubLink, sha string, suiteID int64) (fork, known bool) {
	ap, ok := s.Current().(ActionsProvenance)
	if !ok {
		return true, true
	}
	return ap.ActionsSuiteFromFork(ctx, link, sha, suiteID)
}

// Current is the provider behind p: what a Swap holds now, else p. A
// caller asking whether the provider has an optional method
// (ActionsRunner and the rest) asks Current's, since a Swap has only
// Provider's.
func Current(p Provider) Provider {
	if s, ok := p.(*Swap); ok {
		return s.Current()
	}
	return p
}
