package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Builders (docs/design/2026-12-05-policy-star-checks.md, decision 6): a
// repo's named runners, which policy.star's check(by = ...) refers to. A
// builder is a CI integration with a name and a timeout
// (internal/server/integrations), of kind github (a workflow the GitHub
// App dispatches), buildkite (a pipeline) or webhook (a URL). The API is
// for repo owners (PermAdmin), audited like the integrations API:
//
//	GET    /api/v1/repos/{ns}/{name}/builders
//	POST   /api/v1/repos/{ns}/{name}/builders            {"name": "gha", "kind": "github", "settings": {"workflow": "ci.yml"}, "timeout_minutes": 60}
//	PATCH  /api/v1/repos/{ns}/{name}/builders/{builder}  {"settings": {...}, "timeout_minutes": 30}
//	DELETE /api/v1/repos/{ns}/{name}/builders/{builder}
//	POST   /api/v1/repos/{ns}/{name}/builders/{builder}/test  (webhook builders: a signed test delivery)
//
// Creating one answers its signing secret (buildkite, webhook) and its
// token, the only time they are shown; the integrations API's
// webhook_secret and fetch_token make new ones by the builder's id. A
// builder's name never changes, since policy.star refers to builders by
// name: renaming one is deleting it and adding another.
func (s *Server) registerBuilderRoutes(r chi.Router) {
	r.With(s.requireAuthPerm(authz.PermAdmin)).Get("/builders", s.handleBuildersList)
	r.With(s.requireAuthPerm(authz.PermAdmin)).Post("/builders", s.handleBuildersCreate)
	r.With(s.requireAuthPerm(authz.PermAdmin)).Patch("/builders/{builder}", s.handleBuildersUpdate)
	r.With(s.requireAuthPerm(authz.PermAdmin)).Delete("/builders/{builder}", s.handleBuildersDelete)
	r.With(s.requireAuthPerm(authz.PermAdmin)).Post("/builders/{builder}/test", s.handleBuildersTest)
}

// builderConnector is the connector a builder of kind runs on: the
// server's CI connectors, and GitHub Actions through the GitHub App, which
// is not one of them (it also runs through the mirror for today's
// [checks] dispatch).
func (s *Server) builderConnector(kind string) (connect.CI, bool) {
	if kind == checks.KindGitHub {
		return s.githubActions(), true
	}
	return s.ciConnector(kind)
}

// hasOwnWebhook reports whether a builder of kind delivers results to its
// own GitStack webhook (/hooks/{kind}/{id}), verified with its signing
// secret: Buildkite. A webhook builder reports through the checks API,
// and GitHub through the App's one webhook.
func hasOwnWebhook(kind string) bool { return kind != kindWebhook && kind != checks.KindGitHub }

// BuilderSpec is a builder to create.
type BuilderSpec struct {
	Name string
	Kind string
	// Settings are the connector's setup fields (connect.Field), secret
	// ones included.
	Settings map[string]string
	// Timeout is zero for integrations.DefaultTimeoutFor the kind.
	Timeout time.Duration
}

// CreatedBuilder is a builder just created: what its owner pastes into the
// service, shown only now.
type CreatedBuilder struct {
	Builder BuilderView
	// WebhookSecret is "" for a GitHub builder, which needs none.
	WebhookSecret string
	Token         string
}

// BuilderView is one builder as the API shows it to an owner: never its
// secrets nor its token.
type BuilderView struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Kind           string            `json:"kind"`
	Label          string            `json:"label"`
	Remote         string            `json:"remote"`
	Settings       map[string]string `json:"settings"`
	TimeoutMinutes int               `json:"timeout_minutes"`
	Status         string            `json:"status"`
	StatusDetail   string            `json:"status_detail,omitempty"`
	// Delivery is how GitStack's requests to the builder went: ok,
	// no_deliveries or last_delivery_failed (with DeliveryError and
	// DeliveryAt). Integration tokens never expire, so no status says a
	// token did.
	Delivery      string   `json:"delivery"`
	DeliveryError string   `json:"delivery_error,omitempty"`
	DeliveryAt    string   `json:"delivery_at,omitempty"`
	LastEventAt   string   `json:"last_event_at,omitempty"`
	WebhookURL    string   `json:"webhook_url,omitempty"`
	TokenAt       string   `json:"token_created_at,omitempty"`
	TokenUsedAt   string   `json:"token_last_used_at,omitempty"`
	TokenScopes   []string `json:"token_scopes,omitempty"`
	// UsedBy is the checks the base branch's policy.star asks this
	// builder for (check(name, by = ...) with literal names, and the
	// checks with no by when it is the repo's only builder), so a delete
	// can say what it leaves without a runner.
	UsedBy    []string `json:"used_by"`
	CreatedAt string   `json:"created_at"`
}

// A builder's delivery statuses (BuilderView.Delivery).
const (
	deliveryOK     = "ok"
	deliveryNone   = "no_deliveries"
	deliveryFailed = "last_delivery_failed"
)

// builderView is in as an owner sees it.
func (s *Server) builderView(ctx context.Context, ci connect.CI, in integrations.Integration) BuilderView {
	timeout := in.Timeout
	if timeout == 0 {
		timeout = integrations.DefaultTimeoutFor(in.Kind)
	}
	v := BuilderView{ID: in.ID, Name: in.Name, Kind: in.Kind, Label: ci.Label(), Remote: in.RemoteID, Settings: in.Settings,
		TimeoutMinutes: int(timeout / time.Minute), Status: in.Status, StatusDetail: in.StatusDetail, LastEventAt: in.LastEventAt,
		CreatedAt: in.CreatedAt}
	if v.Settings == nil {
		v.Settings = map[string]string{}
	}
	v.UsedBy = []string{}
	if hasOwnWebhook(in.Kind) {
		v.WebhookURL = s.ciWebhookURL(in)
	}
	v.Delivery = deliveryNone
	if s.ciRequests != nil {
		if d, ok, err := s.ciRequests.LastDelivery(ctx, in.ID); err == nil && ok {
			v.Delivery, v.DeliveryAt = deliveryOK, d.At.UTC().Format(time.RFC3339)
			if d.Failed {
				v.Delivery, v.DeliveryError = deliveryFailed, d.Error
			}
		}
	}
	if tok, ok, err := s.integrations.TokenOf(ctx, in.ID, integrations.TokenFetch); err == nil && ok {
		v.TokenAt, v.TokenUsedAt, v.TokenScopes = tok.CreatedAt, tok.LastUsedAt, tok.Scopes
	}
	return v
}

// Builders is rec's builders, oldest first, as an owner sees them. A
// builder whose kind this server has no connector for is left out.
func (s *Server) Builders(ctx context.Context, rec *registry.Repo) ([]BuilderView, error) {
	if s.integrations == nil || rec == nil {
		return nil, nil
	}
	all, err := s.integrations.Builders(ctx, rec.ID)
	if err != nil {
		return nil, err
	}
	out := make([]BuilderView, 0, len(all))
	uses := s.builderUses(ctx, rec)
	for _, in := range all {
		if ci, ok := s.builderConnector(in.Kind); ok {
			v := s.builderView(ctx, ci, in)
			names := uses[in.Name]
			if len(all) == 1 {
				// The only builder runs the checks that name none.
				names = append(slices.Clone(names), uses[noBuilder]...)
				slices.Sort(names)
				names = slices.Compact(names)
			}
			if names != nil {
				v.UsedBy = names
			}
			out = append(out, v)
		}
	}
	return out, nil
}

// RepoBuilder is rec's builder named name, ErrNotFound when it has none.
func (s *Server) RepoBuilder(ctx context.Context, rec *registry.Repo, name string) (integrations.Integration, error) {
	if s.integrations == nil || rec == nil {
		return integrations.Integration{}, integrations.ErrNotFound
	}
	in, ok, err := s.integrations.Builder(ctx, rec.ID, name)
	if err != nil {
		return integrations.Integration{}, err
	}
	if !ok {
		return integrations.Integration{}, integrations.ErrNotFound
	}
	return in, nil
}

// builderErr is a refusal as the API answers it.
func builderErr(status int, code, msg, field string) *CIConnectError {
	return &CIConnectError{Status: status, Code: code, Message: msg, Field: field}
}

// checkBuilderFields refuses a name or timeout GitStack does not take.
func checkBuilderFields(name string, timeout time.Duration) error {
	if !integrations.ValidName(name) {
		return builderErr(422, "invalid_name", "A builder's name is 1 to 32 lowercase letters, digits, '-' and '_'.", "name")
	}
	if timeout != 0 && !integrations.ValidTimeout(timeout) {
		return builderErr(422, "invalid_timeout", "A builder's timeout is 1 minute to 24 hours.", "timeout_minutes")
	}
	return nil
}

// validateBuilder checks a builder's settings with its connector, and
// answers the settings and secrets it stores and its remote id. A GitHub
// builder needs the repo's GitHub link, through which the App dispatches
// its workflow.
func validateBuilder(ctx context.Context, ci connect.CI, rec *registry.Repo, values map[string]string) (connect.Validated, map[string]string, error) {
	if ci.Kind() == checks.KindGitHub && !rec.GitHubLink.Configured() {
		return connect.Validated{}, nil, builderErr(422, "no_github_link", "A GitHub Actions builder needs the repository linked to GitHub.", "")
	}
	settings, secrets := map[string]string{}, map[string]string{}
	for _, f := range ci.Setup() {
		if f.Secret {
			secrets[f.Key] = strings.TrimSpace(values[f.Key])
		} else {
			settings[f.Key] = strings.TrimSpace(values[f.Key])
		}
	}
	v, err := ci.Validate(ctx, settings, secrets)
	if err != nil {
		var ce *connect.Error
		if errors.As(err, &ce) {
			return connect.Validated{}, nil, builderErr(422, "invalid_settings", ce.Message, ce.Field)
		}
		return connect.Validated{}, nil, builderErr(502, "service_unreachable", ci.Label()+" did not answer. Try again.", "")
	}
	return v, secrets, nil
}

// CreateBuilder adds a builder to rec: its connector checks the settings
// first, then it is stored with its secrets sealed, a signing secret
// (except for GitHub, which needs none) and a token made, and the change
// audited. The token can fetch and, for GitHub and webhook builders, post
// checks with labels and findings. The caller is a repo owner (the routes
// check).
func (s *Server) CreateBuilder(ctx context.Context, actor *users.User, rec *registry.Repo, spec BuilderSpec) (CreatedBuilder, error) {
	ci, ok := s.builderConnector(spec.Kind)
	if !ok || s.integrations == nil {
		return CreatedBuilder{}, builderErr(422, "unknown_kind", "This server has no builder of kind "+spec.Kind+".", "kind")
	}
	if err := checkBuilderFields(spec.Name, spec.Timeout); err != nil {
		return CreatedBuilder{}, err
	}
	v, secrets, err := validateBuilder(ctx, ci, rec, spec.Settings)
	if err != nil {
		return CreatedBuilder{}, err
	}
	hookSecret := ""
	if spec.Kind != checks.KindGitHub {
		if hookSecret, err = auth.NewToken(); err != nil {
			return CreatedBuilder{}, err
		}
		secrets[connect.WebhookSecret] = hookSecret
	}
	in, err := s.integrations.Create(ctx, integrations.Integration{
		RepoID: rec.ID, Kind: spec.Kind, Job: integrations.JobCI, RemoteID: v.RemoteID, Name: spec.Name, Timeout: spec.Timeout,
		Settings: v.Settings, Secrets: secrets, CreatedBy: actor.ULID,
	})
	switch {
	case errors.Is(err, integrations.ErrNameTaken):
		return CreatedBuilder{}, builderErr(409, "name_taken", "This repository already has a builder named "+spec.Name+".", "name")
	case errors.Is(err, integrations.ErrDuplicate):
		return CreatedBuilder{}, builderErr(409, "already_connected", "This repository already has a builder for "+v.RemoteID+".", "")
	case err != nil:
		return CreatedBuilder{}, err
	}
	token, _, err := s.integrations.NewToken(ctx, in.ID, integrations.TokenFetch, actor.ULID, defaultTokenSpec(spec.Kind))
	if err != nil {
		return CreatedBuilder{}, err
	}
	s.RecordAuditAs(ctx, actor.ULID, "builder.create", "repo", rec.ID, map[string]any{
		"repo": rec.QualifiedName(), "integration": in.ID, "name": in.Name, "kind": in.Kind, "remote": in.RemoteID,
		"timeout_minutes": int(in.Timeout / time.Minute)})
	return CreatedBuilder{Builder: s.builderView(ctx, ci, in), WebhookSecret: hookSecret, Token: token}, nil
}

// BuilderUpdate is what an owner changes on a builder; nil fields stay.
type BuilderUpdate struct {
	// Name, when set, must be the builder's own: a builder is never
	// renamed (errRenameBuilder).
	Name    *string
	Timeout *time.Duration
	// Settings, when set, are the connector's setup fields again, checked
	// with the service; a secret field left empty keeps its secret.
	Settings map[string]string
}

// errRenameBuilder refuses a new name for a builder: policy.star names
// builders in check(by = ...), so a rename would leave its checks with
// nothing to run them.
var errRenameBuilder = builderErr(422, "rename_refused",
	"A builder's name can't be changed, since policy.star refers to it. To rename one, remove it and add it again.", "name")

// UpdateBuilder changes rec's builder named name: its timeout and its
// settings (validated again by its connector), audited. Settings that
// differ from the stored ones are new credentials (a token, URL or
// workflow), so they clear a broken builder's status. Its name never
// changes (errRenameBuilder).
func (s *Server) UpdateBuilder(ctx context.Context, actor *users.User, rec *registry.Repo, name string, u BuilderUpdate) (BuilderView, error) {
	in, err := s.RepoBuilder(ctx, rec, name)
	if err != nil {
		return BuilderView{}, err
	}
	ci, ok := s.builderConnector(in.Kind)
	if !ok {
		return BuilderView{}, builderErr(422, "unknown_kind", "This server has no builder of kind "+in.Kind+".", "kind")
	}
	if u.Name != nil && *u.Name != in.Name {
		return BuilderView{}, errRenameBuilder
	}
	timeout := in.Timeout
	if u.Timeout != nil {
		timeout = *u.Timeout
	}
	if err := checkBuilderFields(in.Name, timeout); err != nil {
		return BuilderView{}, err
	}
	changed := map[string]any{}
	if u.Settings != nil {
		// A secret field left out keeps the secret it has.
		values := map[string]string{}
		for k, v := range in.Settings {
			values[k] = v
		}
		for _, f := range ci.Setup() {
			if f.Secret {
				values[f.Key] = in.Secrets[f.Key]
			}
		}
		for k, v := range u.Settings {
			if strings.TrimSpace(v) != "" || !isSecretField(ci, k) {
				values[k] = v
			}
		}
		v, secrets, err := validateBuilder(ctx, ci, rec, values)
		if err != nil {
			return BuilderView{}, err
		}
		// A GitHub builder its repo's unlinking broke works again once
		// it validates: the repo is linked again.
		newCreds := v.RemoteID != in.RemoteID || !maps.Equal(v.Settings, in.Settings) ||
			(in.Kind == checks.KindGitHub && in.StatusDetail == unlinkedDetail)
		for k, sec := range secrets {
			newCreds = newCreds || sec != in.Secrets[k]
		}
		if err := s.integrations.SetConfig(ctx, in.ID, v.Settings, v.RemoteID); errors.Is(err, integrations.ErrDuplicate) {
			return BuilderView{}, builderErr(409, "already_connected", "This repository already has a builder for "+v.RemoteID+".", "")
		} else if err != nil {
			return BuilderView{}, err
		}
		if len(secrets) > 0 {
			for k, v := range secrets {
				in.Secrets[k] = v
			}
			if err := s.integrations.SetSecrets(ctx, in.ID, in.Secrets, actor.ULID); err != nil {
				return BuilderView{}, err
			}
		}
		changed["remote"] = v.RemoteID
		if newCreds {
			if err := s.clearBroken(ctx, in); err != nil {
				return BuilderView{}, err
			}
		}
	}
	if timeout != in.Timeout {
		if err := s.integrations.SetBuilder(ctx, in.ID, in.Name, timeout); err != nil {
			return BuilderView{}, err
		}
		changed["timeout_minutes"] = int(timeout / time.Minute)
	}
	got, ok, err := s.integrations.Get(ctx, in.ID)
	if err != nil {
		return BuilderView{}, err
	}
	if !ok {
		return BuilderView{}, integrations.ErrNotFound
	}
	if len(changed) > 0 {
		changed["repo"], changed["integration"], changed["name"] = rec.QualifiedName(), in.ID, in.Name
		s.RecordAuditAs(ctx, actor.ULID, "builder.update", "repo", rec.ID, changed)
	}
	return s.builderView(ctx, ci, got), nil
}

// isSecretField reports whether key is one of ci's secret setup fields.
func isSecretField(ci connect.CI, key string) bool {
	for _, f := range ci.Setup() {
		if f.Key == key {
			return f.Secret
		}
	}
	return false
}

// DeleteBuilder removes rec's builder named name with its tokens, its
// checks, its check requests and its findings' dismissals, audited.
func (s *Server) DeleteBuilder(ctx context.Context, actor *users.User, rec *registry.Repo, name string) error {
	in, err := s.RepoBuilder(ctx, rec, name)
	if err != nil {
		return err
	}
	if err := s.integrations.Delete(ctx, in.ID); err != nil {
		return err
	}
	s.RecordAuditAs(ctx, actor.ULID, "builder.delete", "repo", rec.ID, map[string]any{
		"repo": rec.QualifiedName(), "integration": in.ID, "name": in.Name, "kind": in.Kind, "remote": in.RemoteID})
	return nil
}

// builderBody is the create and update body.
type builderBody struct {
	Name           *string           `json:"name"`
	Kind           string            `json:"kind"`
	Settings       map[string]string `json:"settings"`
	TimeoutMinutes *int              `json:"timeout_minutes"`
}

func (s *Server) handleBuildersList(w http.ResponseWriter, r *http.Request) {
	list, err := s.Builders(r.Context(), ctxRepo(r))
	if err != nil {
		writeInternalErr(r.Context(), w, "builders_read", err)
		return
	}
	if list == nil {
		list = []BuilderView{}
	}
	writeJSON(w, 200, map[string]any{"builders": list})
}

// writeBuilderErr answers err from the builder functions.
func writeBuilderErr(w http.ResponseWriter, r *http.Request, err error) {
	var ce *CIConnectError
	switch {
	case errors.As(err, &ce):
		details := map[string]any{}
		if ce.Field != "" {
			details["field"] = ce.Field
		}
		writeErrDetails(w, ce.Status, ce.Code, ce.Message, details)
	case errors.Is(err, integrations.ErrNotFound):
		writeErr(w, 404, "not_found", "no such builder")
	default:
		writeInternalErr(r.Context(), w, "builder", err)
	}
}

func (s *Server) handleBuildersCreate(w http.ResponseWriter, r *http.Request) {
	var req builderBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || req.Kind == "" || req.Name == nil {
		writeErr(w, 400, "bad_request", `body must be {"name": "...", "kind": "github|buildkite|webhook", "settings": {...}, "timeout_minutes": 60}`)
		return
	}
	spec := BuilderSpec{Name: strings.TrimSpace(*req.Name), Kind: req.Kind, Settings: req.Settings}
	if req.TimeoutMinutes != nil {
		spec.Timeout = time.Duration(*req.TimeoutMinutes) * time.Minute
		if spec.Timeout == 0 {
			spec.Timeout = -1 // zero minutes is refused, not the default
		}
	}
	got, err := s.CreateBuilder(r.Context(), ctxUser(r), ctxRepo(r), spec)
	if err != nil {
		writeBuilderErr(w, r, err)
		return
	}
	body := map[string]any{"builder": got.Builder, "token": got.Token}
	if got.WebhookSecret != "" {
		body["webhook_secret"] = got.WebhookSecret
	}
	writeJSON(w, 201, body)
}

func (s *Server) handleBuildersUpdate(w http.ResponseWriter, r *http.Request) {
	var req builderBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || req.Kind != "" {
		writeErr(w, 400, "bad_request", `body must be {"settings": {...}, "timeout_minutes": 60}; a builder's kind never changes`)
		return
	}
	var u BuilderUpdate
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		u.Name = &n
	}
	if req.TimeoutMinutes != nil {
		d := time.Duration(*req.TimeoutMinutes) * time.Minute
		if d == 0 {
			d = -1 // zero minutes is refused, not the default
		}
		u.Timeout = &d
	}
	u.Settings = req.Settings
	got, err := s.UpdateBuilder(r.Context(), ctxUser(r), ctxRepo(r), chi.URLParam(r, "builder"), u)
	if err != nil {
		writeBuilderErr(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"builder": got})
}

func (s *Server) handleBuildersDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.DeleteBuilder(r.Context(), ctxUser(r), ctxRepo(r), chi.URLParam(r, "builder")); err != nil {
		writeBuilderErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// builderTester sends a webhook builder a test delivery (webhook.CI).
type builderTester interface {
	Test(ctx context.Context, in connect.Integration, delivery string) (int, error)
}

// TestBuilder sends rec's webhook builder named name a signed test
// delivery (event "test") and answers the status its URL answered, or why
// it could not be reached. A builder of any other kind is refused.
func (s *Server) TestBuilder(ctx context.Context, rec *registry.Repo, name string) (int, error) {
	in, err := s.RepoBuilder(ctx, rec, name)
	if err != nil {
		return 0, err
	}
	ci, _ := s.ciConnector(in.Kind)
	tester, ok := ci.(builderTester)
	if in.Kind != kindWebhook || !ok {
		return 0, builderErr(422, "not_testable", "Only a webhook builder takes a test delivery.", "")
	}
	delivery, err := ulid.New()
	if err != nil {
		return 0, err
	}
	return tester.Test(ctx, connectIntegration(*rec, in), delivery)
}

func (s *Server) handleBuildersTest(w http.ResponseWriter, r *http.Request) {
	status, err := s.TestBuilder(r.Context(), ctxRepo(r), chi.URLParam(r, "builder"))
	var ce *CIConnectError
	switch {
	case errors.As(err, &ce), errors.Is(err, integrations.ErrNotFound):
		writeBuilderErr(w, r, err)
	case err != nil:
		writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error()})
	default:
		writeJSON(w, 200, map[string]any{"ok": status/100 == 2, "status": status})
	}
}
