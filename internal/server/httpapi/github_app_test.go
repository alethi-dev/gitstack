package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

func TestGitHubAppInstallCallbackRedirectsToSafeNext(t *testing.T) {
	t.Parallel()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{aliceWithGitHubToken(t)}, nil)
	provider := &redirectInstallProvider{installs: []githubapp.UserInstallation{{ID: 42, Account: "alice"}}}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	next := "/alice"
	req, err := http.NewRequest(http.MethodGet, ts.URL+"/github/install/start?next="+url.QueryEscape(next), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	start, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /github/install/start: %v", err)
	}
	defer start.Body.Close()
	if start.StatusCode != http.StatusFound {
		t.Fatalf("start status = %d; want 302", start.StatusCode)
	}
	loc, err := url.Parse(start.Header.Get("Location"))
	if err != nil {
		t.Fatalf("parse install Location: %v", err)
	}
	state := loc.Query().Get("state")
	if state == "" {
		t.Fatalf("install Location missing state: %q", start.Header.Get("Location"))
	}

	callback, err := http.NewRequest(http.MethodGet, ts.URL+"/github/install/callback?state="+url.QueryEscape(state)+"&installation_id=42", nil)
	if err != nil {
		t.Fatal(err)
	}
	callback.Header.Set("Authorization", "Bearer "+aliceToken)
	res, err := client.Do(callback)
	if err != nil {
		t.Fatalf("GET /github/install/callback: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusFound {
		t.Fatalf("callback status = %d; want 302", res.StatusCode)
	}
	if got := res.Header.Get("Location"); got != next {
		t.Fatalf("callback Location = %q; want %q", got, next)
	}
	if provider.listedWith != "user-token" {
		t.Fatalf("installations listed with token %q; want the user's own token", provider.listedWith)
	}
	assertInstallations(t, srv, "alice", 42)
}

func TestGitHubAppInstallCallbackNotifiesOpener(t *testing.T) {
	t.Parallel()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{aliceWithGitHubToken(t)}, nil)
	provider := &redirectInstallProvider{installs: []githubapp.UserInstallation{{ID: 42, Account: "alice"}}}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequest(http.MethodGet, ts.URL+"/github/install/start?notify_opener=1&next="+url.QueryEscape("/alice"), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	start, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /github/install/start: %v", err)
	}
	defer start.Body.Close()
	loc, err := url.Parse(start.Header.Get("Location"))
	if err != nil {
		t.Fatalf("parse install Location: %v", err)
	}
	state := loc.Query().Get("state")
	if state == "" {
		t.Fatalf("install Location missing state: %q", start.Header.Get("Location"))
	}

	callback, err := http.NewRequest(http.MethodGet, ts.URL+"/github/install/callback?state="+url.QueryEscape(state)+"&installation_id=42", nil)
	if err != nil {
		t.Fatal(err)
	}
	callback.Header.Set("Authorization", "Bearer "+aliceToken)
	res, err := client.Do(callback)
	if err != nil {
		t.Fatalf("GET /github/install/callback: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("callback status = %d; want 200", res.StatusCode)
	}
	body, _ := io.ReadAll(res.Body)
	html := string(body)
	for _, want := range []string{
		`GitHub App updated`,
		`background:linear-gradient(90deg,rgba(255,255,255,.035) 1px,transparent 1px)`,
		`<div class="mark"><img src="/favicon.svg" alt=""></div>`,
		`<span class="kicker">gitstack</span>`,
		`<div class="status"><span class="spinner" aria-hidden="true"></span><span>Waiting for import</span></div>`,
		`window.opener.postMessage(message, '*')`,
		`gitstack:github-app-installed`,
		`gitstack:github-import-complete`,
		`This tab will close when the import succeeds.`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("callback page missing %q\nbody:\n%s", want, html)
		}
	}
	if got := res.Header.Get("Location"); got != "" {
		t.Fatalf("callback Location = %q; want empty", got)
	}
	if provider.listedWith != "user-token" {
		t.Fatalf("installations listed with token %q; want the user's own token", provider.listedWith)
	}
	assertInstallations(t, srv, "alice", 42)
}

// TestGitHubAppInstallCallbackScriptCarriesCSPNonce pins the regression where
// the notify-opener completion page emitted an inline <script> with no CSP
// nonce. The page-route CSP is `script-src 'self' 'nonce-<n>'` (no
// unsafe-inline), so an un-nonced inline script is blocked by the browser —
// killing the postMessage that tells the opener to retry the import, which
// left the import spinning forever after the user authorized the GitHub App.
// The script's nonce must match the nonce the response's CSP header authorizes.
func TestGitHubAppInstallCallbackScriptCarriesCSPNonce(t *testing.T) {
	t.Parallel()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{aliceWithGitHubToken(t)}, nil)
	provider := &redirectInstallProvider{installs: []githubapp.UserInstallation{{ID: 42, Account: "alice"}}}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequest(http.MethodGet, ts.URL+"/github/install/start?notify_opener=1&next="+url.QueryEscape("/alice"), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	start, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /github/install/start: %v", err)
	}
	defer start.Body.Close()
	loc, err := url.Parse(start.Header.Get("Location"))
	if err != nil {
		t.Fatalf("parse install Location: %v", err)
	}
	state := loc.Query().Get("state")
	if state == "" {
		t.Fatalf("install Location missing state: %q", start.Header.Get("Location"))
	}

	callback, err := http.NewRequest(http.MethodGet, ts.URL+"/github/install/callback?state="+url.QueryEscape(state)+"&installation_id=42", nil)
	if err != nil {
		t.Fatal(err)
	}
	callback.Header.Set("Authorization", "Bearer "+aliceToken)
	res, err := client.Do(callback)
	if err != nil {
		t.Fatalf("GET /github/install/callback: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("callback status = %d; want 200", res.StatusCode)
	}
	body, _ := io.ReadAll(res.Body)

	nonce := cspScriptNonce(t, res.Header.Get("Content-Security-Policy"))
	if want := `<script nonce="` + nonce + `">`; !strings.Contains(string(body), want) {
		t.Fatalf("completion page script is not authorized by the response CSP nonce;\nwant script tag %q\nCSP: %q\nbody:\n%s",
			want, res.Header.Get("Content-Security-Policy"), body)
	}
}

// cspScriptNonce extracts the nonce the CSP header authorizes for script-src,
// i.e. the value inside `'nonce-<value>'`. Fails the test if absent.
func cspScriptNonce(t *testing.T, csp string) string {
	t.Helper()
	const marker = "'nonce-"
	i := strings.Index(csp, marker)
	if i < 0 {
		t.Fatalf("CSP header has no script nonce: %q", csp)
	}
	rest := csp[i+len(marker):]
	end := strings.IndexByte(rest, '\'')
	if end < 0 {
		t.Fatalf("CSP nonce not terminated: %q", csp)
	}
	nonce := rest[:end]
	if nonce == "" {
		t.Fatalf("CSP nonce is empty: %q", csp)
	}
	return nonce
}

// aliceWithGitHubToken is alice holding a stored GitHub App user token
// ("user-token", sealed under the test server's secret), so installation
// discovery can run without sending her through authorization.
func aliceWithGitHubToken(t *testing.T) users.User {
	t.Helper()
	u := aliceUser()
	sealed, err := githubapp.SealSecret("test-token", "user-token")
	if err != nil {
		t.Fatal(err)
	}
	u.GitHubAppAccessToken = sealed
	return u
}

// assertInstallations fails unless handle's stored installations are exactly
// want, in any order.
func assertInstallations(t *testing.T, srv *Server, handle string, want ...int64) {
	t.Helper()
	u, ok := srv.users.ByHandle(context.Background(), handle)
	if !ok {
		t.Fatalf("user %s missing", handle)
	}
	if len(u.GitHubInstallations) != len(want) {
		t.Fatalf("%s installations = %v; want %v", handle, u.GitHubInstallations, want)
	}
	for _, id := range want {
		if !containsInt64(u.GitHubInstallations, id) {
			t.Fatalf("%s installations = %v; want %v", handle, u.GitHubInstallations, want)
		}
	}
}

// redirectInstallProvider answers ListUserInstallations with installs (or
// listErr) and records the token it was asked with. GitHub confirms org
// membership only for the orgs in members. AuthenticatedUser answers
// account, or accountErr, or (both unset) no account, as local mode does.
type redirectInstallProvider struct {
	installs   []githubapp.UserInstallation
	listErr    error
	listedWith string
	// members are the orgs GitHub confirms the user is an admin of;
	// plainMembers the ones it confirms a plain membership of.
	members      map[string]bool
	plainMembers map[string]bool
	verified     int64
	account      githubapp.UserAccount
	accountErr   error
	emails       []githubapp.UserEmail
	emailsErr    error
}

func (p *redirectInstallProvider) UserEmails(context.Context, string) ([]githubapp.UserEmail, error) {
	if p.account.ID == 0 {
		return nil, githubapp.ErrNoUserAccount
	}
	return p.emails, p.emailsErr
}

func (p *redirectInstallProvider) AuthenticatedUser(context.Context, string) (githubapp.UserAccount, error) {
	if p.accountErr != nil {
		return githubapp.UserAccount{}, p.accountErr
	}
	if p.account.ID == 0 {
		return githubapp.UserAccount{}, githubapp.ErrNoUserAccount
	}
	return p.account, nil
}

func (p *redirectInstallProvider) ConfirmOrgMembership(_ context.Context, _, org string) (githubapp.OrgMembership, error) {
	switch {
	case p.members[org]:
		return githubapp.OrgMembership{Role: githubapp.OrgRoleAdmin}, nil
	case p.plainMembers[org]:
		return githubapp.OrgMembership{Role: githubapp.OrgRoleMember}, nil
	}
	return githubapp.OrgMembership{}, githubapp.ErrNotOrgMember
}

// OrgInstallation and OrgRoster answer as for an installation the app no
// longer has, so the removal re-check keeps everyone.
func (*redirectInstallProvider) OrgInstallation(context.Context, int64) (githubapp.OrgInstallation, error) {
	return githubapp.OrgInstallation{}, githubapp.ErrInstallationRequired
}

func (*redirectInstallProvider) OrgRoster(context.Context, int64, string) (githubapp.OrgRoster, error) {
	return githubapp.OrgRoster{}, githubapp.ErrInstallationRequired
}

func (*redirectInstallProvider) UserRepo(context.Context, string, string, string) (githubapp.UserRepo, error) {
	return githubapp.UserRepo{}, githubapp.ErrRepoNotFound
}

func (p *redirectInstallProvider) InstallURL(state string) (string, error) {
	return "https://github.example/install?state=" + url.QueryEscape(state), nil
}

func (p *redirectInstallProvider) UserAuthURL(state string) (string, error) {
	return "https://github.example/user-auth?state=" + url.QueryEscape(state), nil
}

func (p *redirectInstallProvider) VerifyInstallation(_ context.Context, installationID int64) error {
	p.verified = installationID
	return nil
}

func (*redirectInstallProvider) ExchangeUserCode(context.Context, string) (githubapp.UserToken, error) {
	return githubapp.UserToken{AccessToken: "user-token"}, nil
}

func (*redirectInstallProvider) RefreshUserToken(context.Context, string) (githubapp.UserToken, error) {
	return githubapp.UserToken{AccessToken: "user-token"}, nil
}

func (*redirectInstallProvider) CreateRepo(context.Context, string, githubapp.CreateRepoRequest) (githubapp.RepoInfo, error) {
	return githubapp.RepoInfo{}, githubapp.ErrRepoAlreadyExists
}

func (*redirectInstallProvider) FindRepo(context.Context, []int64, string, string) (githubapp.RepoInfo, error) {
	return githubapp.RepoInfo{}, githubapp.ErrInstallationRequired
}

func (p *redirectInstallProvider) ListUserInstallations(_ context.Context, token string) ([]githubapp.UserInstallation, error) {
	p.listedWith = token
	return p.installs, p.listErr
}

func (p *redirectInstallProvider) OwnerInstallation(ctx context.Context, token, owner string) (githubapp.UserInstallation, error) {
	insts, err := p.ListUserInstallations(ctx, token)
	if err != nil {
		return githubapp.UserInstallation{}, err
	}
	return githubapp.InstallationOn(insts, owner)
}

func (*redirectInstallProvider) ListUserOrgs(context.Context, string) ([]githubapp.UserOrg, error) {
	return nil, nil
}
func (*redirectInstallProvider) ListInstallationRepos(context.Context, string, int64) ([]githubapp.InstallationRepo, error) {
	return nil, nil
}

func (*redirectInstallProvider) RemoteURL(context.Context, registry.GitHubLink) (string, error) {
	return "", githubapp.ErrInstallationRequired
}

func (*redirectInstallProvider) ForgetInstallation(int64)                     {}
func (*redirectInstallProvider) ForgetBranchProtection(int64, string, string) {}
func (*redirectInstallProvider) BranchProtection(context.Context, registry.GitHubLink, string) (githubapp.BranchProtection, error) {
	return githubapp.BranchProtection{}, nil
}
func (*redirectInstallProvider) PeekBranchProtection(registry.GitHubLink, string) (githubapp.BranchProtection, bool) {
	return githubapp.BranchProtection{}, false
}

func (*redirectInstallProvider) RateLimitSnapshot(int64) githubapp.RateLimit {
	return githubapp.RateLimit{}
}
func (*redirectInstallProvider) RepoStats(context.Context, registry.GitHubLink) (githubapp.RepoStats, error) {
	return githubapp.RepoStats{}, nil
}

func (*redirectInstallProvider) ListIssues(context.Context, registry.GitHubLink, string) ([]githubapp.GitHubIssue, error) {
	return nil, nil
}
func (*redirectInstallProvider) ListChecksForRef(context.Context, registry.GitHubLink, string) ([]githubapp.GitHubCheck, error) {
	return nil, nil
}
func (*redirectInstallProvider) ListStatusesForRef(context.Context, registry.GitHubLink, string) ([]githubapp.GitHubCheck, error) {
	return nil, nil
}
func (*redirectInstallProvider) CreateIssueComment(context.Context, registry.GitHubLink, int, string, string) (githubapp.GitHubIssueComment, error) {
	return githubapp.GitHubIssueComment{}, nil
}
func (*redirectInstallProvider) CreateIssue(context.Context, registry.GitHubLink, string, string, []string, string) (githubapp.GitHubIssue, error) {
	return githubapp.GitHubIssue{}, nil
}

func (*redirectInstallProvider) SetIssueState(context.Context, registry.GitHubLink, int, string, string, string) (githubapp.GitHubIssue, error) {
	return githubapp.GitHubIssue{}, nil
}
func (*redirectInstallProvider) ListPullRequests(context.Context, registry.GitHubLink, string) ([]githubapp.GitHubPullRequest, error) {
	return nil, nil
}
func (*redirectInstallProvider) ListPRReviews(context.Context, registry.GitHubLink, int) ([]githubapp.GitHubPRReview, error) {
	return nil, nil
}
func (*redirectInstallProvider) ListPRReviewComments(context.Context, registry.GitHubLink, int) ([]githubapp.GitHubPRReviewComment, error) {
	return nil, nil
}
func (*redirectInstallProvider) CreatePRComment(context.Context, registry.GitHubLink, int, string, string) (githubapp.GitHubIssueComment, error) {
	return githubapp.GitHubIssueComment{}, nil
}
func (*redirectInstallProvider) MergePR(context.Context, registry.GitHubLink, int, string, string, string, string, string) (string, error) {
	return "", nil
}
func (*redirectInstallProvider) ClosePR(context.Context, registry.GitHubLink, int, string) (githubapp.GitHubPullRequest, error) {
	return githubapp.GitHubPullRequest{}, nil
}
func (*redirectInstallProvider) CreatePRReviewCommentReply(context.Context, registry.GitHubLink, int, int64, string, string) (githubapp.GitHubPRReviewComment, error) {
	return githubapp.GitHubPRReviewComment{}, nil
}
func (*redirectInstallProvider) CreatePRReviewComment(context.Context, registry.GitHubLink, int, string, string, string, int, string, string) (githubapp.GitHubPRReviewComment, error) {
	return githubapp.GitHubPRReviewComment{}, nil
}
func (*redirectInstallProvider) CreatePRReview(context.Context, registry.GitHubLink, int, githubapp.PRReviewInput, string) (githubapp.GitHubPRReview, error) {
	return githubapp.GitHubPRReview{}, nil
}
