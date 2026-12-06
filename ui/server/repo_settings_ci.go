package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/ui/views"
)

// ciSection is the CI checks section's anchor and rail key.
const ciSection = "ci-checks"

// CIService is the CI integrations of repos, as the settings page manages
// them (the JSON API's operations, httpapi's ConnectCI and friends).
type CIService interface {
	// Setups is the connect form of every CI service the server can
	// connect, nil for none.
	Setups() []CISetup
	List(ctx context.Context, rec *registry.Repo) ([]CIIntegration, error)
	// Connect checks values with the service and connects it; a refusal
	// is a *CIConnectError.
	Connect(ctx context.Context, actor *users.User, rec *registry.Repo, kind string, values map[string]string) (CIConnected, error)
	Disconnect(ctx context.Context, actor *users.User, rec *registry.Repo, id string) error
	// NewFetchToken replaces the integration's token with one carrying
	// scopes (fetch is always in) and, with the branches scope, branch
	// patterns; a refused spec is a *CIConnectError.
	NewFetchToken(ctx context.Context, actor *users.User, rec *registry.Repo, id string, scopes, branches []string) (string, error)
	// NewWebhookSecret replaces the integration's signing secret.
	NewWebhookSecret(ctx context.Context, actor *users.User, rec *registry.Repo, id string) (string, error)
}

// CISetup is one service's connect form.
type CISetup struct {
	Kind, Label string
	Fields      []CIField
}

// CIField is one connect form field; a Secret one is sealed and never
// shown again.
type CIField struct {
	Key, Label, Help, Placeholder string
	Secret                        bool
}

// CIIntegration is one connected CI service.
type CIIntegration struct {
	ID, Kind, Label, Remote string
	// Checks are the check names it reports.
	Checks                    []string
	Broken                    bool
	StatusDetail, LastEventAt string
	WebhookURL                string
	FetchUsedAt               string
	// TokenScopes and TokenBranches are the current token's rights.
	TokenScopes, TokenBranches []string
	// TokenLapsed and SecretLapsed: whoever made the token, or the signing
	// secret, no longer administers the repo, so it is refused.
	TokenLapsed, SecretLapsed bool
}

// CIConnected is what a connect made, shown once.
type CIConnected struct {
	ID, WebhookSecret, FetchToken string
}

// CIConnectError is a refused connect, with the field at fault.
type CIConnectError struct {
	Message, Field string
}

func (e *CIConnectError) Error() string { return e.Message }

// repoSettingsCI is the CI checks section, nil when the server connects no
// CI service. policy, when read, says which checks are required already.
func (s *Server) repoSettingsCI(ctx context.Context, rec *registry.Repo, policy *reviewpolicy.File) *views.RepoSettingsCI {
	if s.opts.CI == nil || len(s.opts.CI.Setups()) == 0 {
		return nil
	}
	c := &views.RepoSettingsCI{
		Action:    repoSettingsPath(rec.Namespace, rec.Name) + "/ci",
		CloneURL:  strings.TrimRight(s.opts.PublicURL, "/") + "/" + rec.Namespace + "/" + rec.Name + ".git",
		ChecksAPI: strings.TrimRight(s.opts.PublicURL, "/") + "/api/v1/repos/" + rec.Namespace + "/" + rec.Name + "/commits/{sha}/checks",
		Values:    map[string]string{},
	}
	// Under a policy.star the required checks are its check(...) names,
	// which depend on the review: the section points at the script rather
	// than run it.
	script := policy != nil && policy.Script != nil
	if script {
		c.ScriptFileURL = repoBlobURL(rec.Namespace, rec.Name, rec.BaseBranch(), policyscript.Path)
	}
	list, err := s.opts.CI.List(ctx, rec)
	if err != nil {
		log.WarnContext(ctx, "repo settings CI integrations", "repo", rec.QualifiedName(), "err", err)
	}
	now := time.Now()
	connected := map[string]bool{}
	for _, in := range list {
		connected[in.Kind] = true
		v := views.RepoSettingsCIIntegration{ID: in.ID, Kind: in.Kind, Label: in.Label, Remote: in.Remote, Broken: in.Broken,
			StatusDetail: in.StatusDetail, WebhookURL: in.WebhookURL,
			TokenScopes: in.TokenScopes, TokenBranches: strings.Join(in.TokenBranches, ", "),
			TokenLapsed: in.TokenLapsed, SecretLapsed: in.SecretLapsed}
		if t, ok := parseSettingsTime(in.LastEventAt); ok {
			v.LastEvent = settingsAgo(t, now).Text
		}
		if t, ok := parseSettingsTime(in.FetchUsedAt); ok {
			v.FetchTokenUsed = settingsAgo(t, now).Text
		}
		if len(in.Checks) > 0 {
			v.PolicyName = in.Kind + ":" + in.Checks[0]
			v.Required = policy != nil && !script && policyRequires(policy.Checks.Required, in.Kind, in.Checks[0])
		}
		c.Integrations = append(c.Integrations, v)
	}
	for _, st := range s.opts.CI.Setups() {
		if connected[st.Kind] {
			// One pipeline a service on this page; the API connects more.
			continue
		}
		vs := views.RepoSettingsCISetup{Kind: st.Kind, Label: st.Label}
		for _, f := range st.Fields {
			vs.Fields = append(vs.Fields, views.RepoSettingsCIField{Key: f.Key, Label: f.Label, Help: f.Help, Placeholder: f.Placeholder, Secret: f.Secret})
		}
		c.Setups = append(c.Setups, vs)
	}
	return c
}

// policyRequires reports whether required names the check name of kind:
// pinned to it, or unpinned.
func policyRequires(required []string, kind, name string) bool {
	return slices.ContainsFunc(required, func(r string) bool {
		k, n := checks.ParseName(r)
		return n == name && (k == "" || k == kind)
	})
}

// ciRailItem is the CI checks section's rail entry.
func ciRailItem(c *views.RepoSettingsCI) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: ciSection, Label: "CI checks", Status: "Not connected", Tone: views.ToneGray}
	for _, in := range c.Integrations {
		switch {
		case in.Broken:
			return views.SettingsRailItem{Key: ciSection, Label: "CI checks", Status: in.Label + " broken", Tone: views.ToneRed}
		case in.TokenLapsed || in.SecretLapsed:
			return views.SettingsRailItem{Key: ciSection, Label: "CI checks", Status: in.Label + " disabled", Tone: views.ToneRed}
		default:
			it.Status, it.Tone = in.Label+" connected", views.ToneGreen
		}
	}
	return it
}

// ciSettingsAccess is repoAccessManager for the CI section's posts, with
// the form parsed.
func (s *Server) ciSettingsAccess(w http.ResponseWriter, r *http.Request) (*registry.Repo, *users.User, bool) {
	rec, viewer, ok := s.repoAccessManager(w, r)
	if !ok {
		return nil, nil, false
	}
	if s.opts.CI == nil {
		s.renderNotFound(w, r)
		return nil, nil, false
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return nil, nil, false
	}
	return rec, viewer, true
}

// renderCISection answers a CI post: the section itself for htmx, which
// swaps it in place (the only place a new fetch token is shown), else the
// whole settings page at the section.
func (s *Server) renderCISection(w http.ResponseWriter, r *http.Request, rec *registry.Repo, c *views.RepoSettingsCI) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Header.Get("HX-Request") == "true" {
		_ = views.RepoCISection(c).Render(r.Context(), w)
		return
	}
	viewer, csrf, _ := s.currentUser(r)
	data := s.repoSettingsData(r.Context(), rec, viewer, repoPerms(viewer, rec), url.Values{})
	data.CI = c
	_ = views.RepoSettings(data, csrf).Render(r.Context(), w)
}

// ciSectionNow is the section as it stands, with the policy read for the
// required hints.
func (s *Server) ciSectionNow(ctx context.Context, rec *registry.Repo) *views.RepoSettingsCI {
	var policy *reviewpolicy.File
	if f, err := s.policyFileAt(ctx, rec, "refs/heads/"+rec.BaseBranch()); err == nil {
		policy = &f
	}
	c := s.repoSettingsCI(ctx, rec, policy)
	if c == nil {
		c = &views.RepoSettingsCI{Action: repoSettingsPath(rec.Namespace, rec.Name) + "/ci"}
	}
	return c
}

// handleRepoCIConnect serves POST /{ns}/{name}/settings/ci/connect.
func (s *Server) handleRepoCIConnect(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.ciSettingsAccess(w, r)
	if !ok {
		return
	}
	kind := r.FormValue("kind")
	values := map[string]string{}
	for k, v := range r.PostForm {
		if k != "kind" && len(v) > 0 {
			values[k] = v[0]
		}
	}
	got, err := s.opts.CI.Connect(r.Context(), viewer, rec, kind, values)
	if err != nil {
		// The connect may have reached the store; read the record again.
		fresh, _ := s.opts.Repos.Get(r.Context(), rec.Namespace, rec.Name)
		if fresh != nil {
			rec = fresh
		}
		c := s.ciSectionNow(r.Context(), rec)
		c.ErrorKind, c.Error = kind, "Could not connect. Try again."
		var ce *CIConnectError
		if errors.As(err, &ce) {
			c.Error, c.ErrorField = ce.Message, ce.Field
		} else {
			log.WarnContext(r.Context(), "repo settings CI connect", "repo", rec.QualifiedName(), "err", err)
		}
		for _, st := range s.opts.CI.Setups() {
			for _, f := range st.Fields {
				if st.Kind == kind && !f.Secret {
					c.Values[f.Key] = values[f.Key]
				}
			}
		}
		s.renderCISection(w, r, rec, c)
		return
	}
	if fresh, ok := s.opts.Repos.Get(r.Context(), rec.Namespace, rec.Name); ok {
		rec = fresh
	}
	c := s.ciSectionNow(r.Context(), rec)
	c.Revealed = &views.RepoSettingsCIReveal{ID: got.ID, FetchToken: got.FetchToken, WebhookSecret: got.WebhookSecret}
	c.Notice = "Connected. Add the webhook in your CI service, then store the fetch token on your agents."
	s.renderCISection(w, r, rec, c)
}

// handleRepoCIDisconnect serves POST /{ns}/{name}/settings/ci/{id}/disconnect.
func (s *Server) handleRepoCIDisconnect(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.ciSettingsAccess(w, r)
	if !ok {
		return
	}
	notice := "Disconnected."
	if err := s.opts.CI.Disconnect(r.Context(), viewer, rec, chi.URLParam(r, "id")); err != nil {
		log.WarnContext(r.Context(), "repo settings CI disconnect", "repo", rec.QualifiedName(), "err", err)
		notice = ""
	}
	if fresh, ok := s.opts.Repos.Get(r.Context(), rec.Namespace, rec.Name); ok {
		rec = fresh
	}
	c := s.ciSectionNow(r.Context(), rec)
	c.Notice = notice
	s.renderCISection(w, r, rec, c)
}

// handleRepoCIFetchToken serves POST /{ns}/{name}/settings/ci/{id}/fetch-token.
func (s *Server) handleRepoCIFetchToken(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.ciSettingsAccess(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	var branches []string
	for _, b := range strings.Split(r.FormValue("branches"), ",") {
		if b = strings.TrimSpace(b); b != "" {
			branches = append(branches, b)
		}
	}
	token, err := s.opts.CI.NewFetchToken(r.Context(), viewer, rec, id, r.PostForm["scope"], branches)
	c := s.ciSectionNow(r.Context(), rec)
	var ce *CIConnectError
	switch {
	case errors.As(err, &ce):
		c.TokenError, c.TokenErrorID = ce.Message, id
	case err != nil:
		log.WarnContext(r.Context(), "repo settings CI fetch token", "repo", rec.QualifiedName(), "err", err)
		c.TokenError, c.TokenErrorID = "Could not make the token. Try again.", id
	default:
		c.Revealed = &views.RepoSettingsCIReveal{ID: id, FetchToken: token}
	}
	s.renderCISection(w, r, rec, c)
}

// handleRepoCIWebhookSecret serves POST /{ns}/{name}/settings/ci/{id}/webhook-secret.
func (s *Server) handleRepoCIWebhookSecret(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.ciSettingsAccess(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	secret, err := s.opts.CI.NewWebhookSecret(r.Context(), viewer, rec, id)
	c := s.ciSectionNow(r.Context(), rec)
	if err != nil {
		log.WarnContext(r.Context(), "repo settings CI webhook secret", "repo", rec.QualifiedName(), "err", err)
		c.SecretError, c.SecretErrorID = "Could not make the secret. Try again.", id
	} else {
		c.Notice = "Made a new signing secret. Paste it into your CI service."
		c.Revealed = &views.RepoSettingsCIReveal{ID: id, WebhookSecret: secret}
	}
	s.renderCISection(w, r, rec, c)
}
