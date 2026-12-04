package server

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// A stored token sealed under another GITSTACK_SECRET_KEY reads as "authorize
// again", as a missing one does, so the org panel offers to reconnect.
func TestGitHubAppUserAccessTokenUndecryptableAsksToReconnect(t *testing.T) {
	t.Parallel()
	sealed, err := githubapp.SealSecret("old key", "ghu_token")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{opts: Options{GitHubSecretKey: "new key"}}
	_, err = s.githubAppUserAccessToken(context.Background(), &users.User{ULID: "u1", GitHubAppAccessToken: sealed})
	if !errors.Is(err, githubapp.ErrUserAuthorizationRequired) {
		t.Fatalf("err = %v; want githubapp.ErrUserAuthorizationRequired", err)
	}
}
