package httpapi

import (
	"context"
	"encoding/json"
	"errors"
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
//
// A report that names a check request (docs/design/2026-12-05-policy-star-checks.md,
// Request and result) answers it, and may carry labels and findings:
//
//	{"request": "01J...", "name": "triage", "outcome": "pass", "labels": ["docs-only"],
//	 "findings": [{"key": "...", "severity": "high", "path": "db/query.go", "line": 42, "message": "...", "detail": "..."}]}
//
// A GitHub builder's workflow posts with its run's GitHub Actions OIDC
// token instead of a builder token (checks_api_oidc.go), for the one
// request its run answers (403 oidc_mismatch otherwise); a GitHub
// builder's own token is refused (403 oidc_required).
//
// The request must be the token's builder's, on this commit, and list the
// check (404, 409 otherwise); labels the request did not declare are
// dropped, text is cleaned, and over the limits is 422 (or 429 past 20
// updates of one result). Past the request's deadline the report is kept
// as a check but answers nothing ("answered": false). outcome may also be
// error there: the builder broke.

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
		Name       string            `json:"name"`
		Outcome    string            `json:"outcome"`
		URL        string            `json:"url"`
		ExternalID string            `json:"external_id"`
		Summary    string            `json:"summary"`
		Request    string            `json:"request"`
		Labels     []string          `json:"labels"`
		Findings   []reportedFinding `json:"findings"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxResultBodyBytes)).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", `body must be {"name": "...", "outcome": "pass|fail|running|cancelled|skipped|error", ...}`)
		return
	}
	name := strings.TrimSpace(req.Name)
	switch outcome := checks.Outcome(req.Outcome); {
	case name == "" || utf8.RuneCountInString(name) > maxCheckName || strings.ContainsAny(name, "\n\r"):
		writeErr(w, 422, "invalid_check", "name must be one line of at most 100 characters")
	case outcome == checks.OutcomeError && req.Request == "":
		writeErr(w, 422, "invalid_check", "outcome error answers a check request")
	case outcome != checks.OutcomeRunning && outcome != checks.OutcomePass && outcome != checks.OutcomeFail &&
		outcome != checks.OutcomeCancelled && outcome != checks.OutcomeSkipped && outcome != checks.OutcomeError:
		writeErr(w, 422, "invalid_check", "outcome must be running, pass, fail, cancelled, skipped or error (error only with a request)")
	case req.Request == "" && (req.Labels != nil || req.Findings != nil):
		writeErr(w, 422, "invalid_check", "labels and findings answer a check request: name it in request")
	case req.URL != "" && !webURL(req.URL):
		writeErr(w, 422, "invalid_check", "url must be an http or https URL")
	case utf8.RuneCountInString(req.Summary) > maxCheckSummary || len(req.ExternalID) > 200:
		writeErr(w, 422, "invalid_check", "summary is at most 300 characters and external_id 200")
	default:
		rec := ctxRepo(r)
		p, _ := principalOf(r, rec)
		var in integrations.Integration
		var err error
		if p.Actions != nil {
			if req.Request == "" {
				writeErr(w, 422, "invalid_check", "a GitHub Actions token answers a check request: name it in request")
				return
			}
			if in, err = s.actionsPostBuilder(r.Context(), rec, *p.Actions, req.Request); err != nil {
				var refusal *resultRefusal
				if errors.As(err, &refusal) {
					writeErr(w, refusal.Status, refusal.Code, refusal.Msg)
				} else {
					writeInternalErr(r.Context(), w, "checks_api", err)
				}
				return
			}
		} else {
			got, ok, err := s.integrations.Get(r.Context(), p.IntegrationID)
			if err != nil || !ok {
				writeErr(w, 403, "forbidden", "the token's integration is gone")
				return
			}
			if got.Kind == checks.KindGitHub {
				writeErr(w, 403, "oidc_required", "a GitHub builder's workflow reports with its run's GitHub Actions OIDC token, not the builder's token")
				return
			}
			in = got
		}
		// A commit GitStack sent a build request for is in the repo: the
		// request came from a ref move or a review tip. So a webhook
		// builder's check costs one indexed read, and the git read that
		// tells a missing commit (404) from one never asked about (409)
		// runs only when that read says no. Any other integration's
		// check reads git once.
		u := connect.CheckUpdate{CommitSHA: sha, CheckName: name, Outcome: outcome, URL: req.URL, ExternalID: req.ExternalID,
			UpdatedAt: checks.Stamp(time.Now())}
		if outcome == checks.OutcomeRunning {
			u.StartedAt = u.UpdatedAt
		} else {
			u.CompletedAt = u.UpdatedAt
		}
		summary := strings.TrimSpace(req.Summary)
		// A report naming a check request is on a commit GitStack asked
		// about, so it needs neither the sent read nor the git read.
		var res *checks.Result
		if req.Request != "" {
			if res, err = s.apiResult(r.Context(), *rec, in, req.Request, u, summary, req.Labels, req.Findings); err != nil {
				var refusal *resultRefusal
				if errors.As(err, &refusal) {
					writeErr(w, refusal.Status, refusal.Code, refusal.Msg)
				} else {
					writeInternalErr(r.Context(), w, "checks_api", err)
				}
				return
			}
		}
		if u.Outcome == checks.OutcomeError {
			// The checks table knows no error: there it is a failure, and
			// the result keeps the error.
			u.Outcome = checks.OutcomeFail
		}
		sent := req.Request != ""
		if !sent && in.Kind == kindWebhook && s.ciRequests != nil {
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
		s.recordCheckResult(r.Context(), *rec, in, u, summary, res)
		if err := s.integrations.NoteEvent(r.Context(), in.ID); err != nil {
			writeInternalErr(r.Context(), w, "integration_event", err)
			return
		}
		body := map[string]any{"sha": sha, "name": name, "outcome": outcome, "kind": in.Kind, "integration": in.ID}
		if req.Request != "" {
			body["request"], body["answered"] = req.Request, res != nil
		}
		writeJSON(w, 201, body)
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
