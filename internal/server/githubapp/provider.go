// Package githubapp owns GitHub App repository access for import and mirroring.
package githubapp

import (
	"bytes"
	"cmp"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/repos/mirrorgit"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

var (
	ErrDisabled                  = errors.New("github app disabled")
	ErrInstallationRequired      = errors.New("github app installation required")
	ErrRepoNotFound              = errors.New("github repo not found")
	ErrRepoAlreadyExists         = errors.New("github repo already exists")
	ErrUserAuthorizationRequired = errors.New("github app user authorization required")
	// ErrNotOrgMember means GitHub reports the user is not an active member
	// of the org: not affiliated at all, an outside collaborator, or an
	// invitation still pending.
	ErrNotOrgMember = errors.New("not an active member of the github org")
	// ErrOrgMembershipUnverifiable means GitHub refused to say (403): the
	// app lacks the Members organization permission, or the org blocks it.
	ErrOrgMembershipUnverifiable = errors.New("github org membership cannot be verified")
	// ErrNoUserAccount means the provider has no GitHub account behind a
	// user token: local mode's fake GitHub, whose one token every user
	// shares. Nothing is recorded for it.
	ErrNoUserAccount = errors.New("no github account behind the token")
)

var findRepoRetryDelay = 350 * time.Millisecond

type RepoInfo struct {
	Owner          string
	Name           string
	RepoID         int64
	InstallationID int64
	DefaultBranch  string
	CloneURL       string
	Visibility     registry.Visibility
	// SizeKB is the repository's size in kibibytes as GitHub's repo API
	// reports it (its "size" field), used to refuse an obviously oversized
	// GitHub import before a byte is cloned (#197). 0 means unknown/unset:
	// the local/dev provider that isn't backed by the real GitHub API leaves
	// it 0, and GitHub itself rounds a sub-KiB repo down to 0.
	SizeKB int64
	// OwnerAvatarURL and OwnerID are the owning account's GitHub avatar and
	// id, recorded on an org GitStack creates for it; empty when unknown.
	OwnerAvatarURL string
	OwnerID        int64
}

type UserToken struct {
	AccessToken           string
	AccessTokenExpiresAt  time.Time
	RefreshToken          string
	RefreshTokenExpiresAt time.Time
}

type UserInstallation struct {
	ID      int64
	Account string // login of the account the app is installed on
	// AccountType is GitHub's account type for Account: "Organization" or
	// "User".
	AccountType string
	// RepositorySelection is "all" when the installation covers every
	// repository of the account, "selected" when its owner picked some.
	RepositorySelection string
	// AvatarURL and AccountID are the account's GitHub avatar and id; empty
	// when GitHub gave none.
	AvatarURL string
	AccountID int64
}

// UserOrg is an org GitHub reports the user is an active member of.
type UserOrg struct {
	Login     string
	ID        int64
	AvatarURL string
}

// UserAccount is the GitHub account a user-to-server token belongs to.
type UserAccount struct {
	ID        int64
	Login     string
	AvatarURL string
	// Email is the account's public email, "" when it shows none.
	Email string
}

// UserEmail is one entry of GitHub's list of a user's emails
// (GET /user/emails).
type UserEmail struct {
	Email    string
	Primary  bool
	Verified bool
}

// AccountTypeOrganization is UserInstallation.AccountType for an org.
const AccountTypeOrganization = "Organization"

type CreateRepoRequest struct {
	Owner         string
	Name          string
	Visibility    registry.Visibility
	DefaultBranch string
}

// GitHubIssue is the subset of a GitHub issue we mirror.
type GitHubIssue struct {
	Number          int
	ID              int64
	Title           string
	Body            string
	State           string
	StateReason     string // "completed" | "not_planned" | "reopened" | ""
	AuthorLogin     string
	AuthorAvatarURL string
	Labels          []GitHubLabel
	CommentsCount   int
	HTMLURL         string
	CreatedAt       string
	UpdatedAt       string
	ClosedAt        string
	IsPullRequest   bool
}

// GitHubLabel is a label on a GitHub issue: its name and its color, six hex
// digits with no "#" ("d73a4a").
type GitHubLabel struct {
	Name  string
	Color string
}

type GitHubIssueComment struct {
	ID              int64
	IssueNumber     int
	Body            string
	AuthorLogin     string
	AuthorAvatarURL string
	HTMLURL         string
	CreatedAt       string
	UpdatedAt       string
}

type GitHubCheck struct {
	ID          int64
	CommitSHA   string
	Kind        string
	CheckName   string
	Status      string
	Conclusion  string
	DetailsURL  string
	StartedAt   string
	CompletedAt string
	UpdatedAt   string
	// FromFork: a check run that ran a fork's code: for GitHub Actions, its
	// workflow run's head repository is not the repo
	// (ActionsProvenance); for another app, its check suite is on no
	// branch of the repo (CheckSuiteRef.FromFork). Never set on a commit
	// status.
	FromFork bool
}

// CheckSuiteRef is what GitHub says of the check suite a check run ran
// in, as a check_run delivery and the check suites list carry it: a head
// branch name, and the pull requests whose head that branch is. It decides
// provenance only for apps other than GitHub Actions: a fork's pull
// request workflow runs in an Actions suite that carries the fork's branch
// name and no pull requests, which reads like a push to the repo, so an
// Actions run's provenance comes from its workflow run instead
// (ActionsProvenance).
type CheckSuiteRef struct {
	ID int64 `json:"id"`
	// HeadBranch is the branch name the suite's commit was pushed to: the
	// fork's branch name for a fork's Actions suite, which can equal any of
	// the repo's. Null when GitHub names none.
	HeadBranch   *string `json:"head_branch"`
	PullRequests []struct {
		Head struct {
			Repo struct {
				ID int64 `json:"id"`
			} `json:"repo"`
		} `json:"head"`
	} `json:"pull_requests"`
}

// FromFork reports whether a suite of an app other than GitHub Actions ran
// on no branch of the repo whose GitHub id is repoID: it has no head
// branch, or a pull request it names has its head in another repo. Its
// check runs then never answer for a required check. It reads a fork's
// GitHub Actions suite as the repo's own; ActionsProvenance decides those.
// repoID 0 skips the pull request comparison.
func (s CheckSuiteRef) FromFork(repoID int64) bool {
	if s.HeadBranch == nil || *s.HeadBranch == "" {
		return true
	}
	for _, pr := range s.PullRequests {
		if repoID != 0 && pr.Head.Repo.ID != repoID {
			return true
		}
	}
	return false
}

// GitHubPullRequest is the subset of a GitHub PR we mirror.
type GitHubPullRequest struct {
	Number              int
	ID                  int64
	Title               string
	Body                string
	State               string
	Merged              bool
	Draft               bool
	AuthorLogin         string
	AuthorID            int64 // the author's GitHub user id
	AuthorAvatarURL     string
	Labels              []string
	HeadRef             string
	HeadSHA             string
	HeadRepoFullName    string
	BaseRef             string
	BaseSHA             string
	CommentsCount       int
	ReviewCommentsCount int
	HTMLURL             string
	CreatedAt           string
	UpdatedAt           string
	ClosedAt            string
	MergedAt            string
	// RequestedReviewers are the users asked to review the PR who have
	// not reviewed it yet. Team requests are not carried.
	RequestedReviewers []GitHubUserRef
}

// GitHubUserRef names a GitHub user: ID is GitHub's stable user id, Login
// the user's login when the response was read.
type GitHubUserRef struct {
	ID    int64
	Login string
}

// GitHubPRReview is a formal PR review.
type GitHubPRReview struct {
	ID              int64
	PRNumber        int
	State           string
	Body            string
	AuthorLogin     string
	AuthorID        int64
	AuthorAvatarURL string
	CommitSHA       string
	HTMLURL         string
	SubmittedAt     string
}

// GitHubPRReviewComment is an inline review comment on a PR diff.
type GitHubPRReviewComment struct {
	ID              int64
	PRNumber        int
	ReviewID        int64
	InReplyToID     int64
	Body            string
	AuthorLogin     string
	AuthorAvatarURL string
	Path            string
	Line            int
	Side            string
	CommitSHA       string
	DiffHunk        string
	HTMLURL         string
	CreatedAt       string
	UpdatedAt       string
}

// RateLimit is a point-in-time reading of the GitHub REST rate-limit budget,
// parsed from the X-RateLimit-* response headers on the most recent response.
// Seen is false until any response has been observed, so a caller can tell
// "budget unknown" apart from "budget exhausted" (Remaining 0). Reset is the
// wall-clock time the primary bucket refills.
type RateLimit struct {
	Remaining int
	Limit     int
	Reset     time.Time
	Seen      bool
}

type Provider interface {
	InstallURL(state string) (string, error)
	UserAuthURL(state string) (string, error)
	VerifyInstallation(ctx context.Context, installationID int64) error
	ExchangeUserCode(ctx context.Context, code string) (UserToken, error)
	RefreshUserToken(ctx context.Context, refreshToken string) (UserToken, error)
	ListUserInstallations(ctx context.Context, userAccessToken string) ([]UserInstallation, error)
	// OwnerInstallation is the app's installation on the GitHub account
	// owner, among those userAccessToken's user can see.
	// ErrInstallationRequired when none of them is on owner.
	OwnerInstallation(ctx context.Context, userAccessToken, owner string) (UserInstallation, error)
	// AuthenticatedUser asks GitHub which account userAccessToken belongs
	// to (GET /user). ErrUserAuthorizationRequired when GitHub refuses the
	// token; ErrNoUserAccount in local mode.
	AuthenticatedUser(ctx context.Context, userAccessToken string) (UserAccount, error)
	// UserEmails lists the emails of the account userAccessToken belongs
	// to (GET /user/emails), private ones included. GitHub answers it only
	// when the app has the Email addresses account permission.
	// ErrUserAuthorizationRequired when GitHub refuses the token;
	// ErrNoUserAccount in local mode.
	UserEmails(ctx context.Context, userAccessToken string) ([]UserEmail, error)
	// ConfirmOrgMembership asks GitHub, with the user's own token, whether
	// that user is an active member of org, and in what role. A nil error
	// means confirmed; ErrNotOrgMember means GitHub says no; any other error
	// means the answer is unknown and the caller must treat it as no.
	ConfirmOrgMembership(ctx context.Context, userAccessToken, org string) (OrgMembership, error)
	// OrgInstallation reads one of the app's installations with the app
	// JWT: the account it is on and whether it is suspended
	// (org_roster.go). ErrInstallationRequired when the app no longer has
	// it.
	OrgInstallation(ctx context.Context, installationID int64) (OrgInstallation, error)
	// OrgRoster reads the org login's admin, all-member and public-member
	// lists with the installation's own token, every page of each. An
	// error means the roster is unknown, a list cut short included
	// (org_roster.go).
	OrgRoster(ctx context.Context, installationID int64, login string) (OrgRoster, error)
	// UserRepo reads owner/name with the user's own token: whether they can
	// see it and what they may do in it (user_access.go). ErrRepoNotFound
	// covers "no such repository", "the user cannot see it" and "the app is
	// not installed on it" alike.
	UserRepo(ctx context.Context, userAccessToken, owner, name string) (UserRepo, error)
	// ListUserOrgs lists the orgs GitHub reports the user is an active
	// member of, with the user's own token. It is a hint for orgs the app is
	// not installed on yet, never proof of membership: what GitHub shows
	// depends on the app's permissions.
	ListUserOrgs(ctx context.Context, userAccessToken string) ([]UserOrg, error)
	// ListInstallationRepos lists the repositories of the installation the
	// user can see, with the user's own token, each with the user's
	// permissions in it (installation_repos.go).
	ListInstallationRepos(ctx context.Context, userAccessToken string, installationID int64) ([]InstallationRepo, error)
	CreateRepo(ctx context.Context, accessToken string, req CreateRepoRequest) (RepoInfo, error)
	FindRepo(ctx context.Context, installationIDs []int64, owner, name string) (RepoInfo, error)
	RemoteURL(ctx context.Context, link registry.GitHubLink) (string, error)
	ListIssues(ctx context.Context, link registry.GitHubLink, since string) ([]GitHubIssue, error)
	ListChecksForRef(ctx context.Context, link registry.GitHubLink, ref string) ([]GitHubCheck, error)
	ListStatusesForRef(ctx context.Context, link registry.GitHubLink, ref string) ([]GitHubCheck, error)
	CreateIssueComment(ctx context.Context, link registry.GitHubLink, issueNumber int, body string, actingToken string) (GitHubIssueComment, error)
	SetIssueState(ctx context.Context, link registry.GitHubLink, issueNumber int, state, reason string, actingToken string) (GitHubIssue, error)
	// CreateIssue files an issue on the linked repository with its title,
	// body and labels.
	CreateIssue(ctx context.Context, link registry.GitHubLink, title, body string, labels []string, actingToken string) (GitHubIssue, error)
	ListPullRequests(ctx context.Context, link registry.GitHubLink, since string) ([]GitHubPullRequest, error)
	ListPRReviews(ctx context.Context, link registry.GitHubLink, prNumber int) ([]GitHubPRReview, error)
	ListPRReviewComments(ctx context.Context, link registry.GitHubLink, prNumber int) ([]GitHubPRReviewComment, error)
	CreatePRComment(ctx context.Context, link registry.GitHubLink, prNumber int, body string, actingToken string) (GitHubIssueComment, error)
	CreatePRReviewCommentReply(ctx context.Context, link registry.GitHubLink, prNumber int, inReplyToID int64, body string, actingToken string) (GitHubPRReviewComment, error)
	CreatePRReviewComment(ctx context.Context, link registry.GitHubLink, prNumber int, body, commitID, path string, line int, side string, actingToken string) (GitHubPRReviewComment, error)
	// CreatePRReview approves or requests changes on a pull request as the
	// user actingToken belongs to, never as the app (pr_review.go).
	CreatePRReview(ctx context.Context, link registry.GitHubLink, prNumber int, in PRReviewInput, actingToken string) (GitHubPRReview, error)
	// MergePR merges a pull request only while its head is still headSHA
	// (GitHub's "sha"): one that moved is refused with ErrPRHeadMoved.
	MergePR(ctx context.Context, link registry.GitHubLink, prNumber int, headSHA, mergeMethod, commitTitle, commitMessage, actingToken string) (string, error)
	ClosePR(ctx context.Context, link registry.GitHubLink, prNumber int, actingToken string) (GitHubPullRequest, error)
	// RepoStats reads the linked repository's star count and visibility
	// (stats.go).
	RepoStats(ctx context.Context, link registry.GitHubLink) (RepoStats, error)

	// BranchProtection reads what GitHub enforces on branch of the linked
	// repo (rulesets and classic branch protection), cached for
	// ProtectionTTL. PeekBranchProtection returns the cached reading without
	// calling GitHub. ForgetBranchProtection drops cached readings for a repo
	// (or, with owner "", a whole installation) when its rules change. See
	// protection.go.
	BranchProtection(ctx context.Context, link registry.GitHubLink, branch string) (BranchProtection, error)
	PeekBranchProtection(link registry.GitHubLink, branch string) (BranchProtection, bool)
	ForgetBranchProtection(installationID int64, owner, repo string)

	// ForgetInstallation drops any cached installation access token for the
	// given installation, forcing the next call to mint a fresh one. Called
	// when GitHub reports an installation change (e.g. newly-accepted
	// permissions) so a permission grant takes effect without a server restart.
	ForgetInstallation(installationID int64)

	// RateLimitSnapshot returns the most recent GitHub REST rate-limit reading
	// observed on a response, for proactive backoff. The zero value (Seen
	// false) means no response has been seen yet. installationID selects one
	// GitHub App installation bucket; 0 returns the lowest live installation
	// budget for operator telemetry.
	RateLimitSnapshot(installationID int64) RateLimit
}

func NewProvider(cfg config.GitHubAppConfig) (Provider, error) {
	switch cfg.Mode {
	case "":
		return disabledProvider{}, nil
	case "local":
		if cfg.LocalRepoRoot == "" {
			return nil, fmt.Errorf("GITSTACK_GH_APP_LOCAL_REPO_ROOT is required when GITSTACK_GH_APP_MODE=local")
		}
		return &localProvider{root: cfg.LocalRepoRoot, setupURL: cfg.SetupURL, userCallbackURL: cfg.UserCallbackURL}, nil
	case "github":
		return newGitHubProvider(cfg)
	default:
		return nil, fmt.Errorf("GITSTACK_GH_APP_MODE must be github or local")
	}
}

type disabledProvider struct{}

func (disabledProvider) InstallURL(string) (string, error)               { return "", ErrDisabled }
func (disabledProvider) UserAuthURL(string) (string, error)              { return "", ErrDisabled }
func (disabledProvider) VerifyInstallation(context.Context, int64) error { return ErrDisabled }
func (disabledProvider) ExchangeUserCode(context.Context, string) (UserToken, error) {
	return UserToken{}, ErrDisabled
}
func (disabledProvider) RefreshUserToken(context.Context, string) (UserToken, error) {
	return UserToken{}, ErrDisabled
}
func (disabledProvider) ListUserInstallations(context.Context, string) ([]UserInstallation, error) {
	return nil, ErrDisabled
}
func (disabledProvider) OwnerInstallation(context.Context, string, string) (UserInstallation, error) {
	return UserInstallation{}, ErrDisabled
}
func (disabledProvider) AuthenticatedUser(context.Context, string) (UserAccount, error) {
	return UserAccount{}, ErrDisabled
}
func (disabledProvider) UserEmails(context.Context, string) ([]UserEmail, error) {
	return nil, ErrDisabled
}
func (disabledProvider) ConfirmOrgMembership(context.Context, string, string) (OrgMembership, error) {
	return OrgMembership{}, ErrDisabled
}
func (disabledProvider) CreateRepo(context.Context, string, CreateRepoRequest) (RepoInfo, error) {
	return RepoInfo{}, ErrDisabled
}
func (disabledProvider) FindRepo(context.Context, []int64, string, string) (RepoInfo, error) {
	return RepoInfo{}, ErrDisabled
}
func (disabledProvider) RemoteURL(context.Context, registry.GitHubLink) (string, error) {
	return "", ErrDisabled
}
func (disabledProvider) ForgetInstallation(int64) {}
func (disabledProvider) BranchProtection(context.Context, registry.GitHubLink, string) (BranchProtection, error) {
	return BranchProtection{}, ErrDisabled
}
func (disabledProvider) PeekBranchProtection(registry.GitHubLink, string) (BranchProtection, bool) {
	return BranchProtection{}, false
}
func (disabledProvider) ForgetBranchProtection(int64, string, string) {}

func (disabledProvider) RateLimitSnapshot(int64) RateLimit { return RateLimit{} }
func (disabledProvider) RepoStats(context.Context, registry.GitHubLink) (RepoStats, error) {
	return RepoStats{}, ErrDisabled
}
func (disabledProvider) ListIssues(context.Context, registry.GitHubLink, string) ([]GitHubIssue, error) {
	return nil, ErrDisabled
}
func (disabledProvider) ListChecksForRef(context.Context, registry.GitHubLink, string) ([]GitHubCheck, error) {
	return nil, ErrDisabled
}
func (disabledProvider) ListStatusesForRef(context.Context, registry.GitHubLink, string) ([]GitHubCheck, error) {
	return nil, ErrDisabled
}
func (disabledProvider) CreateIssueComment(context.Context, registry.GitHubLink, int, string, string) (GitHubIssueComment, error) {
	return GitHubIssueComment{}, ErrDisabled
}
func (disabledProvider) SetIssueState(context.Context, registry.GitHubLink, int, string, string, string) (GitHubIssue, error) {
	return GitHubIssue{}, ErrDisabled
}
func (disabledProvider) CreateIssue(context.Context, registry.GitHubLink, string, string, []string, string) (GitHubIssue, error) {
	return GitHubIssue{}, ErrDisabled
}
func (disabledProvider) ListPullRequests(context.Context, registry.GitHubLink, string) ([]GitHubPullRequest, error) {
	return nil, ErrDisabled
}
func (disabledProvider) ListPRReviews(context.Context, registry.GitHubLink, int) ([]GitHubPRReview, error) {
	return nil, ErrDisabled
}
func (disabledProvider) ListPRReviewComments(context.Context, registry.GitHubLink, int) ([]GitHubPRReviewComment, error) {
	return nil, ErrDisabled
}
func (disabledProvider) CreatePRComment(context.Context, registry.GitHubLink, int, string, string) (GitHubIssueComment, error) {
	return GitHubIssueComment{}, ErrDisabled
}
func (disabledProvider) CreatePRReviewCommentReply(context.Context, registry.GitHubLink, int, int64, string, string) (GitHubPRReviewComment, error) {
	return GitHubPRReviewComment{}, ErrDisabled
}
func (disabledProvider) CreatePRReviewComment(context.Context, registry.GitHubLink, int, string, string, string, int, string, string) (GitHubPRReviewComment, error) {
	return GitHubPRReviewComment{}, ErrDisabled
}
func (disabledProvider) MergePR(context.Context, registry.GitHubLink, int, string, string, string, string, string) (string, error) {
	return "", ErrDisabled
}
func (disabledProvider) ClosePR(context.Context, registry.GitHubLink, int, string) (GitHubPullRequest, error) {
	return GitHubPullRequest{}, ErrDisabled
}

type localProvider struct {
	root            string
	setupURL        string
	userCallbackURL string
}

func (p *localProvider) InstallURL(state string) (string, error) {
	u := p.setupURL
	if u == "" {
		u = "/github/install/callback"
	}
	return appendQuery(u, map[string]string{
		"installation_id": "1",
		"state":           state,
	})
}

func (p *localProvider) UserAuthURL(state string) (string, error) {
	u := p.userCallbackURL
	if u == "" {
		u = "/github/app/user/callback"
	}
	return appendQuery(u, map[string]string{
		"code":  "local",
		"state": state,
	})
}

func appendQuery(raw string, params map[string]string) (string, error) {
	sep := "?"
	if strings.Contains(raw, "?") {
		sep = "&"
	}
	var pairs []string
	for k, v := range params {
		pairs = append(pairs, url.QueryEscape(k)+"="+url.QueryEscape(v))
	}
	sort.Strings(pairs)
	return raw + sep + strings.Join(pairs, "&"), nil
}

func (p *localProvider) VerifyInstallation(_ context.Context, installationID int64) error {
	if installationID <= 0 {
		return ErrInstallationRequired
	}
	return nil
}

func (p *localProvider) ExchangeUserCode(_ context.Context, code string) (UserToken, error) {
	if code == "" {
		return UserToken{}, ErrUserAuthorizationRequired
	}
	return UserToken{AccessToken: "local", AccessTokenExpiresAt: time.Now().Add(24 * time.Hour)}, nil
}

func (p *localProvider) RefreshUserToken(_ context.Context, refreshToken string) (UserToken, error) {
	if refreshToken == "" {
		return UserToken{}, ErrUserAuthorizationRequired
	}
	return UserToken{AccessToken: "local", AccessTokenExpiresAt: time.Now().Add(24 * time.Hour)}, nil
}

func (p *localProvider) ListUserInstallations(_ context.Context, userAccessToken string) ([]UserInstallation, error) {
	if userAccessToken == "" {
		return nil, ErrUserAuthorizationRequired
	}
	return []UserInstallation{{ID: 1, Account: "local", AccountType: AccountTypeOrganization, RepositorySelection: RepositorySelectionAll}}, nil
}

// OwnerInstallation finds the app installed on every account: local mode's
// fake GitHub has its one installation everywhere.
func (p *localProvider) OwnerInstallation(_ context.Context, userAccessToken, owner string) (UserInstallation, error) {
	if userAccessToken == "" {
		return UserInstallation{}, ErrUserAuthorizationRequired
	}
	if owner == "" {
		return UserInstallation{}, ErrInstallationRequired
	}
	return UserInstallation{ID: 1, Account: owner, AccountType: AccountTypeOrganization, RepositorySelection: RepositorySelectionAll}, nil
}

// AuthenticatedUser has no account to report: local mode's fake GitHub
// hands every user the same token, so it names no one.
func (p *localProvider) AuthenticatedUser(_ context.Context, userAccessToken string) (UserAccount, error) {
	if userAccessToken == "" {
		return UserAccount{}, ErrUserAuthorizationRequired
	}
	return UserAccount{}, ErrNoUserAccount
}

// UserEmails has no account to list for, as AuthenticatedUser.
func (p *localProvider) UserEmails(_ context.Context, userAccessToken string) ([]UserEmail, error) {
	if userAccessToken == "" {
		return nil, ErrUserAuthorizationRequired
	}
	return nil, ErrNoUserAccount
}

// ConfirmOrgMembership confirms every org, as an admin: local mode's fake
// GitHub has no org rosters, and the dev sandbox treats its one installation
// as an org every user belongs to. An .org-role file beside the org's repos
// makes everyone a plain member or a non-member instead (user_access.go).
func (p *localProvider) ConfirmOrgMembership(_ context.Context, userAccessToken, org string) (OrgMembership, error) {
	if userAccessToken == "" {
		return OrgMembership{}, ErrUserAuthorizationRequired
	}
	if !ValidOwner(org) {
		return OrgMembership{}, ErrNotOrgMember
	}
	role := p.localOrgRole(org)
	if role == "" {
		return OrgMembership{}, ErrNotOrgMember
	}
	return OrgMembership{Role: role, OrgID: p.localOwnerID(org)}, nil
}

func (p *localProvider) CreateRepo(ctx context.Context, _ string, req CreateRepoRequest) (RepoInfo, error) {
	if req.Owner == "" || req.Name == "" {
		return RepoInfo{}, fmt.Errorf("github owner and repo are required")
	}
	path, err := p.repoPath(req.Owner, req.Name)
	if err != nil {
		return RepoInfo{}, err
	}
	if _, err := os.Stat(path); err == nil {
		return RepoInfo{}, ErrRepoAlreadyExists
	} else if err != nil && !os.IsNotExist(err) {
		return RepoInfo{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return RepoInfo{}, err
	}
	def := req.DefaultBranch
	if def == "" {
		def = "main"
	}
	if err := mirrorgit.InitLocalRemote(ctx, path, def); err != nil {
		return RepoInfo{}, err
	}
	visibility := req.Visibility
	if visibility == "" {
		visibility = registry.VisibilityPrivate
	}
	return RepoInfo{
		Owner: req.Owner, Name: req.Name, RepoID: localRepoID(req.Owner, req.Name),
		InstallationID: 1, DefaultBranch: def, CloneURL: path,
		Visibility: visibility,
	}, nil
}

func (p *localProvider) FindRepo(ctx context.Context, installationIDs []int64, owner, name string) (RepoInfo, error) {
	if len(installationIDs) == 0 {
		installationIDs = []int64{1}
	}
	installationID := installationIDs[0]
	if installationID <= 0 {
		return RepoInfo{}, ErrInstallationRequired
	}
	path, err := p.repoPath(owner, name)
	if err != nil {
		return RepoInfo{}, err
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return RepoInfo{}, ErrRepoNotFound
		}
		return RepoInfo{}, err
	}
	branch := mirrorgit.LocalRemoteDefaultBranch(ctx, path)
	return RepoInfo{
		Owner: owner, Name: name, RepoID: localRepoID(owner, name),
		InstallationID: installationID, DefaultBranch: branch, CloneURL: path,
		Visibility: registry.VisibilityPrivate, SizeKB: dirSizeKB(path),
		OwnerID: p.localOwnerID(owner),
	}, nil
}

// dirSizeKB sums regular-file sizes under path and rounds up to whole
// kibibytes, the same unit GitHub's repo API reports. Best-effort: unreadable
// entries are skipped rather than failing, matching httpapi's repoDiskBytes
// (this local-mode provider stands in for the real GitHub API in dev and
// tests, so its FindRepo should report a size on the same terms).
func dirSizeKB(path string) int64 {
	var total int64
	_ = fs.WalkDir(os.DirFS(path), ".", func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return (total + 1023) / 1024
}

func (p *localProvider) RemoteURL(_ context.Context, link registry.GitHubLink) (string, error) {
	if !link.Configured() {
		return "", ErrInstallationRequired
	}
	return p.repoPath(link.Owner, link.Repo)
}

func (*localProvider) ForgetInstallation(int64) {}

func (*localProvider) RateLimitSnapshot(int64) RateLimit { return RateLimit{} }

// RepoStats reports a local repo as private with no stars: there is no
// GitHub to count them.
func (*localProvider) RepoStats(context.Context, registry.GitHubLink) (RepoStats, error) {
	return RepoStats{}, nil
}

func (p *localProvider) ListIssues(context.Context, registry.GitHubLink, string) ([]GitHubIssue, error) {
	return nil, nil
}
func (p *localProvider) ListChecksForRef(context.Context, registry.GitHubLink, string) ([]GitHubCheck, error) {
	return nil, nil
}

// Local mirrors are plain directories with nothing protecting them.
func (p *localProvider) BranchProtection(_ context.Context, _ registry.GitHubLink, branch string) (BranchProtection, error) {
	return BranchProtection{Branch: branch, CheckedAt: time.Now()}, nil
}
func (p *localProvider) PeekBranchProtection(registry.GitHubLink, string) (BranchProtection, bool) {
	return BranchProtection{}, false
}
func (*localProvider) ForgetBranchProtection(int64, string, string) {}
func (p *localProvider) ListStatusesForRef(context.Context, registry.GitHubLink, string) ([]GitHubCheck, error) {
	return nil, nil
}

// The local provider keeps a stand-in for GitHub's issue writes beside
// each local repo, in <owner>/<repo>.issues/: while an "unavailable" file
// is there, every comment and state change fails as a GitHub outage does,
// so the sandbox can show a close waiting and trying again.

func (p *localProvider) issuesUnavailable(link registry.GitHubLink) error {
	if _, err := os.Stat(filepath.Join(p.root, link.Owner, link.Repo+".issues", "unavailable")); err == nil {
		return fmt.Errorf("status 503: the local stand-in's issues are unavailable")
	}
	return nil
}

func (p *localProvider) CreateIssueComment(_ context.Context, link registry.GitHubLink, issueNumber int, body string, _ string) (GitHubIssueComment, error) {
	if err := p.issuesUnavailable(link); err != nil {
		return GitHubIssueComment{}, err
	}
	return GitHubIssueComment{ID: localRepoID("comment", strconv.Itoa(issueNumber)+"\n"+body), IssueNumber: issueNumber, Body: body, AuthorLogin: "gitstack[bot]"}, nil
}
func (p *localProvider) SetIssueState(_ context.Context, link registry.GitHubLink, issueNumber int, state, reason string, _ string) (GitHubIssue, error) {
	if err := p.issuesUnavailable(link); err != nil {
		return GitHubIssue{}, err
	}
	return GitHubIssue{Number: issueNumber, State: state, StateReason: reason}, nil
}

// CreateIssue files an issue on the local stand-in: it numbers issues per
// repo in <owner>/<repo>.issues/next, after the highest number the stand-in
// handed out, and keeps nothing else (the projection holds the issue).
func (p *localProvider) CreateIssue(_ context.Context, link registry.GitHubLink, title, body string, labels []string, _ string) (GitHubIssue, error) {
	if err := p.issuesUnavailable(link); err != nil {
		return GitHubIssue{}, err
	}
	dir := filepath.Join(p.root, link.Owner, link.Repo+".issues")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return GitHubIssue{}, err
	}
	next := filepath.Join(dir, "next")
	n := 1
	if b, err := os.ReadFile(next); err == nil {
		if v, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && v > 0 {
			n = v
		}
	}
	if err := os.WriteFile(next, []byte(strconv.Itoa(n+1)), 0o644); err != nil {
		return GitHubIssue{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	out := GitHubIssue{Number: n, ID: localRepoID("issue", link.Owner+"/"+link.Repo+"#"+strconv.Itoa(n)), Title: title, Body: body,
		State: "open", AuthorLogin: "gitstack[bot]", CreatedAt: now, UpdatedAt: now,
		HTMLURL: "https://github.com/" + link.Owner + "/" + link.Repo + "/issues/" + strconv.Itoa(n)}
	for _, l := range labels {
		out.Labels = append(out.Labels, GitHubLabel{Name: l})
	}
	return out, nil
}
func (p *localProvider) ListPullRequests(context.Context, registry.GitHubLink, string) ([]GitHubPullRequest, error) {
	return nil, nil
}
func (p *localProvider) ListPRReviews(context.Context, registry.GitHubLink, int) ([]GitHubPRReview, error) {
	return nil, nil
}
func (p *localProvider) ListPRReviewComments(context.Context, registry.GitHubLink, int) ([]GitHubPRReviewComment, error) {
	return nil, nil
}
func (p *localProvider) CreatePRComment(_ context.Context, _ registry.GitHubLink, prNumber int, body string, _ string) (GitHubIssueComment, error) {
	return GitHubIssueComment{ID: localRepoID("pr-comment", body), IssueNumber: prNumber, Body: body, AuthorLogin: "gitstack[bot]"}, nil
}
func (p *localProvider) CreatePRReviewCommentReply(_ context.Context, _ registry.GitHubLink, prNumber int, inReplyToID int64, body string, _ string) (GitHubPRReviewComment, error) {
	return GitHubPRReviewComment{ID: localRepoID("pr-review-reply", body), PRNumber: prNumber, InReplyToID: inReplyToID, Body: body, AuthorLogin: "gitstack[bot]"}, nil
}
func (p *localProvider) CreatePRReviewComment(_ context.Context, _ registry.GitHubLink, prNumber int, body, commitID, path string, line int, side string, _ string) (GitHubPRReviewComment, error) {
	return GitHubPRReviewComment{ID: localRepoID("pr-review-comment", body), PRNumber: prNumber, Body: body, AuthorLogin: "gitstack[bot]", Path: path, Line: line, Side: side, CommitSHA: commitID}, nil
}
func (p *localProvider) MergePR(_ context.Context, _ registry.GitHubLink, prNumber int, _, _, _, _, _ string) (string, error) {
	return fmt.Sprintf("%040x", localRepoID("pr-merge", strconv.Itoa(prNumber))), nil
}
func (p *localProvider) ClosePR(_ context.Context, _ registry.GitHubLink, prNumber int, _ string) (GitHubPullRequest, error) {
	return GitHubPullRequest{Number: prNumber, State: "closed"}, nil
}

func localRepoID(owner, name string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(owner + "/" + name))
	return int64(h.Sum64() & 0x7fffffffffffffff)
}

type gitHubProvider struct {
	cfg   config.GitHubAppConfig
	key   *rsa.PrivateKey
	httpc *http.Client

	mu     sync.Mutex
	tokens map[string]cachedToken

	// rlMu guards the per-installation rate-limit buckets and the app-wide
	// secondary(429) cooldown observed by do(). Kept separate from mu (which
	// guards the token cache) so recording a snapshot on every response never
	// contends with token minting.
	rlMu               sync.Mutex
	rateLimits         map[int64]RateLimit
	secondaryRateLimit RateLimit

	// protection caches BranchProtection readings (protection.go).
	protection protectionCache

	// actionsFork caches ActionsSuiteFromFork by check suite id, under mu.
	actionsFork map[int64]bool
}

type cachedToken struct {
	token     string
	expiresAt time.Time
	// permissions are the token's grants as GitHub listed them when it was
	// minted ("actions": "write", ...); nil when it listed none.
	permissions map[string]string
	// mintedAt is when GitHub minted it: a permission an owner just granted
	// shows only on a token minted after.
	mintedAt time.Time
}

func newGitHubProvider(cfg config.GitHubAppConfig) (Provider, error) {
	if cfg.AppID == 0 {
		return nil, fmt.Errorf("GITSTACK_GH_APP_ID is required when GITSTACK_GH_APP_MODE=github")
	}
	if cfg.Slug == "" {
		return nil, fmt.Errorf("GITSTACK_GH_APP_SLUG is required when GITSTACK_GH_APP_MODE=github")
	}
	keyPEM := cfg.PrivateKey
	if keyPEM == "" && cfg.PrivateKeyFile != "" {
		body, err := os.ReadFile(cfg.PrivateKeyFile)
		if err != nil {
			return nil, fmt.Errorf("read GITSTACK_GH_APP_PRIVATE_KEY_FILE: %w", err)
		}
		keyPEM = string(body)
	}
	if keyPEM == "" {
		return nil, fmt.Errorf("GITSTACK_GH_APP_PRIVATE_KEY or GITSTACK_GH_APP_PRIVATE_KEY_FILE is required when GITSTACK_GH_APP_MODE=github")
	}
	key, err := parsePrivateKey(keyPEM)
	if err != nil {
		return nil, err
	}
	if cfg.APIBaseURL == "" {
		cfg.APIBaseURL = "https://api.github.com"
	}
	if cfg.GitBaseURL == "" {
		cfg.GitBaseURL = "https://github.com"
	}
	return &gitHubProvider{
		cfg: cfg, key: key,
		// Wrap the default transport so every outbound GitHub API call becomes a
		// child span nested under the inbound request span. otelhttp uses the
		// global TracerProvider (set by telemetry.New); when telemetry is
		// disabled that global is a no-op provider, so this adds no spans and
		// negligible overhead. http.DefaultClient has no timeout, and this keeps
		// that behavior (Transport-only wrap, no Timeout added). Auth is set
		// per-request via the Authorization header, so there is no custom
		// RoundTripper being replaced here.
		httpc:  &http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport)},
		tokens: map[string]cachedToken{}, rateLimits: map[int64]RateLimit{},
	}, nil
}

func parsePrivateKey(body string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(body))
	if block == nil {
		return nil, fmt.Errorf("github app private key: missing PEM block")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("github app private key: %w", err)
	}
	rsaKey, ok := key.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("github app private key is not RSA")
	}
	return rsaKey, nil
}

func (p *gitHubProvider) InstallURL(state string) (string, error) {
	raw := "https://github.com/apps/" + p.cfg.Slug + "/installations/new"
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("state", state)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (p *gitHubProvider) UserAuthURL(state string) (string, error) {
	if p.cfg.ClientID == "" || p.cfg.UserCallbackURL == "" {
		return "", ErrDisabled
	}
	u, err := p.githubWebURL("/login/oauth/authorize")
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("client_id", p.cfg.ClientID)
	q.Set("redirect_uri", p.cfg.UserCallbackURL)
	q.Set("state", state)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (p *gitHubProvider) VerifyInstallation(ctx context.Context, installationID int64) error {
	req, err := p.appRequest(ctx, http.MethodGet, fmt.Sprintf("/app/installations/%d", installationID), nil)
	if err != nil {
		return err
	}
	resp, err := p.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return ErrInstallationRequired
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("verify installation: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (p *gitHubProvider) ExchangeUserCode(ctx context.Context, code string) (UserToken, error) {
	if code == "" {
		return UserToken{}, ErrUserAuthorizationRequired
	}
	params := url.Values{}
	params.Set("client_id", p.cfg.ClientID)
	params.Set("client_secret", p.cfg.ClientSecret)
	params.Set("code", code)
	params.Set("redirect_uri", p.cfg.UserCallbackURL)
	return p.exchangeOAuthToken(ctx, params)
}

func (p *gitHubProvider) RefreshUserToken(ctx context.Context, refreshToken string) (UserToken, error) {
	if refreshToken == "" {
		return UserToken{}, ErrUserAuthorizationRequired
	}
	params := url.Values{}
	params.Set("client_id", p.cfg.ClientID)
	params.Set("client_secret", p.cfg.ClientSecret)
	params.Set("grant_type", "refresh_token")
	params.Set("refresh_token", refreshToken)
	return p.exchangeOAuthToken(ctx, params)
}

func (p *gitHubProvider) exchangeOAuthToken(ctx context.Context, params url.Values) (UserToken, error) {
	if p.cfg.ClientID == "" || p.cfg.ClientSecret == "" {
		return UserToken{}, ErrDisabled
	}
	u, err := p.githubWebURL("/login/oauth/access_token")
	if err != nil {
		return UserToken{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(params.Encode()))
	if err != nil {
		return UserToken{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := p.do(req)
	if err != nil {
		return UserToken{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return UserToken{}, fmt.Errorf("github app user token: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		AccessToken           string `json:"access_token"`
		ExpiresIn             int64  `json:"expires_in"`
		RefreshToken          string `json:"refresh_token"`
		RefreshTokenExpiresIn int64  `json:"refresh_token_expires_in"`
		Error                 string `json:"error"`
		ErrorDescription      string `json:"error_description"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return UserToken{}, err
	}
	if out.Error != "" {
		if out.Error == "bad_verification_code" || out.Error == "bad_refresh_token" {
			return UserToken{}, ErrUserAuthorizationRequired
		}
		if out.ErrorDescription != "" {
			return UserToken{}, fmt.Errorf("github app user token: %s: %s", out.Error, out.ErrorDescription)
		}
		return UserToken{}, fmt.Errorf("github app user token: %s", out.Error)
	}
	if out.AccessToken == "" {
		return UserToken{}, ErrUserAuthorizationRequired
	}
	now := time.Now()
	token := UserToken{
		AccessToken:  out.AccessToken,
		RefreshToken: out.RefreshToken,
	}
	if out.ExpiresIn > 0 {
		token.AccessTokenExpiresAt = now.Add(time.Duration(out.ExpiresIn) * time.Second)
	}
	if out.RefreshTokenExpiresIn > 0 {
		token.RefreshTokenExpiresAt = now.Add(time.Duration(out.RefreshTokenExpiresIn) * time.Second)
	}
	return token, nil
}

func (p *gitHubProvider) CreateRepo(ctx context.Context, accessToken string, req CreateRepoRequest) (RepoInfo, error) {
	if accessToken == "" {
		return RepoInfo{}, ErrUserAuthorizationRequired
	}
	if req.Owner == "" || req.Name == "" {
		return RepoInfo{}, fmt.Errorf("github owner and repo are required")
	}
	if err := ValidateRepoRef(req.Owner, req.Name); err != nil {
		return RepoInfo{}, err
	}
	owner, err := p.AuthenticatedUser(ctx, accessToken)
	if err != nil {
		return RepoInfo{}, err
	}
	path := "/user/repos"
	if !strings.EqualFold(owner.Login, req.Owner) {
		path = "/orgs/" + url.PathEscape(req.Owner) + "/repos"
	}
	private := req.Visibility != registry.VisibilityPublic
	body, err := json.Marshal(map[string]any{
		"name":    req.Name,
		"private": private,
	})
	if err != nil {
		return RepoInfo{}, err
	}
	reqHTTP, err := p.tokenRequest(ctx, accessToken, http.MethodPost, path, bytes.NewReader(body))
	if err != nil {
		return RepoInfo{}, err
	}
	reqHTTP.Header.Set("Content-Type", "application/json")
	resp, err := p.do(reqHTTP)
	if err != nil {
		return RepoInfo{}, err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnprocessableEntity {
		return RepoInfo{}, ErrRepoAlreadyExists
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return RepoInfo{}, ErrUserAuthorizationRequired
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return RepoInfo{}, fmt.Errorf("create github repo: status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	info, err := repoInfoFromGitHubJSON(respBody)
	if err != nil {
		return RepoInfo{}, err
	}
	if info.DefaultBranch == "" {
		info.DefaultBranch = req.DefaultBranch
	}
	if info.DefaultBranch == "" {
		info.DefaultBranch = "main"
	}
	return info, nil
}

// AuthenticatedUser reads GET /user with the user's token. An answer
// without an id or a login is an error, never an empty account.
func (p *gitHubProvider) AuthenticatedUser(ctx context.Context, token string) (UserAccount, error) {
	if token == "" {
		return UserAccount{}, ErrUserAuthorizationRequired
	}
	req, err := p.tokenRequest(ctx, token, http.MethodGet, "/user", nil)
	if err != nil {
		return UserAccount{}, err
	}
	resp, err := p.do(req)
	if err != nil {
		return UserAccount{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized {
		return UserAccount{}, ErrUserAuthorizationRequired
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return UserAccount{}, fmt.Errorf("github user lookup: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		ID        int64  `json:"id"`
		Login     string `json:"login"`
		AvatarURL string `json:"avatar_url"`
		Email     string `json:"email"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return UserAccount{}, err
	}
	if out.ID <= 0 || out.Login == "" {
		return UserAccount{}, fmt.Errorf("github user lookup: no id or login in the answer")
	}
	return UserAccount{ID: out.ID, Login: out.Login, AvatarURL: out.AvatarURL, Email: out.Email}, nil
}

// UserEmails reads GET /user/emails with the user's token: one page of
// 100, more than any account has.
func (p *gitHubProvider) UserEmails(ctx context.Context, token string) ([]UserEmail, error) {
	if token == "" {
		return nil, ErrUserAuthorizationRequired
	}
	req, err := p.tokenRequest(ctx, token, http.MethodGet, "/user/emails?per_page=100", nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, ErrUserAuthorizationRequired
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("github user emails: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	emails := make([]UserEmail, 0, len(out))
	for _, e := range out {
		if e.Email != "" {
			emails = append(emails, UserEmail{Email: e.Email, Primary: e.Primary, Verified: e.Verified})
		}
	}
	return emails, nil
}

// OwnerInstallation lists the user's installations and picks the one on
// owner.
func (p *gitHubProvider) OwnerInstallation(ctx context.Context, userAccessToken, owner string) (UserInstallation, error) {
	insts, err := p.ListUserInstallations(ctx, userAccessToken)
	if err != nil {
		return UserInstallation{}, err
	}
	return InstallationOn(insts, owner)
}

// InstallationOn is the installation in insts on the GitHub account owner
// (GitHub logins are case-insensitive), or ErrInstallationRequired.
func InstallationOn(insts []UserInstallation, owner string) (UserInstallation, error) {
	for _, in := range insts {
		if in.ID != 0 && owner != "" && strings.EqualFold(in.Account, owner) {
			return in, nil
		}
	}
	return UserInstallation{}, ErrInstallationRequired
}

func (p *gitHubProvider) ListUserInstallations(ctx context.Context, userAccessToken string) ([]UserInstallation, error) {
	if userAccessToken == "" {
		return nil, ErrUserAuthorizationRequired
	}
	var out []UserInstallation
	path := "/user/installations?per_page=100"
	for page := 0; page < 10 && path != ""; page++ {
		req, err := p.tokenRequest(ctx, userAccessToken, http.MethodGet, path, nil)
		if err != nil {
			return nil, err
		}
		resp, err := p.do(req)
		if err != nil {
			return nil, err
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		next := nextLinkPath(resp.Header.Get("Link"))
		resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized {
			return nil, ErrUserAuthorizationRequired
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("list user installations: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		var parsed struct {
			Installations []struct {
				ID                  int64  `json:"id"`
				RepositorySelection string `json:"repository_selection"`
				Account             struct {
					Login     string `json:"login"`
					ID        int64  `json:"id"`
					Type      string `json:"type"`
					AvatarURL string `json:"avatar_url"`
				} `json:"account"`
			} `json:"installations"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return nil, err
		}
		for _, i := range parsed.Installations {
			out = append(out, UserInstallation{
				ID: i.ID, Account: i.Account.Login, AccountType: i.Account.Type,
				RepositorySelection: i.RepositorySelection, AvatarURL: i.Account.AvatarURL, AccountID: i.Account.ID,
			})
		}
		path = next
	}
	return out, nil
}

// ConfirmOrgMembership reads GET /user/memberships/orgs/{org} with the
// user's own token. Only state "active" confirms: an outside collaborator has
// no membership (404) and an invited user is "pending". The answer carries
// the role (an org owner is "admin") and the org's GitHub id; a role GitHub
// does not name is read as a plain member. The endpoint needs
// the app's Members organization permission (read); without it GitHub
// answers 403 and this returns ErrOrgMembershipUnverifiable. An org that
// enforces SAML SSO the user has not authorized also answers 403; that one
// returns an *OrgSSORequiredError, which is ErrOrgMembershipUnverifiable too.
func (p *gitHubProvider) ConfirmOrgMembership(ctx context.Context, userAccessToken, org string) (OrgMembership, error) {
	if userAccessToken == "" {
		return OrgMembership{}, ErrUserAuthorizationRequired
	}
	if !ValidOwner(org) {
		return OrgMembership{}, ErrNotOrgMember
	}
	req, err := p.tokenRequest(ctx, userAccessToken, http.MethodGet, "/user/memberships/orgs/"+url.PathEscape(org), nil)
	if err != nil {
		return OrgMembership{}, err
	}
	resp, err := p.do(req)
	if err != nil {
		return OrgMembership{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return OrgMembership{}, ErrUserAuthorizationRequired
	case resp.StatusCode == http.StatusNotFound:
		return OrgMembership{}, ErrNotOrgMember
	case resp.StatusCode == http.StatusForbidden:
		// An org that enforces SAML SSO answers 403 until the user
		// authorizes SSO for it; the import page offers that step.
		if sso := ssoRefusal(org, resp.Header, body); sso != nil {
			return OrgMembership{}, sso
		}
		return OrgMembership{}, fmt.Errorf("%w: %s: %s", ErrOrgMembershipUnverifiable, org, strings.TrimSpace(string(body)))
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return OrgMembership{}, fmt.Errorf("org membership lookup: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		State        string `json:"state"`
		Role         string `json:"role"`
		Organization struct {
			ID int64 `json:"id"`
		} `json:"organization"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return OrgMembership{}, err
	}
	if out.State != "active" {
		return OrgMembership{}, ErrNotOrgMember
	}
	m := OrgMembership{Role: OrgRoleMember, OrgID: out.Organization.ID}
	if out.Role == OrgRoleAdmin {
		m.Role = OrgRoleAdmin
	}
	return m, nil
}

// ConfirmedOrgAdminInstallations returns the ids of the org installations in
// insts whose org GitHub confirms the token's user is an admin of, and the
// orgs whose plain membership (any role but admin) GitHub confirms. Only an
// admin joins an org on GitStack from GitHub: a GitStack org member can write
// to every repo of the org, which a plain GitHub member may not do there.
// Seeing an installation is not membership: /user/installations also lists
// an org's installation to an outside collaborator on one of its repos.
// Personal and other user-account installations are never returned. Fails
// closed: an installation whose membership check errors is left out, and the
// first such error (other than ErrNotOrgMember) is returned for the caller
// to log.
func ConfirmedOrgAdminInstallations(ctx context.Context, p Provider, userAccessToken string, insts []UserInstallation) (admin []int64, members []string, err error) {
	for _, in := range insts {
		if in.ID == 0 || in.AccountType != AccountTypeOrganization {
			continue
		}
		m, cerr := p.ConfirmOrgMembership(ctx, userAccessToken, in.Account)
		switch {
		case cerr == nil && m.Admin():
			admin = append(admin, in.ID)
		case cerr == nil:
			members = append(members, in.Account)
		case !errors.Is(cerr, ErrNotOrgMember) && err == nil:
			err = cerr
		}
	}
	return admin, members, err
}

// nextLinkPath extracts the path+query of the rel="next" GitHub pagination
// link, or "" when there is no next page.
func nextLinkPath(linkHeader string) string {
	for _, part := range strings.Split(linkHeader, ",") {
		seg := strings.Split(strings.TrimSpace(part), ";")
		if len(seg) < 2 || !strings.Contains(seg[1], `rel="next"`) {
			continue
		}
		raw := strings.TrimSpace(seg[0])
		raw = strings.TrimPrefix(strings.TrimSuffix(raw, ">"), "<")
		if u, err := url.Parse(raw); err == nil {
			if u.RawQuery != "" {
				return u.Path + "?" + u.RawQuery
			}
			return u.Path
		}
	}
	return ""
}

func (p *gitHubProvider) FindRepo(ctx context.Context, installationIDs []int64, owner, name string) (RepoInfo, error) {
	if err := ValidateRepoRef(owner, name); err != nil {
		return RepoInfo{}, err
	}
	if len(installationIDs) == 0 {
		installationID, err := p.repositoryInstallation(ctx, owner, name)
		if err != nil {
			return RepoInfo{}, err
		}
		installationIDs = []int64{installationID}
	}
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			p.clearInstallationTokens(installationIDs)
			if err := sleepContext(ctx, time.Duration(attempt)*findRepoRetryDelay); err != nil {
				return RepoInfo{}, err
			}
		}
		for _, installationID := range installationIDs {
			info, err := p.findRepoWithInstallation(ctx, installationID, owner, name)
			if err == nil {
				return info, nil
			}
			lastErr = err
			if !errors.Is(err, ErrInstallationRequired) {
				return RepoInfo{}, err
			}
		}
	}
	if lastErr != nil {
		return RepoInfo{}, lastErr
	}
	return RepoInfo{}, ErrInstallationRequired
}

func (p *gitHubProvider) repositoryInstallation(ctx context.Context, owner, name string) (int64, error) {
	req, err := p.appRequest(ctx, http.MethodGet, "/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(name)+"/installation", nil)
	if err != nil {
		return 0, err
	}
	resp, err := p.do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden {
		return 0, ErrInstallationRequired
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("repo installation lookup: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return 0, err
	}
	if out.ID == 0 {
		return 0, ErrInstallationRequired
	}
	return out.ID, nil
}

func (p *gitHubProvider) findRepoWithInstallation(ctx context.Context, installationID int64, owner, name string) (RepoInfo, error) {
	token, err := p.installationToken(ctx, installationID)
	if err != nil {
		return RepoInfo{}, ErrInstallationRequired
	}
	req, err := p.tokenRequest(ctx, token, http.MethodGet, "/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(name), nil)
	if err != nil {
		return RepoInfo{}, err
	}
	resp, err := p.do(req)
	if err != nil {
		return RepoInfo{}, err
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden {
		p.clearInstallationToken(installationID)
		return RepoInfo{}, ErrInstallationRequired
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return RepoInfo{}, fmt.Errorf("repo lookup: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	info, err := repoInfoFromGitHubJSON(body)
	if err != nil {
		return RepoInfo{}, err
	}
	if info.DefaultBranch == "" {
		info.DefaultBranch = "main"
	}
	scopedToken, err := p.installationToken(ctx, installationID, info.RepoID)
	if err != nil {
		if errors.Is(err, ErrInstallationRequired) {
			return RepoInfo{}, ErrInstallationRequired
		}
		return RepoInfo{}, err
	}
	info.InstallationID = installationID
	info.CloneURL = p.remoteURL(info.Owner, info.Name, scopedToken)
	return info, nil
}

func repoInfoFromGitHubJSON(body []byte) (RepoInfo, error) {
	var out struct {
		ID            int64  `json:"id"`
		DefaultBranch string `json:"default_branch"`
		CloneURL      string `json:"clone_url"`
		Name          string `json:"name"`
		Private       bool   `json:"private"`
		// Size is GitHub's reported repository size in kibibytes, used to
		// refuse an oversized import before it is cloned (#197).
		Size  int64 `json:"size"`
		Owner struct {
			Login     string `json:"login"`
			ID        int64  `json:"id"`
			AvatarURL string `json:"avatar_url"`
		} `json:"owner"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return RepoInfo{}, err
	}
	visibility := registry.VisibilityPublic
	if out.Private {
		visibility = registry.VisibilityPrivate
	}
	return RepoInfo{
		Owner: out.Owner.Login, Name: out.Name, RepoID: out.ID,
		DefaultBranch: out.DefaultBranch, CloneURL: out.CloneURL,
		Visibility: visibility, SizeKB: out.Size,
		OwnerAvatarURL: out.Owner.AvatarURL, OwnerID: out.Owner.ID,
	}, nil
}

func (p *gitHubProvider) RemoteURL(ctx context.Context, link registry.GitHubLink) (string, error) {
	if !link.Configured() {
		return "", ErrInstallationRequired
	}
	if err := ValidateRepoRef(link.Owner, link.Repo); err != nil {
		return "", err
	}
	var token string
	var err error
	if link.RepoID != 0 {
		token, err = p.installationToken(ctx, link.InstallationID, link.RepoID)
	} else {
		token, err = p.installationToken(ctx, link.InstallationID)
	}
	if err != nil {
		return "", err
	}
	return p.remoteURL(link.Owner, link.Repo, token), nil
}

// remoteURL builds the authenticated clone URL. owner and repo come either
// from GitHub's own repo response (FindRepo) or from a link record that
// RemoteURL has passed through ValidateRepoRef, so they are confined to
// [A-Za-z0-9._-] and cannot inject a path segment, query, or fragment here.
func (p *gitHubProvider) remoteURL(owner, repo, token string) string {
	base, err := url.Parse(p.cfg.GitBaseURL)
	if err != nil {
		return p.cfg.GitBaseURL
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/" + owner + "/" + repo + ".git"
	base.RawQuery = ""
	base.Fragment = ""
	base.User = url.UserPassword("x-access-token", token)
	return base.String()
}

func (p *gitHubProvider) githubWebURL(path string) (*url.URL, error) {
	base, err := url.Parse(p.cfg.GitBaseURL)
	if err != nil {
		return nil, err
	}
	base.Path = strings.TrimRight(base.Path, "/") + path
	base.RawQuery = ""
	base.Fragment = ""
	base.User = nil
	return base, nil
}

func (p *gitHubProvider) appRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	jwt, err := p.jwt(time.Now())
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(p.cfg.APIBaseURL, "/")+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Accept", "application/vnd.github+json")
	return req, nil
}

func (p *gitHubProvider) tokenRequest(ctx context.Context, token, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(p.cfg.APIBaseURL, "/")+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	return req, nil
}

// isRateLimited reports whether resp is a GitHub rate-limit signal we should
// back off on, as opposed to an ordinary error. A bare 403 (e.g. a post-as-self
// permission block) is NOT a rate limit and must pass through to the caller.
func isRateLimited(resp *http.Response) bool {
	if resp.StatusCode == http.StatusTooManyRequests {
		return true
	}
	if resp.StatusCode == http.StatusForbidden {
		return resp.Header.Get("Retry-After") != "" ||
			resp.Header.Get("X-RateLimit-Remaining") == "0"
	}
	return false
}

// rateLimitWait computes how long to wait before retrying, preferring the
// Retry-After header (secondary limits) and falling back to X-RateLimit-Reset
// (primary limit). Returns 0 when no positive wait can be derived.
func rateLimitWait(resp *http.Response, now time.Time) time.Duration {
	if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
		if secs, err := strconv.Atoi(ra); err == nil && secs >= 0 {
			return time.Duration(secs) * time.Second
		}
	}
	if resp.Header.Get("X-RateLimit-Remaining") == "0" {
		if reset := strings.TrimSpace(resp.Header.Get("X-RateLimit-Reset")); reset != "" {
			if epoch, err := strconv.ParseInt(reset, 10, 64); err == nil {
				if d := time.Unix(epoch, 0).Sub(now); d > 0 {
					return d
				}
			}
		}
	}
	return 0
}

// do executes req through the shared client, retrying on GitHub rate-limit
// responses with the server-advised wait. Non-rate-limit responses (including
// ordinary 403s, which the post-as-self path relies on) are returned to the
// caller unchanged.
func (p *gitHubProvider) do(req *http.Request) (*http.Response, error) {
	const maxAttempts = 4
	const maxWait = 60 * time.Second
	for attempt := 0; ; attempt++ {
		resp, err := p.httpc.Do(req)
		if err != nil {
			return nil, err
		}
		p.observeRateLimit(resp.Header, rateLimitInstallation(req.Context()))
		if !isRateLimited(resp) {
			return resp, nil
		}
		wait := rateLimitWait(resp, time.Now())
		resp.Body.Close()
		if wait <= 0 || wait > maxWait || attempt >= maxAttempts-1 {
			return nil, fmt.Errorf("github rate limited (status %d, advised wait %s)", resp.StatusCode, wait)
		}
		select {
		case <-time.After(wait):
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
		if req.GetBody != nil { // rewind body for the retry
			b, berr := req.GetBody()
			if berr != nil {
				return nil, berr
			}
			req.Body = b
		}
	}
}

// rateLimitInstallationKey tags a request context with the installation whose
// GitHub App budget its response headers report, so do() can attribute the
// reading to the right per-installation bucket.
type rateLimitInstallationKey struct{}

func withRateLimitInstallation(ctx context.Context, installationID int64) context.Context {
	return context.WithValue(ctx, rateLimitInstallationKey{}, installationID)
}

func rateLimitInstallation(ctx context.Context) int64 {
	id, _ := ctx.Value(rateLimitInstallationKey{}).(int64)
	return id
}

// pagedGet issues token-authenticated GET requests starting at path, following
// rel="next" Link headers, and invokes decode with each page's body. It bounds
// the walk at maxPages so a pathological repo can't loop forever. Uses p.do for
// rate-limit handling. installationID tags every request so do() attributes the
// observed budget to the right per-installation bucket.
func (p *gitHubProvider) pagedGet(ctx context.Context, installationID int64, token, path string, maxPages int, decode func(body []byte) error) error {
	_, err := p.pagedWalk(ctx, installationID, token, path, maxPages, decode)
	return err
}

// pagedGetAll is pagedGet for a caller that needs the whole list: a next
// page still left when the walk stops at maxPages is an error.
func (p *gitHubProvider) pagedGetAll(ctx context.Context, installationID int64, token, path string, maxPages int, decode func(body []byte) error) error {
	rest, err := p.pagedWalk(ctx, installationID, token, path, maxPages, decode)
	if err == nil && rest != "" {
		err = fmt.Errorf("GET %s: more than %d pages", path, maxPages)
	}
	return err
}

// pagedWalk is pagedGet's walk. It returns the next page's path left when
// it stopped at maxPages, or "" when it read the last page.
func (p *gitHubProvider) pagedWalk(ctx context.Context, installationID int64, token, path string, maxPages int, decode func(body []byte) error) (string, error) {
	ctx = withRateLimitInstallation(ctx, installationID)
	for page := 0; page < maxPages && path != ""; page++ {
		req, err := p.tokenRequest(ctx, token, http.MethodGet, path, nil)
		if err != nil {
			return "", err
		}
		resp, err := p.do(req)
		if err != nil {
			return "", err
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<21))
		next := nextLinkPath(resp.Header.Get("Link"))
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return "", &statusError{Path: path, Status: resp.StatusCode, Body: strings.TrimSpace(string(body))}
		}
		if err := decode(body); err != nil {
			return "", err
		}
		path = next
	}
	return path, nil
}

func (p *gitHubProvider) installationToken(ctx context.Context, installationID int64, repositoryIDs ...int64) (string, error) {
	now := time.Now()
	cacheKey := tokenCacheKey(installationID, repositoryIDs)
	p.mu.Lock()
	if c, ok := p.tokens[cacheKey]; ok && now.Before(c.expiresAt.Add(-5*time.Minute)) {
		p.mu.Unlock()
		return c.token, nil
	}
	p.mu.Unlock()

	body, err := installationTokenBody(repositoryIDs)
	if err != nil {
		return "", err
	}
	req, err := p.appRequest(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", installationID), bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnprocessableEntity {
			return "", ErrInstallationRequired
		}
		return "", fmt.Errorf("installation token: status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var out struct {
		Token       string            `json:"token"`
		ExpiresAt   string            `json:"expires_at"`
		Permissions map[string]string `json:"permissions"`
	}
	if err := json.Unmarshal(respBody, &out); err != nil {
		return "", err
	}
	exp, _ := time.Parse(time.RFC3339, out.ExpiresAt)
	if exp.IsZero() {
		exp = now.Add(55 * time.Minute)
	}
	p.mu.Lock()
	p.tokens[cacheKey] = cachedToken{token: out.Token, expiresAt: exp, permissions: out.Permissions, mintedAt: now}
	p.mu.Unlock()
	return out.Token, nil
}

func installationTokenBody(repositoryIDs []int64) ([]byte, error) {
	if len(repositoryIDs) == 0 {
		return []byte("{}"), nil
	}
	ids := append([]int64(nil), repositoryIDs...)
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return json.Marshal(map[string][]int64{"repository_ids": ids})
}

func tokenCacheKey(installationID int64, repositoryIDs []int64) string {
	if len(repositoryIDs) == 0 {
		return strconv.FormatInt(installationID, 10) + ":all"
	}
	ids := append([]int64(nil), repositoryIDs...)
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	var b strings.Builder
	b.WriteString(strconv.FormatInt(installationID, 10))
	b.WriteString(":")
	for i, id := range ids {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatInt(id, 10))
	}
	return b.String()
}

func (p *gitHubProvider) clearInstallationTokens(installationIDs []int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, installationID := range installationIDs {
		p.clearInstallationTokenLocked(installationID)
	}
}

func (p *gitHubProvider) clearInstallationToken(installationID int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clearInstallationTokenLocked(installationID)
}

// ForgetInstallation implements Provider: drop the cached token so the next
// call re-mints with the installation's current permissions.
func (p *gitHubProvider) ForgetInstallation(installationID int64) {
	p.clearInstallationToken(installationID)
}

// observeRateLimit records the rate-limit budget carried by a response's
// headers. Called on every response (including rate-limited ones) so the
// snapshot always reflects the freshest reading. A primary reading is filed
// under its installation bucket; a secondary(429) Retry-After response with no
// primary headers arms the app-wide cooldown. Responses with no
// X-RateLimit-Remaining header (or an unparseable one) leave the buckets
// untouched rather than blanking them.
func (p *gitHubProvider) observeRateLimit(h http.Header, installationID int64) {
	now := time.Now()
	rem := strings.TrimSpace(h.Get("X-RateLimit-Remaining"))
	if rem == "" {
		if ra, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After"))); err == nil && ra >= 0 {
			p.recordSecondaryRateLimit(RateLimit{Remaining: 0, Reset: now.Add(time.Duration(ra) * time.Second), Seen: true}, now)
		}
		return
	}
	remaining, err := strconv.Atoi(rem)
	if err != nil {
		return
	}
	if installationID == 0 {
		return // app/user buckets must not gate installation background work
	}
	limit, _ := strconv.Atoi(strings.TrimSpace(h.Get("X-RateLimit-Limit")))
	var reset time.Time
	if u, err := strconv.ParseInt(strings.TrimSpace(h.Get("X-RateLimit-Reset")), 10, 64); err == nil {
		reset = time.Unix(u, 0)
	}
	p.recordRateLimit(installationID, RateLimit{Limit: limit, Remaining: remaining, Reset: reset, Seen: true})
}

func (p *gitHubProvider) recordRateLimit(installationID int64, observed RateLimit) {
	p.rlMu.Lock()
	defer p.rlMu.Unlock()
	if p.rateLimits == nil {
		p.rateLimits = map[int64]RateLimit{}
	}
	p.rateLimits[installationID] = observed
}

func (p *gitHubProvider) recordSecondaryRateLimit(observed RateLimit, now time.Time) {
	p.rlMu.Lock()
	defer p.rlMu.Unlock()
	if !p.secondaryRateLimit.Reset.After(now) || observed.Reset.After(p.secondaryRateLimit.Reset) {
		p.secondaryRateLimit = observed
	}
}

// RateLimitSnapshot implements Provider. installationID selects one
// installation's primary budget; 0 returns the lowest live installation budget
// for operator telemetry. A live app-wide secondary(429) cooldown overrides all
// buckets.
func (p *gitHubProvider) RateLimitSnapshot(installationID int64) RateLimit {
	p.rlMu.Lock()
	defer p.rlMu.Unlock()
	now := time.Now()
	if p.secondaryRateLimit.Seen && p.secondaryRateLimit.Reset.After(now) {
		return p.secondaryRateLimit // a live app-wide 429 cooldown overrides all buckets
	}
	if installationID != 0 {
		return p.rateLimits[installationID]
	}
	var lowest RateLimit
	for _, c := range p.rateLimits {
		if !c.Seen || !c.Reset.After(now) {
			continue
		}
		if !lowest.Seen || rateLimitFractionLower(c, lowest) {
			lowest = c
		}
	}
	return lowest
}

// rateLimitFractionLower reports whether a has a smaller remaining fraction of
// its ceiling than b, so the aggregate snapshot reflects the most-pressured
// installation rather than the one with the fewest absolute requests left.
func rateLimitFractionLower(a, b RateLimit) bool {
	if a.Limit <= 0 || b.Limit <= 0 {
		return a.Remaining < b.Remaining
	}
	return int64(a.Remaining)*int64(b.Limit) < int64(b.Remaining)*int64(a.Limit)
}

func (p *gitHubProvider) clearInstallationTokenLocked(installationID int64) {
	prefix := strconv.FormatInt(installationID, 10) + ":"
	for key := range p.tokens {
		if strings.HasPrefix(key, prefix) {
			delete(p.tokens, key)
		}
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *gitHubProvider) issueToken(ctx context.Context, link registry.GitHubLink) (string, error) {
	if link.InstallationID == 0 {
		return "", ErrInstallationRequired
	}
	return p.installationToken(ctx, link.InstallationID, link.RepoID)
}

// writeToken returns the token a write authenticates with and a context
// tagged with the installation whose REST budget the write spends. A
// non-empty acting token spends the USER's bucket, so the context stays
// untagged (id 0) and observeRateLimit drops its headers. An empty acting
// token spends the installation token, so tag the context with
// link.InstallationID and let the fresh X-RateLimit-Remaining update the
// bucket reconcile's defer reads.
func (p *gitHubProvider) writeToken(ctx context.Context, link registry.GitHubLink, actingToken string) (string, context.Context, error) {
	if actingToken != "" {
		return actingToken, ctx, nil
	}
	tok, err := p.issueToken(ctx, link)
	if err != nil {
		return "", ctx, err
	}
	return tok, withRateLimitInstallation(ctx, link.InstallationID), nil
}

func (p *gitHubProvider) ListIssues(ctx context.Context, link registry.GitHubLink, since string) ([]GitHubIssue, error) {
	token, err := p.issueToken(ctx, link)
	if err != nil {
		return nil, err
	}
	path := "/repos/" + link.Owner + "/" + link.Repo + "/issues?state=all&per_page=100&sort=updated&direction=desc"
	if since != "" {
		path += "&since=" + url.QueryEscape(since)
	}
	var out []GitHubIssue
	err = p.pagedGet(ctx, link.InstallationID, token, path, 50, func(body []byte) error {
		var raw []struct {
			Number      int    `json:"number"`
			ID          int64  `json:"id"`
			Title       string `json:"title"`
			Body        string `json:"body"`
			State       string `json:"state"`
			StateReason string `json:"state_reason"`
			User        struct {
				Login     string `json:"login"`
				AvatarURL string `json:"avatar_url"`
			} `json:"user"`
			Labels []struct {
				Name  string `json:"name"`
				Color string `json:"color"`
			} `json:"labels"`
			Comments    int    `json:"comments"`
			HTMLURL     string `json:"html_url"`
			CreatedAt   string `json:"created_at"`
			UpdatedAt   string `json:"updated_at"`
			ClosedAt    string `json:"closed_at"`
			PullRequest *struct {
				URL string `json:"url"`
			} `json:"pull_request"`
		}
		if err := json.Unmarshal(body, &raw); err != nil {
			return err
		}
		for _, r := range raw {
			if r.PullRequest != nil {
				continue
			}
			labels := make([]GitHubLabel, 0, len(r.Labels))
			for _, l := range r.Labels {
				labels = append(labels, GitHubLabel{Name: l.Name, Color: l.Color})
			}
			out = append(out, GitHubIssue{
				Number: r.Number, ID: r.ID, Title: r.Title, Body: r.Body, State: r.State, StateReason: r.StateReason,
				AuthorLogin: r.User.Login, AuthorAvatarURL: r.User.AvatarURL, Labels: labels,
				CommentsCount: r.Comments, HTMLURL: r.HTMLURL, CreatedAt: r.CreatedAt,
				UpdatedAt: r.UpdatedAt, ClosedAt: r.ClosedAt,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (p *gitHubProvider) ListChecksForRef(ctx context.Context, link registry.GitHubLink, ref string) ([]GitHubCheck, error) {
	token, err := p.issueToken(ctx, link)
	if err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/repos/%s/%s/commits/%s/check-runs?per_page=100", link.Owner, link.Repo, url.PathEscape(ref))
	var out []GitHubCheck
	var origins []checkRunOrigin // where each run in out ran
	err = p.pagedGet(ctx, link.InstallationID, token, path, 20, func(body []byte) error {
		var raw struct {
			CheckRuns []struct {
				ID          int64  `json:"id"`
				Name        string `json:"name"`
				HeadSHA     string `json:"head_sha"`
				Status      string `json:"status"`
				Conclusion  string `json:"conclusion"`
				HTMLURL     string `json:"html_url"`
				StartedAt   string `json:"started_at"`
				CompletedAt string `json:"completed_at"`
				App         struct {
					Slug string `json:"slug"`
				} `json:"app"`
				CheckSuite struct {
					ID int64 `json:"id"`
				} `json:"check_suite"`
			} `json:"check_runs"`
		}
		if err := json.Unmarshal(body, &raw); err != nil {
			return err
		}
		for _, c := range raw.CheckRuns {
			sha := c.HeadSHA
			if sha == "" {
				sha = ref
			}
			out = append(out, GitHubCheck{
				ID: c.ID, CommitSHA: sha, Kind: "check_run", CheckName: c.Name,
				Status: c.Status, Conclusion: c.Conclusion, DetailsURL: c.HTMLURL,
				StartedAt: c.StartedAt, CompletedAt: c.CompletedAt, UpdatedAt: c.CompletedAt,
			})
			origins = append(origins, checkRunOrigin{App: c.App.Slug, Suite: c.CheckSuite.ID})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := p.markForkRuns(ctx, link, token, ref, out, origins); err != nil {
		return nil, err
	}
	return out, nil
}

// ownCheckSuites is the ids of the check suites on the commit ref names
// that ran on a branch of the repo (CheckSuiteRef.FromFork false). Another
// app's run whose suite is not among them, a fork's or one the list left
// out, is from a fork. It does not decide a GitHub Actions run
// (markForkRuns).
func (p *gitHubProvider) ownCheckSuites(ctx context.Context, link registry.GitHubLink, token, ref string) (map[int64]bool, error) {
	path := fmt.Sprintf("/repos/%s/%s/commits/%s/check-suites?per_page=100", link.Owner, link.Repo, url.PathEscape(ref))
	own := map[int64]bool{}
	err := p.pagedGet(ctx, link.InstallationID, token, path, 20, func(body []byte) error {
		var raw struct {
			CheckSuites []struct {
				CheckSuiteRef
				Repository struct {
					ID int64 `json:"id"`
				} `json:"repository"`
			} `json:"check_suites"`
		}
		if err := json.Unmarshal(body, &raw); err != nil {
			return err
		}
		for _, cs := range raw.CheckSuites {
			if !cs.FromFork(cmp.Or(cs.Repository.ID, link.RepoID)) {
				own[cs.ID] = true
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list check suites: %w", err)
	}
	return own, nil
}

// ListStatusesForRef returns the commit statuses (the older statuses API, as
// opposed to check-runs) for the commit ref resolves to, reduced to the latest
// status per context. The combined-status endpoint carries the resolved commit
// SHA at the top level, so an empty statuses list still reports the commit it
// belongs to. State is normalized to the same status/conclusion shape the status
// webhook records (see parseStatusEvent), so a reconciled row is byte-identical
// to a webhook-delivered one.
func (p *gitHubProvider) ListStatusesForRef(ctx context.Context, link registry.GitHubLink, ref string) ([]GitHubCheck, error) {
	token, err := p.issueToken(ctx, link)
	if err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/repos/%s/%s/commits/%s/status?per_page=100", link.Owner, link.Repo, url.PathEscape(ref))
	var out []GitHubCheck
	err = p.pagedGet(ctx, link.InstallationID, token, path, 20, func(body []byte) error {
		var raw struct {
			SHA      string `json:"sha"`
			Statuses []struct {
				ID        int64  `json:"id"`
				State     string `json:"state"`
				Context   string `json:"context"`
				TargetURL string `json:"target_url"`
				CreatedAt string `json:"created_at"`
				UpdatedAt string `json:"updated_at"`
			} `json:"statuses"`
		}
		if err := json.Unmarshal(body, &raw); err != nil {
			return err
		}
		for _, s := range raw.Statuses {
			status := "completed"
			if s.State == "pending" || s.State == "" {
				status = "in_progress"
			}
			out = append(out, GitHubCheck{
				ID: s.ID, CommitSHA: raw.SHA, Kind: "status", CheckName: s.Context,
				Status: status, Conclusion: s.State, DetailsURL: s.TargetURL,
				StartedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (p *gitHubProvider) CreateIssueComment(ctx context.Context, link registry.GitHubLink, issueNumber int, body string, actingToken string) (GitHubIssueComment, error) {
	token, ctx, err := p.writeToken(ctx, link, actingToken)
	if err != nil {
		return GitHubIssueComment{}, err
	}
	payload, _ := json.Marshal(map[string]any{"body": body})
	path := fmt.Sprintf("/repos/%s/%s/issues/%d/comments", link.Owner, link.Repo, issueNumber)
	req, err := p.tokenRequest(ctx, token, http.MethodPost, path, bytes.NewReader(payload))
	if err != nil {
		return GitHubIssueComment{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.do(req)
	if err != nil {
		return GitHubIssueComment{}, err
	}
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return GitHubIssueComment{}, fmt.Errorf("create comment: status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var r struct {
		ID   int64  `json:"id"`
		Body string `json:"body"`
		User struct {
			Login     string `json:"login"`
			AvatarURL string `json:"avatar_url"`
		} `json:"user"`
		HTMLURL   string `json:"html_url"`
		CreatedAt string `json:"created_at"`
		UpdatedAt string `json:"updated_at"`
	}
	if err := json.Unmarshal(respBody, &r); err != nil {
		return GitHubIssueComment{}, err
	}
	return GitHubIssueComment{
		ID: r.ID, IssueNumber: issueNumber, Body: r.Body, AuthorLogin: r.User.Login,
		AuthorAvatarURL: r.User.AvatarURL, HTMLURL: r.HTMLURL, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}, nil
}

func (p *gitHubProvider) SetIssueState(ctx context.Context, link registry.GitHubLink, issueNumber int, state, reason string, actingToken string) (GitHubIssue, error) {
	token, ctx, err := p.writeToken(ctx, link, actingToken)
	if err != nil {
		return GitHubIssue{}, err
	}
	fields := map[string]any{"state": state}
	if reason != "" {
		fields["state_reason"] = reason
	}
	payload, _ := json.Marshal(fields)
	path := fmt.Sprintf("/repos/%s/%s/issues/%d", link.Owner, link.Repo, issueNumber)
	req, err := p.tokenRequest(ctx, token, http.MethodPatch, path, bytes.NewReader(payload))
	if err != nil {
		return GitHubIssue{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.do(req)
	if err != nil {
		return GitHubIssue{}, err
	}
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return GitHubIssue{}, fmt.Errorf("set issue state: status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var r struct {
		Number      int    `json:"number"`
		ID          int64  `json:"id"`
		Title       string `json:"title"`
		State       string `json:"state"`
		StateReason string `json:"state_reason"`
		HTMLURL     string `json:"html_url"`
		UpdatedAt   string `json:"updated_at"`
		ClosedAt    string `json:"closed_at"`
	}
	if err := json.Unmarshal(respBody, &r); err != nil {
		return GitHubIssue{}, err
	}
	return GitHubIssue{
		Number: r.Number, ID: r.ID, Title: r.Title, State: r.State, StateReason: r.StateReason,
		HTMLURL: r.HTMLURL, UpdatedAt: r.UpdatedAt, ClosedAt: r.ClosedAt,
	}, nil
}

func (p *gitHubProvider) CreateIssue(ctx context.Context, link registry.GitHubLink, title, body string, labels []string, actingToken string) (GitHubIssue, error) {
	token, ctx, err := p.writeToken(ctx, link, actingToken)
	if err != nil {
		return GitHubIssue{}, err
	}
	fields := map[string]any{"title": title, "body": body}
	if len(labels) > 0 {
		fields["labels"] = labels
	}
	payload, _ := json.Marshal(fields)
	path := fmt.Sprintf("/repos/%s/%s/issues", link.Owner, link.Repo)
	req, err := p.tokenRequest(ctx, token, http.MethodPost, path, bytes.NewReader(payload))
	if err != nil {
		return GitHubIssue{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.do(req)
	if err != nil {
		return GitHubIssue{}, err
	}
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return GitHubIssue{}, fmt.Errorf("create issue: status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var r struct {
		Number int    `json:"number"`
		ID     int64  `json:"id"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		State  string `json:"state"`
		User   struct {
			Login     string `json:"login"`
			AvatarURL string `json:"avatar_url"`
		} `json:"user"`
		Labels []struct {
			Name  string `json:"name"`
			Color string `json:"color"`
		} `json:"labels"`
		HTMLURL   string `json:"html_url"`
		CreatedAt string `json:"created_at"`
		UpdatedAt string `json:"updated_at"`
	}
	if err := json.Unmarshal(respBody, &r); err != nil {
		return GitHubIssue{}, err
	}
	out := GitHubIssue{Number: r.Number, ID: r.ID, Title: r.Title, Body: r.Body, State: r.State,
		AuthorLogin: r.User.Login, AuthorAvatarURL: r.User.AvatarURL, HTMLURL: r.HTMLURL, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	for _, l := range r.Labels {
		out.Labels = append(out.Labels, GitHubLabel{Name: l.Name, Color: l.Color})
	}
	return out, nil
}

func (p *gitHubProvider) ListPullRequests(ctx context.Context, link registry.GitHubLink, since string) ([]GitHubPullRequest, error) {
	token, err := p.issueToken(ctx, link)
	if err != nil {
		return nil, err
	}
	// The pulls endpoint has no `since` param; we filter client-side by updated_at below.
	path := "/repos/" + link.Owner + "/" + link.Repo + "/pulls?state=all&per_page=100&sort=updated&direction=desc"
	var out []GitHubPullRequest
	err = p.pagedGet(ctx, link.InstallationID, token, path, 50, func(body []byte) error {
		var raw []struct {
			Number int    `json:"number"`
			ID     int64  `json:"id"`
			Title  string `json:"title"`
			Body   string `json:"body"`
			State  string `json:"state"`
			Draft  bool   `json:"draft"`
			User   struct {
				ID        int64  `json:"id"`
				Login     string `json:"login"`
				AvatarURL string `json:"avatar_url"`
			} `json:"user"`
			Labels []struct {
				Name string `json:"name"`
			} `json:"labels"`
			Head struct {
				Ref  string `json:"ref"`
				SHA  string `json:"sha"`
				Repo *struct {
					FullName string `json:"full_name"`
				} `json:"repo"`
			} `json:"head"`
			Base struct {
				Ref string `json:"ref"`
				SHA string `json:"sha"`
			} `json:"base"`
			Comments       int    `json:"comments"`
			ReviewComments int    `json:"review_comments"`
			HTMLURL        string `json:"html_url"`
			CreatedAt      string `json:"created_at"`
			UpdatedAt      string `json:"updated_at"`
			ClosedAt       string `json:"closed_at"`
			MergedAt       string `json:"merged_at"`
			// requested_teams is ignored: team requests map to no one.
			RequestedReviewers []struct {
				ID    int64  `json:"id"`
				Login string `json:"login"`
			} `json:"requested_reviewers"`
		}
		if err := json.Unmarshal(body, &raw); err != nil {
			return err
		}
		for _, r := range raw {
			if since != "" && r.UpdatedAt != "" && r.UpdatedAt < since {
				continue
			}
			var reviewers []GitHubUserRef
			for _, u := range r.RequestedReviewers {
				reviewers = append(reviewers, GitHubUserRef{ID: u.ID, Login: u.Login})
			}
			labels := make([]string, 0, len(r.Labels))
			for _, l := range r.Labels {
				labels = append(labels, l.Name)
			}
			headRepo := ""
			if r.Head.Repo != nil {
				headRepo = r.Head.Repo.FullName
			}
			out = append(out, GitHubPullRequest{
				Number: r.Number, ID: r.ID, Title: r.Title, Body: r.Body, State: r.State,
				Merged: r.MergedAt != "", Draft: r.Draft,
				AuthorLogin: r.User.Login, AuthorID: r.User.ID, AuthorAvatarURL: r.User.AvatarURL, Labels: labels,
				HeadRef: r.Head.Ref, HeadSHA: r.Head.SHA, HeadRepoFullName: headRepo,
				BaseRef: r.Base.Ref, BaseSHA: r.Base.SHA,
				CommentsCount: r.Comments, ReviewCommentsCount: r.ReviewComments, HTMLURL: r.HTMLURL,
				CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, ClosedAt: r.ClosedAt, MergedAt: r.MergedAt,
				RequestedReviewers: reviewers,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (p *gitHubProvider) ListPRReviews(ctx context.Context, link registry.GitHubLink, prNumber int) ([]GitHubPRReview, error) {
	token, err := p.issueToken(ctx, link)
	if err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/reviews?per_page=100", link.Owner, link.Repo, prNumber)
	var out []GitHubPRReview
	err = p.pagedGet(ctx, link.InstallationID, token, path, 20, func(body []byte) error {
		var raw []struct {
			ID    int64  `json:"id"`
			State string `json:"state"`
			Body  string `json:"body"`
			User  struct {
				ID        int64  `json:"id"`
				Login     string `json:"login"`
				AvatarURL string `json:"avatar_url"`
			} `json:"user"`
			CommitID    string `json:"commit_id"`
			HTMLURL     string `json:"html_url"`
			SubmittedAt string `json:"submitted_at"`
		}
		if err := json.Unmarshal(body, &raw); err != nil {
			return err
		}
		for _, r := range raw {
			out = append(out, GitHubPRReview{
				ID: r.ID, PRNumber: prNumber, State: r.State, Body: r.Body,
				AuthorLogin: r.User.Login, AuthorID: r.User.ID, AuthorAvatarURL: r.User.AvatarURL,
				CommitSHA: r.CommitID, HTMLURL: r.HTMLURL, SubmittedAt: r.SubmittedAt,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (p *gitHubProvider) ListPRReviewComments(ctx context.Context, link registry.GitHubLink, prNumber int) ([]GitHubPRReviewComment, error) {
	token, err := p.issueToken(ctx, link)
	if err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/comments?per_page=100", link.Owner, link.Repo, prNumber)
	var out []GitHubPRReviewComment
	err = p.pagedGet(ctx, link.InstallationID, token, path, 50, func(body []byte) error {
		var raw []struct {
			ID                  int64  `json:"id"`
			PullRequestReviewID int64  `json:"pull_request_review_id"`
			InReplyToID         int64  `json:"in_reply_to_id"`
			Body                string `json:"body"`
			User                struct {
				Login     string `json:"login"`
				AvatarURL string `json:"avatar_url"`
			} `json:"user"`
			Path         string `json:"path"`
			Line         int    `json:"line"`
			OriginalLine int    `json:"original_line"`
			Side         string `json:"side"`
			CommitID     string `json:"commit_id"`
			DiffHunk     string `json:"diff_hunk"`
			HTMLURL      string `json:"html_url"`
			CreatedAt    string `json:"created_at"`
			UpdatedAt    string `json:"updated_at"`
		}
		if err := json.Unmarshal(body, &raw); err != nil {
			return err
		}
		for _, r := range raw {
			line := r.Line
			if line == 0 {
				line = r.OriginalLine
			}
			out = append(out, GitHubPRReviewComment{
				ID: r.ID, PRNumber: prNumber, ReviewID: r.PullRequestReviewID, InReplyToID: r.InReplyToID,
				Body: r.Body, AuthorLogin: r.User.Login, AuthorAvatarURL: r.User.AvatarURL,
				Path: r.Path, Line: line, Side: r.Side, CommitSHA: r.CommitID, DiffHunk: r.DiffHunk,
				HTMLURL: r.HTMLURL, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CreatePRComment posts a conversation comment to a PR. PR conversation comments
// are issue comments on the same number in GitHub's model, so this delegates to
// CreateIssueComment.
func (p *gitHubProvider) CreatePRComment(ctx context.Context, link registry.GitHubLink, prNumber int, body string, actingToken string) (GitHubIssueComment, error) {
	return p.CreateIssueComment(ctx, link, prNumber, body, actingToken)
}

func (p *gitHubProvider) CreatePRReviewCommentReply(ctx context.Context, link registry.GitHubLink, prNumber int, inReplyToID int64, body string, actingToken string) (GitHubPRReviewComment, error) {
	token, ctx, err := p.writeToken(ctx, link, actingToken)
	if err != nil {
		return GitHubPRReviewComment{}, err
	}
	payload, _ := json.Marshal(map[string]any{"body": body})
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/comments/%d/replies", link.Owner, link.Repo, prNumber, inReplyToID)
	req, err := p.tokenRequest(ctx, token, http.MethodPost, path, bytes.NewReader(payload))
	if err != nil {
		return GitHubPRReviewComment{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.do(req)
	if err != nil {
		return GitHubPRReviewComment{}, err
	}
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return GitHubPRReviewComment{}, fmt.Errorf("create review comment reply: status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return decodePRReviewComment(respBody, prNumber)
}

func (p *gitHubProvider) CreatePRReviewComment(ctx context.Context, link registry.GitHubLink, prNumber int, body, commitID, path string, line int, side string, actingToken string) (GitHubPRReviewComment, error) {
	token, ctx, err := p.writeToken(ctx, link, actingToken)
	if err != nil {
		return GitHubPRReviewComment{}, err
	}
	fields := map[string]any{"body": body, "commit_id": commitID, "path": path, "line": line}
	if side != "" {
		fields["side"] = side
	}
	payload, _ := json.Marshal(fields)
	apiPath := fmt.Sprintf("/repos/%s/%s/pulls/%d/comments", link.Owner, link.Repo, prNumber)
	req, err := p.tokenRequest(ctx, token, http.MethodPost, apiPath, bytes.NewReader(payload))
	if err != nil {
		return GitHubPRReviewComment{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.do(req)
	if err != nil {
		return GitHubPRReviewComment{}, err
	}
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return GitHubPRReviewComment{}, fmt.Errorf("create review comment: status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return decodePRReviewComment(respBody, prNumber)
}

// decodePRReviewComment maps a single review-comment JSON object (the response
// shape shared by create + reply) into GitHubPRReviewComment.
func decodePRReviewComment(respBody []byte, prNumber int) (GitHubPRReviewComment, error) {
	var r struct {
		ID                  int64  `json:"id"`
		PullRequestReviewID int64  `json:"pull_request_review_id"`
		InReplyToID         int64  `json:"in_reply_to_id"`
		Body                string `json:"body"`
		User                struct {
			Login     string `json:"login"`
			AvatarURL string `json:"avatar_url"`
		} `json:"user"`
		Path         string `json:"path"`
		Line         int    `json:"line"`
		OriginalLine int    `json:"original_line"`
		Side         string `json:"side"`
		CommitID     string `json:"commit_id"`
		DiffHunk     string `json:"diff_hunk"`
		HTMLURL      string `json:"html_url"`
		CreatedAt    string `json:"created_at"`
		UpdatedAt    string `json:"updated_at"`
	}
	if err := json.Unmarshal(respBody, &r); err != nil {
		return GitHubPRReviewComment{}, err
	}
	// GitHub returns line==0 for comments anchored to unchanged context lines;
	// fall back to original_line, mirroring ListPRReviewComments.
	line := r.Line
	if line == 0 {
		line = r.OriginalLine
	}
	return GitHubPRReviewComment{
		ID: r.ID, PRNumber: prNumber, ReviewID: r.PullRequestReviewID, InReplyToID: r.InReplyToID,
		Body: r.Body, AuthorLogin: r.User.Login, AuthorAvatarURL: r.User.AvatarURL, Path: r.Path,
		Line: line, Side: r.Side, CommitSHA: r.CommitID, DiffHunk: r.DiffHunk, HTMLURL: r.HTMLURL,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}, nil
}

// ErrPRHeadMoved is GitHub refusing a merge because the pull request's head
// is no longer the commit the merge named.
var ErrPRHeadMoved = errors.New("the pull request's head moved")

func (p *gitHubProvider) MergePR(ctx context.Context, link registry.GitHubLink, prNumber int, headSHA, mergeMethod, commitTitle, commitMessage, actingToken string) (string, error) {
	token, ctx, err := p.writeToken(ctx, link, actingToken)
	if err != nil {
		return "", err
	}
	fields := map[string]any{}
	// GitHub merges only while the head is still this commit, so a push
	// after GitStack judged the pull request cannot ride along.
	if headSHA != "" {
		fields["sha"] = headSHA
	}
	if mergeMethod != "" {
		fields["merge_method"] = mergeMethod
	}
	// A custom commit message is honored only for squash/merge — GitHub ignores
	// commit_title/commit_message for a rebase merge. Empty title/message leave
	// GitHub's own defaults in place.
	if mergeMethod != "rebase" {
		if commitTitle != "" {
			fields["commit_title"] = commitTitle
		}
		if commitMessage != "" {
			fields["commit_message"] = commitMessage
		}
	}
	payload, _ := json.Marshal(fields)
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/merge", link.Owner, link.Repo, prNumber)
	req, err := p.tokenRequest(ctx, token, http.MethodPut, path, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.do(req)
	if err != nil {
		return "", err
	}
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode == http.StatusConflict && headSHA != "" {
		return "", fmt.Errorf("merge pull request: %w: %s", ErrPRHeadMoved, strings.TrimSpace(string(respBody)))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("merge pull request: status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var r struct {
		SHA    string `json:"sha"`
		Merged bool   `json:"merged"`
	}
	if err := json.Unmarshal(respBody, &r); err != nil {
		return "", err
	}
	return r.SHA, nil
}

func (p *gitHubProvider) ClosePR(ctx context.Context, link registry.GitHubLink, prNumber int, actingToken string) (GitHubPullRequest, error) {
	token, ctx, err := p.writeToken(ctx, link, actingToken)
	if err != nil {
		return GitHubPullRequest{}, err
	}
	payload, _ := json.Marshal(map[string]any{"state": "closed"})
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d", link.Owner, link.Repo, prNumber)
	req, err := p.tokenRequest(ctx, token, http.MethodPatch, path, bytes.NewReader(payload))
	if err != nil {
		return GitHubPullRequest{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.do(req)
	if err != nil {
		return GitHubPullRequest{}, err
	}
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return GitHubPullRequest{}, fmt.Errorf("close pull request: status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var r struct {
		Number    int    `json:"number"`
		ID        int64  `json:"id"`
		Title     string `json:"title"`
		State     string `json:"state"`
		HTMLURL   string `json:"html_url"`
		UpdatedAt string `json:"updated_at"`
		ClosedAt  string `json:"closed_at"`
		MergedAt  string `json:"merged_at"`
	}
	if err := json.Unmarshal(respBody, &r); err != nil {
		return GitHubPullRequest{}, err
	}
	return GitHubPullRequest{
		Number: r.Number, ID: r.ID, Title: r.Title, State: r.State, Merged: r.MergedAt != "",
		HTMLURL: r.HTMLURL, UpdatedAt: r.UpdatedAt, ClosedAt: r.ClosedAt, MergedAt: r.MergedAt,
	}, nil
}

func (p *gitHubProvider) jwt(now time.Time) (string, error) {
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	payload, _ := json.Marshal(map[string]any{
		"iat": now.Add(-60 * time.Second).Unix(),
		"exp": now.Add(9 * time.Minute).Unix(),
		"iss": p.cfg.AppID,
	})
	enc := base64.RawURLEncoding
	signingInput := enc.EncodeToString(header) + "." + enc.EncodeToString(payload)
	sum := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, p.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signingInput + "." + enc.EncodeToString(sig), nil
}
