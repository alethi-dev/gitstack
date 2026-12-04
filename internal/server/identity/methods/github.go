package methods

import (
	"context"
	"fmt"
	"net/http"

	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// GitHubMethod is GitHub sign-in. A re-authentication is a round trip
// through GitHub's authorize page whose callback (/auth/github/callback)
// sees the pending state's ReauthUser and finishes it.
type GitHubMethod struct {
	Users users.Store
	// Start sends the browser to GitHub with p pending and returns the
	// authorize URL: the same start every GitHub sign-in takes, which
	// binds the state to the browser. login, when set, is the account
	// GitHub suggests. Nil when GitHub sign-in is not configured.
	Start func(w http.ResponseWriter, r *http.Request, p githuboauth.Pending, login string) (string, error)
}

// Name is GitHub.
func (GitHubMethod) Name() string { return GitHub }

// Label is "GitHub".
func (GitHubMethod) Label() string { return "GitHub" }

// Usable reports whether GitHub sign-in is configured.
func (g GitHubMethod) Usable() bool { return g.Start != nil && g.Users != nil }

// Has reports whether u has a github identity: a connected GitHub account
// that is not a sign-in method does not count.
func (g GitHubMethod) Has(ctx context.Context, u *users.User) (bool, error) {
	ids, err := g.Users.Identities(ctx, u.ULID)
	if err != nil {
		return false, fmt.Errorf("github method: identities: %w", err)
	}
	for _, id := range ids {
		if id.Method == users.MethodGitHub {
			return true, nil
		}
	}
	return false, nil
}

// Works is true for every github identity: GitHub has no per-host
// credential to go stale.
func (GitHubMethod) Works(id users.Identity) bool { return id.Method == GitHub }

// BeginReauth sends the browser to GitHub, suggesting the user's own
// account.
func (g GitHubMethod) BeginReauth(w http.ResponseWriter, r *http.Request, in Reauth) (Step, error) {
	u, err := g.Start(w, r, githuboauth.Pending{Next: in.Next, ReauthUser: in.User.ULID}, in.User.GitHubLogin)
	if err != nil {
		return Step{}, err
	}
	return Step{Redirect: u}, nil
}
