package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/proposal"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The repo settings page's Landing policy form. Like the Access section, a
// save never writes the default branch: it becomes (or updates) the review
// on proposal.PolicyBranch that an owner LGTMs and lands.

// policySection is the ?section= value that routes a POST's outcome
// (?proposed= or ?err=) to the Landing policy section instead of Access.
const policySection = "policy"

// handleRepoPolicyPropose serves POST /{ns}/{name}/settings/policy: propose
// the form's whole landing policy as a review on proposal.PolicyBranch.
// Gated like the collaborator POSTs.
func (s *Server) handleRepoPolicyPropose(w http.ResponseWriter, r *http.Request) {
	raw, viewer, ok := s.repoAccessManager(w, r)
	if !ok {
		return
	}
	edit, ok := parsePolicyForm(r)
	if !ok {
		s.redirectRepoPolicy(w, r, raw, "err=bad_form")
		return
	}
	res, err := s.proposePolicyEdit(r.Context(), raw, edit, viewer)
	switch {
	case err == nil:
		s.auditRepoSettings(r, viewer, "repo.policy.propose", raw, map[string]any{
			"review_id":                   res.ReviewID,
			"min_lgtms":                   edit.MinLGTMs,
			"require_requested_reviewers": edit.RequireRequestedReviewers,
			"owners_bypass":               edit.OwnersBypass,
			"checks_enabled":              edit.ChecksEnabled,
			"checks_required":             edit.ChecksRequired,
		})
		s.redirectRepoPolicy(w, r, raw, "proposed="+url.QueryEscape(res.ReviewID))
	case errors.Is(err, proposal.ErrNoChange):
		s.redirectRepoPolicy(w, r, raw, "err=no_change")
	case errors.Is(err, proposal.ErrScriptPolicyEdit):
		s.redirectRepoPolicy(w, r, raw, "err=script_rules")
	case errors.Is(err, proposal.ErrScriptInvalid):
		s.redirectRepoPolicy(w, r, raw, "err=script_invalid")
	case errors.Is(err, proposal.ErrBadPolicyEdit):
		s.redirectRepoPolicy(w, r, raw, "err=bad_form")
	case errors.Is(err, proposal.ErrNoBaseCommit):
		s.redirectRepoSettings(w, r, raw, "empty_repo")
	default:
		log.ErrorContext(r.Context(), "ui repo settings policy proposal", "repo", raw.QualifiedName(), "err", err)
		s.redirectRepoPolicy(w, r, raw, "err=internal")
	}
}

// parsePolicyForm reads the Landing policy form. Unchecked boxes are simply
// absent, so a missing box is false. Check names are comma separated. The
// form beside a policy.star has no LGTMs field, so an absent min_lgtms is
// 0; the proposal refuses any rule the script decides.
func parsePolicyForm(r *http.Request) (proposal.PolicyEdit, bool) {
	if err := r.ParseForm(); err != nil {
		return proposal.PolicyEdit{}, false
	}
	n := 0
	if r.Form.Has("min_lgtms") {
		var err error
		n, err = strconv.Atoi(strings.TrimSpace(r.FormValue("min_lgtms")))
		if err != nil || n < 0 || n > reviewpolicy.MaxMinLGTMs {
			return proposal.PolicyEdit{}, false
		}
	}
	var checks []string
	for _, name := range strings.Split(r.FormValue("checks_required"), ",") {
		if name = strings.TrimSpace(name); name != "" {
			checks = append(checks, name)
		}
	}
	on := func(key string) bool { return r.FormValue(key) != "" }
	return proposal.PolicyEdit{
		MinLGTMs:                  n,
		RequireRequestedReviewers: on("require_requested_reviewers"),
		OwnersBypass:              on("owners_bypass"),
		ChecksEnabled:             on("checks_enabled"),
		ChecksRequired:            checks,
		RequireFixes:              on("require_fixes"),
	}, true
}

// proposePolicyEdit runs the proposal and mirrors its branch move.
func (s *Server) proposePolicyEdit(ctx context.Context, rec *registry.Repo, edit proposal.PolicyEdit, requestedBy *users.User) (proposal.Result, error) {
	if err := gsrepo.Validate(rec.Namespace, rec.Name); err != nil {
		return proposal.Result{}, err
	}
	res, err := proposal.ProposePolicyEdit(ctx, s.opts.Settings, rec, edit, requestedBy)
	if err != nil {
		return res, err
	}
	s.enqueueProposalMirror(ctx, rec, res)
	return res, nil
}

// redirectRepoPolicy sends the caller back to the Landing policy section
// with query (a ?proposed= or ?err= outcome) routed to it.
func (s *Server) redirectRepoPolicy(w http.ResponseWriter, r *http.Request, rec *registry.Repo, query string) {
	s.redirectRepoSettingsTarget(w, r, rec, query+"&section="+policySection, policySection)
}

// fillRepoPolicyForm makes p editable: the form shows the open proposal's
// rules when there is one (so edits continue it), else the rules in force,
// and carries the section's outcome from q when it was routed here.
func (s *Server) fillRepoPolicyForm(ctx context.Context, p *views.RepoSettingsPolicy, rec *registry.Repo, q url.Values) {
	ns, name := rec.Namespace, rec.Name
	p.Editable = true
	p.Action = repoSettingsPath(ns, name) + "/policy"
	p.Form = views.RepoSettingsPolicyForm{
		MinLGTMs:                  p.MinLGTMs,
		RequireRequestedReviewers: p.RequireRequestedReviewers,
		OwnersBypass:              p.OwnersBypass,
		ChecksEnabled:             p.ChecksEnabled,
		Checks:                    p.Checks,
		RequireFixes:              p.RequireFixes,
	}
	if rev, ok, err := proposal.PendingReview(ctx, s.opts.Settings, rec, proposal.PolicyBranch); err == nil && ok {
		p.PendingReviewID = rev.ReviewID
		p.PendingReviewURL = repoReviewURL(ns, name, rev.ReviewID)
		// Best effort, like the Access section's row marks: a pending file
		// that can't be read keeps the banner and shows the rules in force.
		if last := len(rev.Patchsets) - 1; last >= 0 {
			f, err := s.policyFileAt(ctx, rec, rev.Patchsets[last].TipSHA)
			if err == nil && f.Invalid == nil {
				p.Form = views.RepoSettingsPolicyForm{
					MinLGTMs:                  f.Approvals.MinLGTMs,
					RequireRequestedReviewers: f.Approvals.RequireRequestedReviewers,
					OwnersBypass:              f.Approvals.OwnersBypass,
					ChecksEnabled:             f.Checks.Enabled,
					Checks:                    f.Checks.Required,
					RequireFixes:              f.RequireFixes,
				}
			} else {
				log.WarnContext(ctx, "ui repo settings pending policy file", "repo", rec.QualifiedName(), "review", rev.ReviewID, "err", err)
			}
		}
	}
	if q.Get("section") != policySection {
		return
	}
	if proposed := q.Get("proposed"); reviewIDRe.MatchString(proposed) {
		p.ProposedID = proposed
		p.ProposedURL = repoReviewURL(ns, name, proposed)
	}
	if code := q.Get("err"); code != "" {
		p.Error = repoPolicyErrMessage(code)
	}
}

// repoPolicyErrMessage renders a Landing policy ?err= code.
func repoPolicyErrMessage(code string) string {
	switch code {
	case "no_change":
		return "Nothing changed: the form matches the policy in force, or the change already waiting for review."
	case "bad_form":
		return "Invalid form submission. LGTMs must be between 0 and " + strconv.Itoa(reviewpolicy.MaxMinLGTMs) + "."
	case "script_rules":
		return "Approvals and required checks come from .gitstack/policy.star. Change them there in a review."
	case "script_invalid":
		return ".gitstack/policy.star is invalid. Land a fix to it before changing the landing policy here."
	default:
		return "Something went wrong. Try again."
	}
}

func repoSettingsPath(ns, name string) string {
	return "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/settings"
}

// policyFileAt is the landing policy at rev (reviewpolicy.LoadFileAt)
// through the git side's config read, policy.star included.
func (s *Server) policyFileAt(ctx context.Context, rec *registry.Repo, rev string) (reviewpolicy.File, error) {
	files, err := s.opts.Settings.ReadConfig(ctx, rec.RepoID(), rev, reviewpolicy.ConfigPaths)
	if err != nil {
		return reviewpolicy.File{}, err
	}
	return reviewpolicy.FileFromConfig(files, rec)
}
