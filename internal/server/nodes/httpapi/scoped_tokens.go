package httpapinode

import (
	"context"
	"errors"

	"github.com/alethi-dev/gitstack/internal/server/httpapi"
	"github.com/alethi-dev/gitstack/internal/server/identity/scopedtokens"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// uiScopedTokens adapts the JSON API's scoped tokens to the settings
// pages' Tokens sections (uiserver.ScopedTokens). A refusal comes back as
// a *uiserver.TokenRefusal carrying the API's own message.
type uiScopedTokens struct{ srv *httpapi.Server }

func (t uiScopedTokens) Mint(ctx context.Context, actor *users.User, req uiserver.ScopedTokenRequest) (string, scopedtokens.Token, error) {
	scopes := []string{scopedtokens.ScopeRead}
	if len(req.Branches) > 0 {
		scopes = append(scopes, scopedtokens.ScopePush)
	}
	plain, tok, err := t.srv.MintScopedToken(ctx, actor, httpapi.ScopedTokenRequest{
		Repo: req.Repo, Scopes: scopes, Branches: req.Branches, Name: req.Name, ExpiresIn: req.ExpiresIn,
	})
	return plain, tok, tokenRefusal(err)
}

func (t uiScopedTokens) Revoke(ctx context.Context, actor *users.User, id string) error {
	return tokenRefusal(t.srv.RevokeScopedToken(ctx, actor, id))
}

func (t uiScopedTokens) Of(ctx context.Context, userULID string) ([]scopedtokens.Token, error) {
	return t.srv.ScopedTokensOf(ctx, userULID)
}

func (t uiScopedTokens) OnRepo(ctx context.Context, repoID string) ([]scopedtokens.Token, error) {
	return t.srv.ScopedTokensOnRepo(ctx, repoID)
}

// tokenRefusal turns an API refusal into the ui's; any other error passes
// through.
func tokenRefusal(err error) error {
	var tre *httpapi.TokenRequestError
	if errors.As(err, &tre) {
		return &uiserver.TokenRefusal{Msg: tre.Msg}
	}
	return err
}
