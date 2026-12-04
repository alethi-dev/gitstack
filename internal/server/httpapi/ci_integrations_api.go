package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
)

// The CI integrations API, for repo owners (PermAdmin): the same
// operations as the repo settings page's CI checks section.
//
//	GET    /api/v1/repos/{ns}/{name}/integrations
//	POST   /api/v1/repos/{ns}/{name}/integrations            {"kind":"buildkite","settings":{...}}
//	DELETE /api/v1/repos/{ns}/{name}/integrations/{id}
//	POST   /api/v1/repos/{ns}/{name}/integrations/{id}/fetch_token  {"scopes": [...], "branches": [...]}
//	POST   /api/v1/repos/{ns}/{name}/integrations/{id}/webhook_secret
func (s *Server) registerIntegrationRoutes(r chi.Router) {
	r.With(s.requireAuthPerm(authz.PermAdmin)).Get("/integrations", s.handleIntegrationsList)
	r.With(s.requireAuthPerm(authz.PermAdmin)).Post("/integrations", s.handleIntegrationsCreate)
	r.With(s.requireAuthPerm(authz.PermAdmin)).Delete("/integrations/{id}", s.handleIntegrationsDelete)
	r.With(s.requireAuthPerm(authz.PermAdmin)).Post("/integrations/{id}/fetch_token", s.handleIntegrationsFetchToken)
	r.With(s.requireAuthPerm(authz.PermAdmin)).Post("/integrations/{id}/webhook_secret", s.handleIntegrationsWebhookSecret)
}

func (s *Server) handleIntegrationsList(w http.ResponseWriter, r *http.Request) {
	list, err := s.CIIntegrations(r.Context(), ctxRepo(r))
	if err != nil {
		writeInternalErr(r.Context(), w, "integrations_read", err)
		return
	}
	if list == nil {
		list = []CIIntegrationView{}
	}
	writeJSON(w, 200, map[string]any{"integrations": list})
}

func (s *Server) handleIntegrationsCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind     string            `json:"kind"`
		Settings map[string]string `json:"settings"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || req.Kind == "" {
		writeErr(w, 400, "bad_request", `body must be {"kind": "...", "settings": {...}}`)
		return
	}
	got, err := s.ConnectCI(r.Context(), ctxUser(r), ctxRepo(r), req.Kind, req.Settings)
	var ce *CIConnectError
	switch {
	case errors.As(err, &ce):
		details := map[string]any{}
		if ce.Field != "" {
			details["field"] = ce.Field
		}
		writeErrDetails(w, ce.Status, ce.Code, ce.Message, details)
		return
	case err != nil:
		writeInternalErr(r.Context(), w, "integration_create", err)
		return
	}
	writeJSON(w, 201, map[string]any{
		"id": got.Integration.ID, "kind": got.Integration.Kind, "remote": got.Integration.RemoteID,
		"webhook_url": got.WebhookURL, "webhook_secret": got.WebhookSecret, "fetch_token": got.FetchToken,
	})
}

func (s *Server) handleIntegrationsDelete(w http.ResponseWriter, r *http.Request) {
	err := s.DisconnectCI(r.Context(), ctxUser(r), ctxRepo(r), chi.URLParam(r, "id"))
	switch {
	case errors.Is(err, integrations.ErrNotFound):
		writeErr(w, 404, "not_found", "no such integration")
	case err != nil:
		writeInternalErr(r.Context(), w, "integration_delete", err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) handleIntegrationsFetchToken(w http.ResponseWriter, r *http.Request) {
	// The body names the new token's rights; none (or an empty body) is
	// fetch only.
	var spec integrations.TokenSpec
	if r.ContentLength != 0 {
		var req struct {
			Scopes   []string `json:"scopes"`
			Branches []string `json:"branches"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
			writeErr(w, 400, "bad_request", `body must be {"scopes": [...], "branches": [...]}`)
			return
		}
		spec = integrations.TokenSpec{Scopes: req.Scopes, Branches: req.Branches}
	}
	token, err := s.NewCIFetchToken(r.Context(), ctxUser(r), ctxRepo(r), chi.URLParam(r, "id"), spec)
	var bad *ErrTokenSpec
	switch {
	case errors.As(err, &bad):
		writeErr(w, 422, "invalid_scopes", bad.Error())
	case errors.Is(err, integrations.ErrNotFound):
		writeErr(w, 404, "not_found", "no such integration")
	case err != nil:
		writeInternalErr(r.Context(), w, "integration_token", err)
	default:
		writeJSON(w, 200, map[string]any{"fetch_token": token})
	}
}

func (s *Server) handleIntegrationsWebhookSecret(w http.ResponseWriter, r *http.Request) {
	secret, err := s.NewCIWebhookSecret(r.Context(), ctxUser(r), ctxRepo(r), chi.URLParam(r, "id"))
	switch {
	case errors.Is(err, integrations.ErrNotFound):
		writeErr(w, 404, "not_found", "no such integration")
	case err != nil:
		writeInternalErr(r.Context(), w, "integration_secret", err)
	default:
		writeJSON(w, 200, map[string]any{"webhook_secret": secret})
	}
}
