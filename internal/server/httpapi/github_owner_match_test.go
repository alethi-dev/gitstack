package httpapi

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// A handle is not a GitHub name: a caller with no GitHub login owns no
// GitHub account, even one spelled like their handle. This is the login
// rule, which applies only when the provider reports no owner id (local
// mode).
func TestGitHubOwnerMatchesCallerNeedsALogin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		owner  string
		caller *users.User
		want   bool
	}{
		{"alice", &users.User{Handle: "alice", GitHubLogin: "alice"}, true},
		{"Alice", &users.User{Handle: "alice", GitHubLogin: "alice"}, true},
		{"alice", &users.User{Handle: "alice"}, false},
		{"alice-gh", &users.User{Handle: "alice", GitHubLogin: "alice-gh"}, true},
		{"alice", &users.User{Handle: "alice", GitHubLogin: "alice-gh"}, false},
		{"", &users.User{Handle: "alice"}, false},
		{"alice", nil, false},
	} {
		if got := githubOwnerMatchesCaller(tc.owner, 0, tc.caller); got != tc.want {
			t.Errorf("githubOwnerMatchesCaller(%q, 0, %+v) = %v; want %v", tc.owner, tc.caller, got, tc.want)
		}
	}
}

// When GitHub names the owner's id, the id decides: a login GitHub gave to
// a new account after a rename is not the caller's, and the caller's own
// account still matches under a login they changed. Before the fix the
// login alone decided.
func TestGitHubOwnerMatchesCallerByID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		owner   string
		ownerID int64
		caller  *users.User
		want    bool
	}{
		{"alice", 7, &users.User{GitHubID: 7, GitHubLogin: "alice"}, true},
		{"alice-renamed", 7, &users.User{GitHubID: 7, GitHubLogin: "alice"}, true},
		{"alice", 8, &users.User{GitHubID: 7, GitHubLogin: "alice"}, false},
		{"alice", 8, &users.User{GitHubLogin: "alice"}, false},
	} {
		if got := githubOwnerMatchesCaller(tc.owner, tc.ownerID, tc.caller); got != tc.want {
			t.Errorf("githubOwnerMatchesCaller(%q, %d, %+v) = %v; want %v", tc.owner, tc.ownerID, tc.caller, got, tc.want)
		}
	}
}
