package httpapi

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// uiCI is the settings page's CI checks section over the JSON API's
// operations.
type uiCI struct{ srv *Server }

// CIService is the settings page's view of the CI integrations
// (uiserver.Options.CI).
func (s *Server) CIService() uiserver.CIService { return uiCI{s} }

// Setups is every CI connector a repo can connect on this server, by label.
func (c uiCI) Setups() []uiserver.CISetup {
	var out []uiserver.CISetup
	for kind, ci := range c.srv.ciConnectors {
		s := uiserver.CISetup{Kind: kind, Label: ci.Label()}
		for _, f := range ci.Setup() {
			s.Fields = append(s.Fields, uiserver.CIField{Key: f.Key, Label: f.Label, Help: f.Help, Placeholder: f.Placeholder, Secret: f.Secret})
		}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b uiserver.CISetup) int { return strings.Compare(a.Label, b.Label) })
	return out
}

func (c uiCI) List(ctx context.Context, rec *registry.Repo) ([]uiserver.CIIntegration, error) {
	list, err := c.srv.CIIntegrations(ctx, rec)
	out := make([]uiserver.CIIntegration, 0, len(list))
	for _, in := range list {
		out = append(out, uiserver.CIIntegration{ID: in.ID, Kind: in.Kind, Label: in.Label, Remote: in.Remote, Checks: in.Checks,
			Broken: in.Status != "active", StatusDetail: in.StatusDetail, LastEventAt: in.LastEventAt,
			WebhookURL: in.WebhookURL, FetchUsedAt: in.FetchUsedAt,
			TokenScopes: in.TokenScopes, TokenBranches: in.TokenBranches,
			TokenLapsed: in.TokenCreatorNotAdmin, SecretLapsed: in.SecretCreatorNotAdmin})
	}
	return out, err
}

func (c uiCI) Connect(ctx context.Context, actor *users.User, rec *registry.Repo, kind string, values map[string]string) (uiserver.CIConnected, error) {
	got, err := c.srv.ConnectCI(ctx, actor, rec, kind, values)
	var ce *CIConnectError
	if errors.As(err, &ce) {
		return uiserver.CIConnected{}, &uiserver.CIConnectError{Message: ce.Message, Field: ce.Field}
	}
	if err != nil {
		return uiserver.CIConnected{}, err
	}
	return uiserver.CIConnected{ID: got.Integration.ID, WebhookSecret: got.WebhookSecret, FetchToken: got.FetchToken}, nil
}

func (c uiCI) Disconnect(ctx context.Context, actor *users.User, rec *registry.Repo, id string) error {
	return c.srv.DisconnectCI(ctx, actor, rec, id)
}

func (c uiCI) NewFetchToken(ctx context.Context, actor *users.User, rec *registry.Repo, id string, scopes, branches []string) (string, error) {
	token, err := c.srv.NewCIFetchToken(ctx, actor, rec, id, integrations.TokenSpec{Scopes: scopes, Branches: branches})
	var bad *ErrTokenSpec
	if errors.As(err, &bad) {
		return "", &uiserver.CIConnectError{Message: bad.Error()}
	}
	return token, err
}

func (c uiCI) NewWebhookSecret(ctx context.Context, actor *users.User, rec *registry.Repo, id string) (string, error) {
	return c.srv.NewCIWebhookSecret(ctx, actor, rec, id)
}
