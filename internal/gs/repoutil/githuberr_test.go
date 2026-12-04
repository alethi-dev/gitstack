package repoutil

import (
	"net/http"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
)

// An account with no GitHub that runs gs repo create --github or gs repo
// import github is told to connect GitHub, with a link it can open, not
// shown the server's JSON.
func TestGitHubAPIError(t *testing.T) {
	const server = "https://gitstack.example"
	cases := []struct {
		name     string
		status   int
		raw      string
		wantMsg  string
		wantCode string
	}{
		{
			name:     "connect",
			status:   http.StatusForbidden,
			raw:      `{"error":{"code":"github_app_user_auth_required","message":"Connect GitHub to create repositories on it, then retry.","details":{"auth_url":"/github/app/user/start?next=%2Fbob"}}}`,
			wantMsg:  "Connect GitHub to create repositories on it, then retry.\nGitHub: https://gitstack.example/github/app/user/start?next=%2Fbob",
			wantCode: "github_app_user_auth_required",
		},
		{
			name:     "reconnect",
			status:   http.StatusForbidden,
			raw:      `{"error":{"code":"github_app_user_auth_required","message":"Reconnect GitHub so GitStack can confirm your organization membership, then retry.","details":{"auth_url":"/github/app/user/start?next=%2Fbob"}}}`,
			wantMsg:  "Reconnect GitHub so GitStack can confirm your organization membership, then retry.\nGitHub: https://gitstack.example/github/app/user/start?next=%2Fbob",
			wantCode: "github_app_user_auth_required",
		},
		{
			name:     "an auth link off the server is dropped",
			status:   http.StatusForbidden,
			raw:      `{"error":{"code":"github_app_user_auth_required","message":"Connect GitHub, then retry.","details":{"auth_url":"https://evil.example/x"}}}`,
			wantMsg:  "Connect GitHub, then retry.",
			wantCode: "github_app_user_auth_required",
		},
		{
			name:     "owner names the flag",
			status:   http.StatusBadRequest,
			raw:      `{"error":{"code":"invalid_github_owner","message":"github_owner is required: your account has no GitHub login to default to"}}`,
			wantMsg:  "--github-owner is required: your account has no GitHub login to default to",
			wantCode: "invalid_github_owner",
		},
		{
			name:     "another refusal shows its message",
			status:   http.StatusForbidden,
			raw:      `{"error":{"code":"github_owner_mismatch","message":"You are not a member of this GitHub organization."}}`,
			wantMsg:  "You are not a member of this GitHub organization.",
			wantCode: "github_owner_mismatch",
		},
		{
			name:     "no envelope",
			status:   http.StatusBadGateway,
			raw:      "bad gateway\n",
			wantMsg:  "status 502: bad gateway",
			wantCode: clierr.CodeGeneric,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := GitHubAPIError(server, c.status, []byte(c.raw))
			if err.Error() != c.wantMsg {
				t.Errorf("message = %q; want %q", err.Error(), c.wantMsg)
			}
			if got := clierr.Code(err); got != c.wantCode {
				t.Errorf("code = %q; want %q", got, c.wantCode)
			}
		})
	}
}
