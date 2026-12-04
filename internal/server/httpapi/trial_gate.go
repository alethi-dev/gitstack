package httpapi

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// trialEnforced reports whether private repos are held to the hosted trial
// (billing/trial.go): plan enforcement on the hosted service. A self-host
// never is, even with GITSTACK_PLAN_ENFORCE set.
func (s *Server) trialEnforced() bool {
	return s.planEnforced() && s.cfg.Hosted && s.resolver != nil
}

// repoReadOnlyReason is namespaceReadOnlyReason for a write to rec: a
// private repo on the hosted service is also read-only once its
// namespace's trial ended on the free plan. Nil means writable. Every
// write gate that has the repo asks this rather than the namespace's
// reason, so a public repo is never held to the trial and making a repo
// public lifts it on the next request.
func (s *Server) repoReadOnlyReason(ctx context.Context, rec *registry.Repo) *billing.ReadOnlyReason {
	if rec.Visibility != registry.VisibilityPrivate || !s.trialEnforced() {
		return s.namespaceReadOnlyReason(ctx, rec.Namespace)
	}
	return s.resolver.PrivateRepoReadOnlyReason(ctx, rec.Namespace, s, time.Now())
}

// Alternatives a private-create refusal offers.
const (
	trialKeepCreate = "create the repo public"
	trialKeepFlip   = "keep the repo public"
	trialKeepImport = "import a public repo"
)

// trialCreateRefusal refuses a new private repo in ns, or a public one
// turned private, once ns's trial ended on the free plan: the 402
// plan_required a land gets, with keep as the alternative. Nil when it may
// go ahead: off the hosted service, for a site admin, inside the trial or
// on a paid plan. A namespace's first private repo starts its clock here.
func (s *Server) trialCreateRefusal(ctx context.Context, ns string, caller *users.User, keep string) *uiserver.GitHubRepoError {
	if !s.trialEnforced() || (caller != nil && caller.IsAdmin) {
		return nil
	}
	reason := s.resolver.TrialEndedReason(ctx, ns, time.Now(), true)
	if !reason.Trial() {
		return nil
	}
	return &uiserver.GitHubRepoError{
		Status: http.StatusPaymentRequired, Code: "plan_required",
		Message: reason.TrialCreateRefusal(s.cfg.PublicURL, keep), Details: trialDetails(reason),
	}
}

// trialEndedLooking is ns's ended trial for a page that only looks (the
// import listing): it never starts a clock. Nil when none applies.
func (s *Server) trialEndedLooking(ctx context.Context, ns string, caller *users.User) *billing.ReadOnlyReason {
	if !s.trialEnforced() || (caller != nil && caller.IsAdmin) {
		return nil
	}
	return s.resolver.TrialEndedReason(ctx, ns, time.Now(), false)
}

// TrialEndingFunc exposes the trial's warning window to the SSR UI: when a
// private repo's namespace's trial ends, and whether the repo page should
// warn now (billing.Resolver.TrialEnding). Off the hosted service it never
// warns.
func (s *Server) TrialEndingFunc() func(ctx context.Context, rec *registry.Repo) (time.Time, bool) {
	return func(ctx context.Context, rec *registry.Repo) (time.Time, bool) {
		if rec == nil || rec.Visibility != registry.VisibilityPrivate || !s.trialEnforced() {
			return time.Time{}, false
		}
		return s.resolver.TrialEnding(ctx, rec.Namespace, time.Now())
	}
}

// RepoReadOnlyReasonFunc exposes repoReadOnlyReason to the SSR UI, for the
// repo page's read-only banner; the method-value pattern of
// NamespaceReadOnlyReasonFunc.
func (s *Server) RepoReadOnlyReasonFunc() func(ctx context.Context, rec *registry.Repo) *billing.ReadOnlyReason {
	return s.repoReadOnlyReason
}

// trialPushMsg is the plain-text 403 body for a push to a private repo
// whose trial ended, two lines like planReadOnlyMsg. gs push matches its
// first line (internal/gs/push/diagnose.go).
func (s *Server) trialPushMsg(reason *billing.ReadOnlyReason) string {
	return sentence(reason.TrialSentence()) + "\n" + sentence(reason.TrialRemedy(s.cfg.PublicURL)) + "\n"
}

// trialAPIMsg is the one-sentence JSON-API phrasing of the same refusal,
// for landing and web commits.
func (s *Server) trialAPIMsg(reason *billing.ReadOnlyReason) string {
	return reason.TrialSentence() + "; " + reason.TrialRemedy(s.cfg.PublicURL)
}

// trialDetails is the 402 plan_required details for an ended trial:
// planRequiredDetails's feature and upgrade_url, and when the trial ended.
func trialDetails(reason *billing.ReadOnlyReason) map[string]any {
	d := planRequiredDetails(reason.Namespace, plans.FeaturePrivateTrial)
	d["trial_ended"] = reason.TrialEnded.UTC().Format(time.RFC3339)
	return d
}

// sentence capitalizes s and ends it with a period.
func sentence(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:] + "."
}
