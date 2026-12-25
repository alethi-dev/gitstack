package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

const prReviewURL = "/api/v1/repos/root/site/reviews/R1/pr/review"

// seedPRReviewTarget seeds PR 12 (open, by octocat, head abc123) mirrored
// by R1, and gives root a stored GitHub user token unless token is "".
func seedPRReviewTarget(t *testing.T, srv *Server, store *githubinbound.PostgresStore, token string) {
	t.Helper()
	seedPRSyncedRepo(t, srv, store, 12, "R1")
	if err := store.UpsertPullRequest(context.Background(), githubinbound.PullRequest{
		Namespace: "root", Name: "site", Number: 12, State: "open", Title: "wip",
		AuthorLogin: "octocat", HeadSHA: "abc123",
		CreatedAt: "2026-06-13T00:00:00Z", UpdatedAt: "2026-06-14T00:00:00Z",
	}); err != nil {
		t.Fatalf("seed pr: %v", err)
	}
	if token == "" {
		return
	}
	setRootGitHubToken(t, srv, token)
}

func setRootGitHubToken(t *testing.T, srv *Server, sealed string) {
	t.Helper()
	u, ok := srv.users.ByHandle(context.Background(), "root")
	if !ok {
		t.Fatal("root missing")
	}
	if err := srv.users.SetGitHubAppTokens(context.Background(), u.ULID, users.GitHubAppTokens{
		AccessToken: sealed, AccessTokenExpiresAt: u.GitHubAppAccessTokenExpiresAt,
		RefreshToken: u.GitHubAppRefreshToken, RefreshTokenExpiresAt: u.GitHubAppRefreshTokenExpiresAt,
	}); err != nil {
		t.Fatal(err)
	}
}

func sealedToken(t *testing.T, plaintext string) string {
	t.Helper()
	sealed, err := githubapp.SealSecret("test-token", plaintext)
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

type apiErrBody struct {
	Error struct {
		Code    string         `json:"code"`
		Message string         `json:"message"`
		Details map[string]any `json:"details"`
	} `json:"error"`
}

func decodeAPIErr(t *testing.T, res *http.Response) apiErrBody {
	t.Helper()
	defer res.Body.Close()
	var b apiErrBody
	if err := json.NewDecoder(res.Body).Decode(&b); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	return b
}

// Approving acts with the user's own token even with post as yourself off,
// reviews the head the page showed, and records the review in the
// projection before answering.
func TestPRReviewApproveActsAsUser(t *testing.T) {
	t.Parallel()
	prov := &fakePRProvider{}
	srv, ts, store := newPRWriteBackServer(t, prov)
	seedPRReviewTarget(t, srv, store, sealedToken(t, "user-token"))

	res := authedPost(t, ts.URL+prReviewURL, `{"event":"APPROVE","commit_id":"abc123"}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200: %+v", res.StatusCode, decodeAPIErr(t, res))
	}
	var out struct {
		State    string `json:"state"`
		GitHubID int64  `json:"github_id"`
	}
	_ = json.NewDecoder(res.Body).Decode(&out)
	if out.State != "approved" || out.GitHubID != 7001 {
		t.Fatalf("response = %+v", out)
	}
	if prov.lastReviewToken != "user-token" {
		t.Fatalf("acting token = %q; want the user's own", prov.lastReviewToken)
	}
	if prov.lastReview.Event != githubapp.PRReviewApprove || prov.lastReview.CommitID != "abc123" || prov.lastReview.Body != "" {
		t.Fatalf("review input = %+v", prov.lastReview)
	}
	reviews, err := store.ListPRReviews(context.Background(), "root", "site", 12)
	if err != nil || len(reviews) != 1 || reviews[0].State != "approved" {
		t.Fatalf("projection = %+v, %v; want the approval recorded", reviews, err)
	}
}

func TestPRReviewRequestChanges(t *testing.T) {
	t.Parallel()
	prov := &fakePRProvider{}
	srv, ts, store := newPRWriteBackServer(t, prov)
	seedPRReviewTarget(t, srv, store, sealedToken(t, "user-token"))

	res := authedPost(t, ts.URL+prReviewURL, `{"event":"REQUEST_CHANGES","body":"  rename this  ","commit_id":"abc123"}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200: %+v", res.StatusCode, decodeAPIErr(t, res))
	}
	if prov.lastReview.Event != githubapp.PRReviewRequestChanges || prov.lastReview.Body != "rename this" {
		t.Fatalf("review input = %+v", prov.lastReview)
	}
}

func TestPRReviewRefusals(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		body     string
		status   int
		code     string
		token    string // sealed token for root; "" leaves none
		ghLogin  string // root's GitHub login
		ghID     int64  // root's GitHub user id, also recorded as the PR author's; 0 is 1 for root, an id the PR does not carry
		prState  string
		provider error
	}{
		{name: "unknown event", body: `{"event":"COMMENT"}`, status: 400, code: "bad_request"},
		{name: "request changes without a body", body: `{"event":"REQUEST_CHANGES","body":"  "}`, status: 400, code: "body_required"},
		{name: "approve without the viewed head", body: `{"event":"APPROVE"}`, status: 400, code: "commit_required"},
		{name: "head moved", body: `{"event":"APPROVE","commit_id":"old999"}`, status: 409, code: "pr_head_moved"},
		{name: "closed pull request", body: `{"event":"APPROVE","commit_id":"abc123"}`, status: 409, code: "pr_not_open", prState: "closed"},
		{name: "own pull request", body: `{"event":"APPROVE","commit_id":"abc123"}`, status: 422, code: "pr_review_own_pr", ghLogin: "OctoCat"},
		{name: "own pull request after a rename", body: `{"event":"APPROVE","commit_id":"abc123"}`, status: 422, code: "pr_review_own_pr", ghLogin: "octo-renamed", ghID: 583231},
		{name: "no github token", body: `{"event":"APPROVE","commit_id":"abc123"}`, status: 403, code: "github_user_auth_required", token: "-"},
		{name: "unreadable github token", body: `{"event":"APPROVE","commit_id":"abc123"}`, status: 403, code: "github_user_auth_required", token: "not-a-sealed-secret"},
		{name: "github says own pull request", body: `{"event":"APPROVE","commit_id":"abc123"}`, status: 422, code: "pr_review_own_pr", provider: githubapp.ErrPRReviewOwnPR},
		{name: "github says no access", body: `{"event":"APPROVE","commit_id":"abc123"}`, status: 403, code: "github_forbidden", provider: githubapp.ErrPRReviewForbidden},
		{name: "github rejects", body: `{"event":"APPROVE","commit_id":"abc123"}`, status: 422, code: "pr_review_rejected", provider: githubapp.ErrPRReviewRejected},
		{name: "github revoked the token", body: `{"event":"APPROVE","commit_id":"abc123"}`, status: 403, code: "github_user_auth_required", provider: githubapp.ErrUserAuthorizationRequired},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			prov := &fakePRProvider{reviewErr: c.provider}
			srv, ts, store := newPRWriteBackServer(t, prov)
			seedPRReviewTarget(t, srv, store, "")
			switch c.token {
			case "":
				setRootGitHubToken(t, srv, sealedToken(t, "user-token"))
			case "-":
			default:
				setRootGitHubToken(t, srv, c.token)
			}
			if c.ghLogin != "" {
				u, _ := srv.users.ByHandle(context.Background(), "root")
				acct := users.GitHubAccount{ID: c.ghID, Login: c.ghLogin}
				if acct.ID == 0 {
					acct.ID = 1
				}
				if _, err := srv.users.SetGitHubAccount(context.Background(), u.ULID, acct); err != nil {
					t.Fatal(err)
				}
			}
			if c.prState != "" || c.ghID != 0 {
				pr, _, _ := store.GetPullRequest(context.Background(), "root", "site", 12)
				if c.prState != "" {
					pr.State = c.prState
				}
				pr.AuthorID = c.ghID
				pr.UpdatedAt = "2026-06-15T00:00:00Z"
				if err := store.UpsertPullRequest(context.Background(), pr); err != nil {
					t.Fatal(err)
				}
			}
			res := authedPost(t, ts.URL+prReviewURL, c.body)
			if res.StatusCode != c.status {
				t.Fatalf("status = %d; want %d", res.StatusCode, c.status)
			}
			b := decodeAPIErr(t, res)
			if b.Error.Code != c.code {
				t.Fatalf("code = %q (%s); want %q", b.Error.Code, b.Error.Message, c.code)
			}
			if c.code == "github_user_auth_required" {
				authURL, _ := b.Error.Details["auth_url"].(string)
				if !strings.HasPrefix(authURL, "/github/app/user/start?next=") || !strings.Contains(authURL, "reviews%2FR1") {
					t.Fatalf("auth_url = %q; want the reconnect flow back to the review", authURL)
				}
			}
			if c.provider == nil && prov.lastReview.Event != "" {
				t.Fatalf("GitHub was asked (%+v) for a request refused before it", prov.lastReview)
			}
			if reviews, _ := store.ListPRReviews(context.Background(), "root", "site", 12); len(reviews) != 0 {
				t.Fatalf("a refused review was recorded: %+v", reviews)
			}
		})
	}
}

func TestPRReviewNotPRSynced(t *testing.T) {
	t.Parallel()
	prov := &fakePRProvider{}
	srv, ts, _ := newPRWriteBackServer(t, prov)
	mustCreateRepo(t, srv, "root", "site")
	res := authedPost(t, ts.URL+prReviewURL, `{"event":"APPROVE","commit_id":"abc123"}`)
	if res.StatusCode == http.StatusOK {
		t.Fatalf("status = 200 on a repo with no PR-synced review")
	}
}

// Someone who never connected GitHub is asked to connect it; someone whose
// connection stopped working, to reconnect.
func TestGitHubAuthRequiredSaysConnectOrReconnect(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		u    *users.User
		want string
	}{
		{"never connected", &users.User{Handle: "pk"}, "Connect your GitHub account to review pull requests as yourself."},
		{"connected account", &users.User{Handle: "gh", GitHubLogin: "gh"}, "Reconnect your GitHub account to review pull requests as yourself."},
		{"authorized only", &users.User{Handle: "app", GitHubAppAccessToken: "sealed"}, "Reconnect your GitHub account to review pull requests as yourself."},
		{"installations only", &users.User{Handle: "inst", GitHubInstallations: []int64{7}}, "Connect your GitHub account to review pull requests as yourself."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			writeGitHubReconnect(w, c.u, "/github/app/user/start")
			res := w.Result()
			if b := decodeAPIErr(t, res); b.Error.Code != "github_user_auth_required" || b.Error.Message != c.want {
				t.Fatalf("answer = %s %q; want %q", b.Error.Code, b.Error.Message, c.want)
			}
		})
	}
	if got := (&users.User{}).GitHubConnectVerb() + " your GitHub account to post to GitHub as yourself."; got != "Connect your GitHub account to post to GitHub as yourself." {
		t.Errorf("write-back copy = %q", got)
	}
}
