package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/findings"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Finding dismissals (docs/design/2026-12-05-policy-star-checks.md,
// decision 13): any writer dismisses a finding a builder reported on an
// open review, as a false_positive, an accepted_risk or fixed_elsewhere
// with an optional reason; it applies to (review, builder, check, key)
// while the review is open and the flagged line's text is what it was at
// the tip the finding was dismissed on (findings.Fingerprint). Dismissing
// needs the finding in one of the review's results, and its line in the
// review's tip, and in the latest report of its check (409 otherwise).
// GET .../findings lists every finding on the review's latest tip, for the
// review page's diff; the review aggregate carries only the first five.
//
//	GET  /api/v1/repos/{ns}/{name}/reviews/{review_id}/findings
//	GET  /api/v1/repos/{ns}/{name}/reviews/{review_id}/findings/dismissals
//	POST /api/v1/repos/{ns}/{name}/reviews/{review_id}/findings/dismiss    {"builder": "triage-bot", "check": "security", "key": "...", "as": "false_positive", "reason": "..."}
//	POST /api/v1/repos/{ns}/{name}/reviews/{review_id}/findings/undismiss  {"builder": "triage-bot", "check": "security", "key": "..."}
//
// A dismissal or a restore queues the review's stack for the planner
// (queuePolicyEval), which evaluates policy.star again: the script reads
// f.dismissed, f.dismissed_by and f.dismissed_as (findings.Fill) and
// decides whether the dismissal counts.

// WithFindingDismissals enables the finding dismissals API.
func (s *Server) WithFindingDismissals(st *findings.Store) { s.dismissals = st }

func (s *Server) registerFindingRoutes(r chi.Router) {
	r.With(s.requireAuthPerm(authz.PermRead)).Get("/reviews/{review_id}/findings", s.handleReviewFindings)
	r.With(s.requireAuthPerm(authz.PermRead)).Get("/reviews/{review_id}/findings/dismissals", s.handleFindingDismissals)
	r.With(s.requireAuthPerm(authz.PermWrite)).Post("/reviews/{review_id}/findings/dismiss", s.handleFindingDismiss)
	r.With(s.requireAuthPerm(authz.PermWrite)).Post("/reviews/{review_id}/findings/undismiss", s.handleFindingUndismiss)
}

// dismissalView is one dismissal as the API shows it.
type dismissalView struct {
	Builder  string `json:"builder"`
	Check    string `json:"check"`
	Key      string `json:"key"`
	By       string `json:"by"`
	Agent    bool   `json:"agent,omitempty"`
	As       string `json:"as"`
	Reason   string `json:"reason"`
	Patchset int    `json:"patchset"`
	At       string `json:"at"`
}

// handleOf is the handle of the account with ulid, "" when it is gone.
func (s *Server) handleOf(r *http.Request) func(ulid string) string {
	return func(ulid string) string {
		if s.users == nil {
			return ""
		}
		if u, ok := s.users.ByULID(r.Context(), ulid); ok {
			return u.Handle
		}
		return ""
	}
}

func (s *Server) dismissalView(r *http.Request, d findings.Dismissal, builder string) dismissalView {
	return dismissalView{Builder: builder, Check: d.Check, Key: d.Finding, By: s.handleOf(r)(d.By), Agent: d.Agent, As: d.As,
		Reason: d.Reason, Patchset: d.Patchset, At: d.At.UTC().Format(time.RFC3339)}
}

// findingReview is the review the request names, or false once it has
// answered why not.
func (s *Server) findingReview(w http.ResponseWriter, r *http.Request) (store.Review, bool) {
	if s.dismissals == nil {
		writeErr(w, 503, "unavailable", "finding dismissals are not enabled on this server")
		return store.Review{}, false
	}
	id := chi.URLParam(r, "review_id")
	if !reviewid.Valid(id) {
		writeErr(w, 400, "invalid_review", "review_id must match ^R[0-9]+$")
		return store.Review{}, false
	}
	rr, err := s.reviews.Review(r.Context(), repoID(ctxRepo(r)), id)
	if errors.Is(err, gitserver.ErrReviewNotFound) {
		writeErr(w, 404, "unknown_review_id", "no such review")
		return store.Review{}, false
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "review_read", err)
		return store.Review{}, false
	}
	return rr.Review, true
}

func (s *Server) handleFindingDismissals(w http.ResponseWriter, r *http.Request) {
	rv, ok := s.findingReview(w, r)
	if !ok {
		return
	}
	rec := ctxRepo(r)
	ds, err := s.dismissals.ForReview(r.Context(), rec.ID, rv.ReviewID)
	if err != nil {
		writeInternalErr(r.Context(), w, "dismissals_read", err)
		return
	}
	names := map[string]string{}
	if s.integrations != nil && len(ds) > 0 {
		builders, err := s.integrations.Builders(r.Context(), rec.ID)
		if err != nil {
			writeInternalErr(r.Context(), w, "builders_read", err)
			return
		}
		for _, b := range builders {
			names[b.ID] = b.Name
		}
	}
	out := make([]dismissalView, 0, len(ds))
	for _, d := range ds {
		out = append(out, s.dismissalView(r, d, names[d.IntegrationID]))
	}
	writeJSON(w, 200, map[string]any{"review_id": rv.ReviewID, "dismissals": out})
}

// handleReviewFindings lists every finding of the review's per-review
// checks on its latest tip as review(r) reads them (ReviewCheckResults,
// each check's result from the builder the base branch's policy.star
// names, dismissals filled in), each with the builder that reported it,
// by severity, then check, path and line, each blocking as the
// aggregate's findings are (aggregate.Blocks on the review's needs).
//
// The findings of the review's advisory checks (decision 17), from the
// builders its own policy.star names, follow, each marked advisory: the
// base's script never reads them, so they never block.
func (s *Server) handleReviewFindings(w http.ResponseWriter, r *http.Request) {
	rv, ok := s.findingReview(w, r)
	if !ok {
		return
	}
	rec := ctxRepo(r)
	tip := ""
	if n := len(rv.Patchsets); n > 0 {
		tip = rv.Patchsets[n-1].TipSHA
	}
	var basePins func() reviewpolicy.CheckPins
	var advisory []checkpolicy.Spec
	if hasBuilders(rec) {
		f, err := s.loadPolicyFile(r.Context(), rec)
		if err != nil {
			writeInternalErr(r.Context(), w, "policy_read", err)
			return
		}
		if f.Invalid == nil && f.Unavailable == nil {
			// A base with no script pins nothing, but a review that adds
			// the repo's first policy.star still has advisory checks.
			fns := s.reviewScriptFuncs(r.Context(), rec, f, &rv, func() []string { return nil }, s.onceTouches(r.Context(), rec, &rv))
			if f.HasScript() {
				basePins = fns.Pins
			}
			if advisoryAllowed(rec, &rv) {
				advisory = fns.Advisory(&rv)
			}
		}
	}
	results, builders, err := s.reviewCheckResults(r.Context(), rec, rv.ReviewID, tip, basePins, s.handleOf(r))
	if err != nil {
		writeInternalErr(r.Context(), w, "findings_read", err)
		return
	}
	var advResults map[string]policyscript.CheckResult
	var advBuilders map[string]string
	if pins := advisoryPins(advisory); len(pins) > 0 {
		advResults, advBuilders, err = s.reviewCheckResults(r.Context(), rec, rv.ReviewID, tip,
			func() reviewpolicy.CheckPins { return pins }, s.handleOf(r))
		if err != nil {
			writeInternalErr(r.Context(), w, "findings_read", err)
			return
		}
	}
	blocks, err := s.findingBlocks(r.Context(), rec, &rv, len(results) > 0)
	if err != nil {
		writeInternalErr(r.Context(), w, "findings_blocking", err)
		return
	}
	names := map[string]string{}
	if s.integrations != nil && len(results)+len(advResults) > 0 {
		list, err := s.integrations.Builders(r.Context(), rec.ID)
		if err != nil {
			writeInternalErr(r.Context(), w, "builders_read", err)
			return
		}
		for _, b := range list {
			names[b.ID] = b.Name
		}
	}
	out := []aggregate.Finding{}
	add := func(results map[string]policyscript.CheckResult, builders map[string]string, advisory bool) {
		for check, res := range results {
			for _, f := range res.Findings {
				row := aggregate.Finding{Check: check, Builder: names[builders[check]], Key: f.Key, Severity: f.Severity,
					Path: f.Path, Line: f.Line, Message: f.Message, Detail: f.Detail, Advisory: advisory, Dismissed: f.Dismissed, Blocking: !advisory && blocks(f),
					DismissedAs: f.DismissedAs, DismissedReason: f.DismissedReason}
				if f.DismissedBy != nil {
					row.DismissedBy = f.DismissedBy.Handle
				}
				out = append(out, row)
			}
		}
	}
	add(results, builders, false)
	add(advResults, advBuilders, true)
	rank := map[string]int{"high": 0, "medium": 1, "low": 2}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		switch {
		case a.Advisory != b.Advisory:
			return !a.Advisory
		case rank[a.Severity] != rank[b.Severity]:
			return rank[a.Severity] < rank[b.Severity]
		case a.Check != b.Check:
			return a.Check < b.Check
		case a.Path != b.Path:
			return a.Path < b.Path
		case a.Line != b.Line:
			return a.Line < b.Line
		}
		return a.Key < b.Key
	})
	writeJSON(w, 200, map[string]any{"review_id": rv.ReviewID, "findings": out})
}

// dismissBody is the dismiss and undismiss body.
type dismissBody struct {
	Builder string `json:"builder"`
	Check   string `json:"check"`
	Key     string `json:"key"`
	As      string `json:"as"`
	Reason  string `json:"reason"`
}

// dismissKey reads the body and resolves its builder, or answers why not.
func (s *Server) dismissKey(w http.ResponseWriter, r *http.Request, rec *registry.Repo, rv store.Review) (findings.Key, dismissBody, bool) {
	var req dismissBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil ||
		req.Builder == "" || strings.TrimSpace(req.Check) == "" || strings.TrimSpace(req.Key) == "" {
		writeErr(w, 400, "bad_request", `body must be {"builder": "...", "check": "...", "key": "...", "as": "false_positive|accepted_risk|fixed_elsewhere", "reason": "..."}`)
		return findings.Key{}, req, false
	}
	if rv.Status != store.StatusOpen {
		writeErr(w, 409, "review_closed", "findings are dismissed on open reviews only")
		return findings.Key{}, req, false
	}
	in, err := s.RepoBuilder(r.Context(), rec, req.Builder)
	if errors.Is(err, integrations.ErrNotFound) {
		writeErrDetails(w, 404, "unknown_builder", "this repository has no builder named "+req.Builder, map[string]any{"field": "builder"})
		return findings.Key{}, req, false
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "builders_read", err)
		return findings.Key{}, req, false
	}
	return findings.Key{RepoID: rec.ID, ReviewID: rv.ReviewID, IntegrationID: in.ID, Check: strings.TrimSpace(req.Check),
		Finding: strings.TrimSpace(req.Key)}, req, true
}

func (s *Server) handleFindingDismiss(w http.ResponseWriter, r *http.Request) {
	rv, ok := s.findingReview(w, r)
	if !ok {
		return
	}
	rec, u := ctxRepo(r), ctxUser(r)
	k, req, ok := s.dismissKey(w, r, rec, rv)
	if !ok {
		return
	}
	if !findings.ValidAs(req.As) {
		writeErrDetails(w, 422, "invalid_preset", "a dismissal is a false_positive, an accepted_risk or fixed_elsewhere", map[string]any{"field": "as"})
		return
	}
	if len(req.Reason) > findings.MaxReason {
		writeErrDetails(w, 422, "invalid_reason", "a reason is at most 300 bytes", map[string]any{"field": "reason"})
		return
	}
	patchset, tip := 0, ""
	if n := len(rv.Patchsets); n > 0 {
		patchset, tip = rv.Patchsets[n-1].Num, rv.Patchsets[n-1].TipSHA
	}
	f, found, latest, err := s.reviewFinding(r.Context(), rec, rv.ReviewID, k.IntegrationID, k.Check, k.Finding)
	if err != nil {
		writeInternalErr(r.Context(), w, "finding_read", err)
		return
	}
	if !found {
		writeErr(w, 404, "unknown_finding", "no result of "+req.Builder+" on this review reports finding "+k.Finding+" of "+k.Check)
		return
	}
	if !latest {
		writeErr(w, 409, "finding_gone", "the latest report of "+k.Check+" no longer has this finding")
		return
	}
	fingerprint := ""
	if f.Path != "" && f.Line > 0 {
		text, ok := s.LineReader(r.Context(), rec, tip)(f.Path, f.Line)
		if !ok {
			writeErr(w, 409, "line_missing", "the review's tip has no line "+strconv.Itoa(f.Line)+" in "+f.Path)
			return
		}
		fingerprint = findings.Fingerprint(f.Path, text)
	}
	d, err := s.dismissals.Dismiss(r.Context(), findings.Dismissal{Key: k, By: u.ULID, Agent: AgentToken(r.Context()), As: req.As,
		Reason: req.Reason, Patchset: patchset, LineFingerprint: fingerprint})
	if err != nil {
		writeInternalErr(r.Context(), w, "dismiss", err)
		return
	}
	s.queuePolicyEval(r.Context(), rec, rv.BranchName)
	s.RecordAuditAs(r.Context(), u.ULID, "finding.dismiss", "review", rv.ReviewID, map[string]any{"repo": rec.QualifiedName(),
		"builder": req.Builder, "check": k.Check, "key": k.Finding, "as": d.As, "agent": d.Agent, "patchset": patchset})
	writeJSON(w, 200, map[string]any{"review_id": rv.ReviewID, "dismissal": s.dismissalView(r, d, req.Builder)})
}

func (s *Server) handleFindingUndismiss(w http.ResponseWriter, r *http.Request) {
	rv, ok := s.findingReview(w, r)
	if !ok {
		return
	}
	rec, u := ctxRepo(r), ctxUser(r)
	k, req, ok := s.dismissKey(w, r, rec, rv)
	if !ok {
		return
	}
	found, err := s.dismissals.Undismiss(r.Context(), k)
	if err != nil {
		writeInternalErr(r.Context(), w, "undismiss", err)
		return
	}
	if !found {
		writeErr(w, 404, "not_dismissed", "this finding is not dismissed")
		return
	}
	s.queuePolicyEval(r.Context(), rec, rv.BranchName)
	s.RecordAuditAs(r.Context(), u.ULID, "finding.undismiss", "review", rv.ReviewID, map[string]any{"repo": rec.QualifiedName(),
		"builder": req.Builder, "check": k.Check, "key": k.Finding, "agent": AgentToken(r.Context())})
	w.WriteHeader(http.StatusNoContent)
}

// maxLineReadBytes caps the file LineReader reads a line from; a larger
// file's lines read as missing, so a dismissal on one reopens.
const maxLineReadBytes = 8 << 20

// LineReader reads lines of files at commit sha of rec, each file once,
// for findings.Dismissal.Applies: a dismissed finding stays dismissed only
// while its flagged line's text is unchanged.
func (s *Server) LineReader(ctx context.Context, rec *registry.Repo, sha string) findings.LineReader {
	files := map[string][]string{}
	return func(path string, line int) (string, bool) {
		lines, ok := files[path]
		if !ok {
			lines = s.fileLines(ctx, rec, sha, path)
			files[path] = lines
		}
		if line <= 0 || line > len(lines) {
			return "", false
		}
		return lines[line-1], true
	}
}

// fileLines is the lines of path at sha, nil when it cannot be read.
func (s *Server) fileLines(ctx context.Context, rec *registry.Repo, sha, path string) []string {
	if s.git == nil || rec == nil {
		return nil
	}
	_, rc, err := s.git.OpenBlob(ctx, gitserver.BlobRequest{Repo: repoID(rec), Commit: sha, Path: path, MaxBytes: maxLineReadBytes})
	if err != nil {
		return nil
	}
	defer rc.Close()
	body, err := io.ReadAll(io.LimitReader(rc, maxLineReadBytes))
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
}

// reviewFinding is finding key of builder integrationID's check as the
// newest result of a check request for review reviewID reports it, and
// whether that result is the check's latest report.
func (s *Server) reviewFinding(ctx context.Context, rec *registry.Repo, reviewID, integrationID, check, key string) (f checks.Finding, found, latest bool, err error) {
	if s.ciRequests == nil || s.checkResults() == nil {
		return checks.Finding{}, false, false, nil
	}
	reqs, err := s.ciRequests.CheckRequestsForReview(ctx, rec.ID, reviewID, maxReviewRequests)
	if err != nil {
		return checks.Finding{}, false, false, err
	}
	var ids []string
	for _, r := range reqs {
		if _, ok := r.Check(check); ok && r.IntegrationID == integrationID {
			ids = append(ids, r.ID)
		}
	}
	results, err := s.checkResults().ResultsForRequests(ctx, ids)
	if err != nil {
		return checks.Finding{}, false, false, err
	}
	// The first result of the check, newest request first, is its latest
	// report: a finding only an older one has is found, not latest.
	first := true
	for _, id := range ids {
		for _, res := range results[id] {
			if res.CheckName != check {
				continue
			}
			for _, x := range res.Findings {
				if x.Key == key {
					return x, true, first, nil
				}
			}
			first = false
		}
	}
	return checks.Finding{}, false, false, nil
}
