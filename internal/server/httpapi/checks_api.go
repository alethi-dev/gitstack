package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// The checks API (docs/design/2026-10-03-connectors.md, CI without GitHub
// Actions, item 2): POST /api/v1/repos/{ns}/{name}/commits/{sha}/checks
// with an integration token that has the checks scope,
//
//	{"name": "test", "outcome": "pass", "url": "...", "external_id": "...", "summary": "..."}
//
// records one check on the commit for the token's integration. The
// integration and its kind come from the token, never the body, so a
// policy name pinned to a kind (webhook:test) can only be met by an
// integration of that kind. outcome is running, pass, fail, cancelled or
// skipped.
//
// A webhook integration's check counts only on a commit GitStack sent it
// a build request for (409 otherwise), so a builder reports on the builds
// GitStack asked for and nothing else gates a land.

// Limits on a reported check.
const (
	maxCheckName    = 100
	maxCheckSummary = 300
	maxCheckURL     = 2000
)

func (s *Server) registerChecksAPIRoutes(r chi.Router) {
	r.With(s.requireIntegrationScope(integrations.ScopeChecks)).Post("/commits/{sha}/checks", s.handleChecksAPI)
	r.With(s.requirePerm(authz.PermRead)).Get("/commits/{sha}/checks", s.handleCommitChecks)
}

func (s *Server) handleChecksAPI(w http.ResponseWriter, r *http.Request) {
	sha := chi.URLParam(r, "sha")
	var req struct {
		Name       string `json:"name"`
		Outcome    string `json:"outcome"`
		URL        string `json:"url"`
		ExternalID string `json:"external_id"`
		Summary    string `json:"summary"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", `body must be {"name": "...", "outcome": "pass|fail|running|cancelled|skipped", ...}`)
		return
	}
	name := strings.TrimSpace(req.Name)
	switch outcome := checks.Outcome(req.Outcome); {
	case name == "" || utf8.RuneCountInString(name) > maxCheckName || strings.ContainsAny(name, "\n\r"):
		writeErr(w, 422, "invalid_check", "name must be one line of at most 100 characters")
	case outcome != checks.OutcomeRunning && outcome != checks.OutcomePass && outcome != checks.OutcomeFail &&
		outcome != checks.OutcomeCancelled && outcome != checks.OutcomeSkipped:
		writeErr(w, 422, "invalid_check", "outcome must be running, pass, fail, cancelled or skipped")
	case req.URL != "" && !webURL(req.URL):
		writeErr(w, 422, "invalid_check", "url must be an http or https URL")
	case utf8.RuneCountInString(req.Summary) > maxCheckSummary || len(req.ExternalID) > 200:
		writeErr(w, 422, "invalid_check", "summary is at most 300 characters and external_id 200")
	default:
		rec := ctxRepo(r)
		p, _ := principalOf(r, rec)
		in, ok, err := s.integrations.Get(r.Context(), p.IntegrationID)
		if err != nil || !ok {
			writeErr(w, 403, "forbidden", "the token's integration is gone")
			return
		}
		// A commit GitStack sent a build request for is in the repo: the
		// request came from a ref move or a review tip. So a webhook
		// builder's check costs one indexed read, and the git read that
		// tells a missing commit (404) from one never asked about (409)
		// runs only when that read says no. Any other integration's
		// check reads git once.
		sent := false
		if in.Kind == kindWebhook && s.ciRequests != nil {
			if sent, err = s.ciRequests.Sent(r.Context(), in.ID, sha); err != nil {
				writeInternalErr(r.Context(), w, "checks_api", err)
				return
			}
		}
		if !sent {
			found, err := s.commitInRepo(r.Context(), rec, sha)
			switch {
			case err != nil:
				writeInternalErr(r.Context(), w, "checks_api", err)
				return
			case !found:
				writeErr(w, 404, "unknown_commit", "this repository has no commit "+sha)
				return
			case in.Kind == kindWebhook && s.ciRequests != nil:
				writeErr(w, 409, "not_requested", "GitStack has not sent this integration a build request for this commit, so it takes no check on it")
				return
			}
		}
		u := connect.CheckUpdate{CommitSHA: sha, CheckName: name, Outcome: outcome, URL: req.URL, ExternalID: req.ExternalID,
			UpdatedAt: checks.Stamp(time.Now())}
		if outcome == checks.OutcomeRunning {
			u.StartedAt = u.UpdatedAt
		} else {
			u.CompletedAt = u.UpdatedAt
		}
		s.recordCheckSummary(r.Context(), *rec, in, u, strings.TrimSpace(req.Summary))
		if err := s.integrations.NoteEvent(r.Context(), in.ID); err != nil {
			writeInternalErr(r.Context(), w, "integration_event", err)
			return
		}
		writeJSON(w, 201, map[string]any{"sha": sha, "name": name, "outcome": outcome, "kind": in.Kind, "integration": in.ID})
	}
}

// commitInRepo reports whether sha names a commit of rec.
func (s *Server) commitInRepo(ctx context.Context, rec *registry.Repo, sha string) (bool, error) {
	cs, err := s.git.Commits(ctx, rec.RepoID(), []string{sha})
	if err != nil {
		return false, err
	}
	return len(cs) == 1 && cs[0].SHA != "", nil
}

// webURL reports whether raw is an absolute http or https URL.
func webURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && len(raw) <= maxCheckURL
}
