package server

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// canActOnBillingBanner reports whether viewer may act on ns's read-only or
// grace billing banners (#187): the namespace's personal owner (handle
// match), an org owner/admin of an org namespace (viewer.OrgMemberships), or
// a site admin. Every other viewer -- including a plain org member or an
// anonymous visitor -- sees no banner regardless of billing state. The
// sync-paused banner (#185) has its own broader visibility rule and is
// untouched by this check.
func canActOnBillingBanner(viewer *users.User, ns string) bool {
	if viewer == nil {
		return false
	}
	if viewer.IsAdmin || viewer.Handle == ns {
		return true
	}
	role := viewer.OrgMemberships[ns]
	return role == registry.OrgRoleOwner || role == registry.OrgRoleAdmin
}

// billingPaymentURL is where the grace banner's "Update payment" link points
// -- both reachable destinations host the Stripe portal button wired in
// #183:
//   - ns is the viewer's own handle: the personal settings billing page.
//   - otherwise, ns is a registered org (isOrg): the namespace's org
//     settings page.
//   - otherwise: "" -- no reachable billing page for ns. canActOnBillingBanner
//     lets a site admin act on ANY namespace, including someone else's
//     PERSONAL namespace, which this binary personal/org split doesn't
//     cover; /{ns}/-/settings 404s there (orgSettingsAccess is org-only), so
//     linking to it would be a dead end. The caller renders the
//     informational copy without a link instead.
//
// isOrg reports whether ns is a registered org namespace. It is sourced from
// OrgNamespaces.ByHandle (see billingBanners) rather than the viewer's own
// OrgMemberships: a site admin can reach an org's settings page without
// being a member of it (orgSettingsAccess grants site admins access
// regardless of membership), so membership would wrongly say "no link" for
// a site admin on an org namespace too. OrgNamespaces.ByHandle is the most
// accurate "is ns an org" signal already available in the handler context.
func billingPaymentURL(viewer *users.User, ns string, isOrg bool) string {
	switch {
	case viewer != nil && viewer.Handle == ns:
		return "/settings#billing"
	case isOrg:
		return "/" + url.PathEscape(ns) + "/-/settings"
	default:
		return ""
	}
}

// exportMirrorCommand builds the git-clone-mirror line shown in the
// read-only banner's export disclosure. repo is "" on the namespace page
// (renders a "<repo>" placeholder the viewer substitutes themselves) and a
// concrete repo name on the repo page (one repo, one command). base is the
// scheme+host prefix the caller already computed for the page (repo home
// reuses its own CloneURL so the two clone commands on that page never show
// different hosts; namespace home builds one via s.absoluteURL).
func exportMirrorCommand(base, ns, repo string) string {
	name := repo
	if name == "" {
		name = "<repo>"
	}
	return "git clone --mirror " + base + "/" + ns + "/" + name + ".git"
}

// billingBanners computes the read-only / grace console banners for ns,
// gated by canActOnBillingBanner -- a viewer who cannot act gets (nil, nil)
// regardless of billing state. exportCommand and repoNames are passed
// through unchanged into the read-only banner's export disclosure (see
// exportMirrorCommand); repoNames is only ever non-empty on the namespace
// page, built from the repo list that page already loads for itself.
//
// Read-only always wins over grace: a namespace that is both over quota and
// (still, or again) in a payment grace period only shows the read-only
// banner, never both stacked.
func (s *Server) billingBanners(ctx context.Context, viewer *users.User, ns, exportCommand string, repoNames []string) (*views.ReadOnlyBannerData, *views.GraceBannerData) {
	if !canActOnBillingBanner(viewer, ns) {
		return nil, nil
	}
	if s.opts.NamespaceReadOnlyReason != nil {
		if reason := s.opts.NamespaceReadOnlyReason(ctx, ns); reason != nil {
			return &views.ReadOnlyBannerData{
				Namespace:     ns,
				ExportCommand: exportCommand,
				RepoNames:     repoNames,
				// Quoted, never re-worded: these are the same two methods the
				// git transport 403, the pre-receive rejection and the landing
				// 402 compose, so the console cannot drift from the CLI (#229).
				LimitClause: reason.Clause(),
				LimitDetail: reason.Detail(),
			}, nil
		}
	}
	inGrace, ends := s.namespaceGrace(ctx, ns)
	if inGrace {
		var isOrg bool
		if s.opts.OrgNamespaces != nil {
			_, isOrg = s.opts.OrgNamespaces.ByHandle(ctx, ns)
		}
		return nil, &views.GraceBannerData{
			GraceEnds:  ends,
			PaymentURL: billingPaymentURL(viewer, ns, isOrg),
		}
	}
	return nil, nil
}

// trialBanner is the ended-trial banner for rec, for a viewer who can act
// on its namespace's billing; nil when there is none to show.
func (s *Server) trialBanner(ctx context.Context, viewer *users.User, rec *registry.Repo) *views.TrialBannerData {
	if rec == nil || s.opts.RepoReadOnlyReason == nil || !canActOnBillingBanner(viewer, rec.Namespace) {
		return nil
	}
	reason := s.opts.RepoReadOnlyReason(ctx, rec)
	if !reason.Trial() {
		return nil
	}
	sentence := reason.TrialSentence()
	return &views.TrialBannerData{
		Sentence:    strings.ToUpper(sentence[:1]) + sentence[1:] + ".",
		BuyURL:      reason.TrialUpgradePath(),
		SettingsURL: "/" + url.PathEscape(rec.Namespace) + "/" + url.PathEscape(rec.Name) + "/settings",
	}
}

// trialWarning is the trial-ending banner for rec, for a viewer who can
// act on its namespace's billing; nil outside the warning window.
func (s *Server) trialWarning(ctx context.Context, viewer *users.User, rec *registry.Repo) *views.TrialWarningBannerData {
	if rec == nil || s.opts.TrialEnding == nil || !canActOnBillingBanner(viewer, rec.Namespace) {
		return nil
	}
	ends, ok := s.opts.TrialEnding(ctx, rec)
	if !ok {
		return nil
	}
	return &views.TrialWarningBannerData{
		Sentence: billing.TrialWarningSentence(rec.Namespace, ends, time.Now()),
		BuyURL:   plans.UpgradeURL(rec.Namespace, plans.FeaturePrivateTrial),
	}
}

// namespaceGrace is whether ns is in a payment grace window and when it
// ends, read through NamespaceGrace. Nil (billing disabled) reads as no
// grace.
func (s *Server) namespaceGrace(ctx context.Context, ns string) (bool, string) {
	if s.opts.NamespaceGrace == nil {
		return false, ""
	}
	return s.opts.NamespaceGrace(ctx, ns)
}
