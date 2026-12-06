package httpapi

import (
	"context"
	"errors"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// uiBuilders is the settings page's Builders section over the builders
// API's operations (builders_api.go).
type uiBuilders struct{ srv *Server }

// BuildersService is the settings page's view of a repo's builders
// (uiserver.Options.Builders).
func (s *Server) BuildersService() uiserver.BuildersService { return uiBuilders{s} }

// Kinds is every kind of builder rec can add on this server, in the order
// the form offers them: GitHub Actions, Buildkite, webhook.
func (b uiBuilders) Kinds(rec *registry.Repo) []uiserver.BuilderKind {
	var out []uiserver.BuilderKind
	add := func(ci connect.CI, unavailable string) {
		k := uiserver.BuilderKind{Kind: ci.Kind(), Label: ci.Label(), Unavailable: unavailable,
			TimeoutMinutes: int(integrations.DefaultTimeoutFor(ci.Kind()).Minutes())}
		for _, f := range ci.Setup() {
			k.Fields = append(k.Fields, uiserver.BuilderField{Key: f.Key, Label: f.Label, Help: f.Help, Placeholder: f.Placeholder, Secret: f.Secret})
		}
		out = append(out, k)
	}
	switch {
	case b.srv.workflowRunner() == nil:
		add(b.srv.githubActions(), "This server has no GitHub App to run workflows.")
	case rec == nil || !rec.GitHubLink.Configured():
		add(b.srv.githubActions(), "Link the repository to GitHub first.")
	default:
		add(b.srv.githubActions(), "")
	}
	for _, kind := range []string{checks.KindBuildkite, kindWebhook} {
		if ci, ok := b.srv.ciConnector(kind); ok {
			add(ci, "")
		}
	}
	return out
}

func (b uiBuilders) List(ctx context.Context, rec *registry.Repo) ([]uiserver.Builder, error) {
	list, err := b.srv.Builders(ctx, rec)
	out := make([]uiserver.Builder, 0, len(list))
	for _, v := range list {
		out = append(out, uiserver.Builder{Name: v.Name, Kind: v.Kind, Label: v.Label, Remote: v.Remote, Settings: v.Settings,
			TimeoutMinutes: v.TimeoutMinutes, Broken: v.Status != integrations.StatusActive, StatusDetail: v.StatusDetail,
			Delivery: v.Delivery, DeliveryError: v.DeliveryError, DeliveryAt: v.DeliveryAt, WebhookURL: v.WebhookURL,
			TokenUsedAt: v.TokenUsedAt, UsedBy: v.UsedBy})
	}
	return out, err
}

// PolicyCallsCheck reports whether the base branch's policy.star asks for
// a check by a literal name.
func (b uiBuilders) PolicyCallsCheck(ctx context.Context, rec *registry.Repo) bool {
	return len(b.srv.builderUses(ctx, rec)) > 0
}

// uiBuilderErr is err as the settings page shows it: a refusal keeps its
// message and field.
func uiBuilderErr(err error) error {
	var ce *CIConnectError
	if errors.As(err, &ce) {
		return &uiserver.BuilderError{Message: ce.Message, Field: ce.Field}
	}
	if errors.Is(err, integrations.ErrNotFound) {
		return &uiserver.BuilderError{Message: "This repository has no such builder."}
	}
	return err
}

func (b uiBuilders) Create(ctx context.Context, actor *users.User, rec *registry.Repo, spec uiserver.BuilderSpec) (uiserver.BuilderCreated, error) {
	got, err := b.srv.CreateBuilder(ctx, actor, rec, BuilderSpec{Name: spec.Name, Kind: spec.Kind, Settings: spec.Settings, Timeout: spec.Timeout})
	if err != nil {
		return uiserver.BuilderCreated{}, uiBuilderErr(err)
	}
	return uiserver.BuilderCreated{WebhookSecret: got.WebhookSecret, Token: got.Token}, nil
}

func (b uiBuilders) Update(ctx context.Context, actor *users.User, rec *registry.Repo, name string, u uiserver.BuilderChange) error {
	_, err := b.srv.UpdateBuilder(ctx, actor, rec, name, BuilderUpdate{Timeout: &u.Timeout, Settings: u.Settings})
	return uiBuilderErr(err)
}

func (b uiBuilders) Delete(ctx context.Context, actor *users.User, rec *registry.Repo, name string) error {
	return uiBuilderErr(b.srv.DeleteBuilder(ctx, actor, rec, name))
}

func (b uiBuilders) Test(ctx context.Context, rec *registry.Repo, name string) (int, error) {
	status, err := b.srv.TestBuilder(ctx, rec, name)
	return status, uiBuilderErr(err)
}

// NewToken replaces the builder's token with one of the rights a new
// builder of its kind gets.
func (b uiBuilders) NewToken(ctx context.Context, actor *users.User, rec *registry.Repo, name string) (string, error) {
	in, err := b.srv.RepoBuilder(ctx, rec, name)
	if err != nil {
		return "", uiBuilderErr(err)
	}
	token, err := b.srv.NewCIFetchToken(ctx, actor, rec, in.ID, defaultTokenSpec(in.Kind))
	return token, uiBuilderErr(err)
}

func (b uiBuilders) NewSecret(ctx context.Context, actor *users.User, rec *registry.Repo, name string) (string, error) {
	in, err := b.srv.RepoBuilder(ctx, rec, name)
	if err != nil {
		return "", uiBuilderErr(err)
	}
	if in.Kind == checks.KindGitHub {
		return "", &uiserver.BuilderError{Message: "A GitHub Actions builder has no signing secret."}
	}
	secret, err := b.srv.NewCIWebhookSecret(ctx, actor, rec, in.ID)
	return secret, uiBuilderErr(err)
}
