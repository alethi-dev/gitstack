package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// recordingFindRepoProvider counts UserRepo/FindRepo/CreateRepo calls so a
// test can prove the handler rejected a request before touching the
// provider.
type recordingFindRepoProvider struct {
	redirectInstallProvider
	userRepoCalls   int
	findRepoCalls   int
	createRepoCalls int
}

func (p *recordingFindRepoProvider) UserRepo(context.Context, string, string, string) (githubapp.UserRepo, error) {
	p.userRepoCalls++
	return githubapp.UserRepo{}, githubapp.ErrRepoNotFound
}

func (p *recordingFindRepoProvider) FindRepo(context.Context, []int64, string, string) (githubapp.RepoInfo, error) {
	p.findRepoCalls++
	return githubapp.RepoInfo{}, githubapp.ErrRepoNotFound
}

func (p *recordingFindRepoProvider) CreateRepo(context.Context, string, githubapp.CreateRepoRequest) (githubapp.RepoInfo, error) {
	p.createRepoCalls++
	return githubapp.RepoInfo{}, githubapp.ErrRepoAlreadyExists
}

// TestGitHubRepoImportRejectsMalformedOwnerRepo covers the API half of #260:
// an owner or repo that is not a GitHub-shaped name is a 400 and the provider
// is never consulted, so a local-mode provider cannot be pointed outside its
// root by the request.
func TestGitHubRepoImportRejectsMalformedOwnerRepo(t *testing.T) {
	t.Parallel()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{aliceUser()}, nil)
	srv.cfg.GitHubApp.Mode = "local"
	provider := &recordingFindRepoProvider{}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)

	for _, body := range []string{
		`{"github_owner":"../../etc","github_repo":"passwd"}`,
		`{"github_owner":"..","github_repo":"x"}`,
		`{"github_owner":"/etc","github_repo":"passwd"}`,
		`{"github_owner":"alice","github_repo":".."}`,
		`{"github_owner":"alice","github_repo":"../../../etc/passwd"}`,
		`{"github_owner":"alice","github_repo":"/etc/passwd"}`,
		`{"github_owner":"alice/bob","github_repo":"x"}`,
		`{"github_owner":"alice","github_repo":"a/b"}`,
		`{"github_owner":"-alice","github_repo":"x"}`,
	} {
		res := doAuthPOST(t, ts, "/api/v1/repos/import/github", body, aliceToken)
		code := decodeErrCode(t, res)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status = %d; want 400 (%s)", body, res.StatusCode, code)
		}
		if code != "invalid_github_repo" {
			t.Errorf("%s: error code = %q; want invalid_github_repo", body, code)
		}
	}
	if provider.findRepoCalls != 0 || provider.userRepoCalls != 0 {
		t.Errorf("provider called (UserRepo %d, FindRepo %d) for malformed input; want 0", provider.userRepoCalls, provider.findRepoCalls)
	}

	// A well-formed pair still reaches the provider: first the caller's own
	// access check, whose not-found ends it.
	res := doAuthPOST(t, ts, "/api/v1/repos/import/github",
		`{"github_owner":"Alice-Org","github_repo":"my.repo"}`, aliceToken)
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("valid pair status = %d; want 404 from the provider's not-found", res.StatusCode)
	}
	if provider.userRepoCalls != 1 || provider.findRepoCalls != 0 {
		t.Errorf("UserRepo called %d times, FindRepo %d, for a valid pair; want 1 and 0", provider.userRepoCalls, provider.findRepoCalls)
	}
}

// TestGitHubRepoCreateRejectsMalformedOwner is the create-side sibling: a
// request-supplied github_owner that is not a GitHub login is a 400 before
// CreateRepo runs.
func TestGitHubRepoCreateRejectsMalformedOwner(t *testing.T) {
	t.Parallel()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{aliceUser()}, nil)
	provider := &recordingFindRepoProvider{}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)

	res := doAuthPOST(t, ts, "/api/v1/repos/create/github",
		`{"namespace":"alice","name":"newrepo","github_owner":"../../etc"}`, aliceToken)
	code := decodeErrCode(t, res)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d; want 400 (%s)", res.StatusCode, code)
	}
	if code != "invalid_github_owner" {
		t.Errorf("error code = %q; want invalid_github_owner", code)
	}
	if provider.createRepoCalls != 0 {
		t.Errorf("CreateRepo called %d times for malformed owner; want 0", provider.createRepoCalls)
	}
}

// decodeErrCode reads the {"error":{"code":...}} envelope writeErr emits and
// closes the body.
func decodeErrCode(t *testing.T, res *http.Response) string {
	t.Helper()
	defer res.Body.Close()
	var out struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	return out.Error.Code
}
