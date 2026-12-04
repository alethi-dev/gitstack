package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The Plan and billing section of /settings: the caller's own plan tier,
// seats, renewal/grace state, usage meters, the organizations they own, and a
// "Manage billing" button into Stripe's hosted Customer Portal. Rendering only
// ever reads stored state (s.opts.BillingState); a portal session is minted
// solely by the POST handler below, never on render.

// settingsBillingData assembles the section. errCode is the ?err= a failed
// portal POST bounced back with.
func (s *Server) settingsBillingData(ctx context.Context, user *users.User, now time.Time, errCode string) views.SettingsBillingData {
	d := views.SettingsBillingData{
		Namespace:   user.Handle,
		Error:       settingsBillingErrMessage(errCode),
		FreeSummary: freePlanSummary(),
		SyncResets:  settingsDate(firstOfNextMonth(now), now).Text,
	}
	if s.opts.BillingState != nil {
		d.Enabled = true
		state, err := s.opts.BillingState(ctx, user.Handle)
		if err != nil {
			log.ErrorContext(ctx, "settings billing state", "ns", user.Handle, "err", err)
		}
		d.State = state
	}
	d.Storage = s.namespaceStorageUsage(ctx, user.Handle)
	d.Counts = s.namespaceCountUsage(ctx, user.Handle)
	d.Counts.Seats = views.CountUsage{} // a personal namespace has no seat rail
	if s.opts.NamespaceReadOnlyReason != nil {
		d.ReadOnly = s.opts.NamespaceReadOnlyReason(ctx, user.Handle) != nil
	}
	if d.Enabled {
		d.Orgs = s.settingsOwnedOrgs(ctx, user)
	}
	d.Rail = billingRailItem(d)
	return d
}

// settingsOwnedOrgs is the "Organizations you own" panel: every org where the
// viewer holds the owner role (members and admins are billed through the
// owner), with its plan, seats, and renewal or payment trouble. No monthly
// price is shown: the stored subscription carries a Stripe price id, not an
// amount, and the page will not guess one.
func (s *Server) settingsOwnedOrgs(ctx context.Context, user *users.User) []views.SettingsOwnedOrg {
	var out []views.SettingsOwnedOrg
	for handle, role := range user.OrgMemberships {
		if role != registry.OrgRoleOwner {
			continue
		}
		state, err := s.opts.BillingState(ctx, handle)
		if err != nil {
			log.ErrorContext(ctx, "settings owned org billing state", "org", handle, "err", err)
		}
		row := ownedOrgRow(handle, state, s.namespaceCountUsage(ctx, handle).Seats)
		row.AvatarURL = s.orgAvatarURL(ctx, handle)
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Handle < out[j].Handle })
	return out
}

// ownedOrgRow writes one owned org's status line from its billing state and
// seat count.
func ownedOrgRow(handle string, state views.BillingState, seats views.CountUsage) views.SettingsOwnedOrg {
	org := views.SettingsOwnedOrg{Handle: handle, Tier: planTierLabel(state.Tier), LineTone: views.ToneGray}
	var parts []string
	switch {
	case state.InGrace:
		org.Line, org.LineTone = "Payment failed, active until "+state.GraceEnds, views.ToneRed
		org.UpdatePayment = state.HasCustomer
		return org
	case state.Tier == string(plans.TierFree):
		if seats.Known {
			parts = append(parts, countOf(seats)+" members")
			if seats.AtLimit {
				parts = append(parts, "at the limit")
				org.LineTone = views.ToneAmber
				org.Upgrade = true
			}
		}
	case state.ManagedBy == plans.ManagedStripe:
		if seats.Known {
			parts = append(parts, countOf(seats)+" seats")
		}
		if state.PeriodEnd != "" {
			parts = append(parts, "renews "+state.PeriodEnd)
		}
	default:
		if seats.Known {
			parts = append(parts, countOf(seats)+" members")
		}
		parts = append(parts, "managed by GitStack")
	}
	org.Line = capitalize(strings.Join(parts, ", "))
	return org
}

// countOf is "4 of 10", or a bare "4" with no ceiling.
func countOf(u views.CountUsage) string {
	if u.Limit == "" {
		return u.Used
	}
	return u.Used + " of " + u.Limit
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// planTierLabel is the user-facing plan name; the internal "max" tier is
// "Enterprise" everywhere in the UI (views.planTierLabel is the view-side
// twin).
func planTierLabel(tier string) string {
	switch tier {
	case string(plans.TierPro):
		return "Pro"
	case string(plans.TierMax):
		return "Enterprise"
	default:
		return "Free"
	}
}

// freePlanSummary is the Free plan card's allowance line, read from the plan
// catalog so it always states the real member cap, the one limit plans sell.
func freePlanSummary() string {
	return fmt.Sprintf("Up to %d members on private repos. Public repos are free.",
		plans.For(plans.TierFree).MaxMembers)
}

// firstOfNextMonth is when the monthly sync allowance resets: the sync meter
// buckets by UTC calendar month.
func firstOfNextMonth(now time.Time) time.Time {
	now = now.UTC()
	return time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
}

// handleSettingsBillingPortal serves POST /settings/billing/portal: mints a
// Stripe Billing Portal session for the caller's own namespace and sends
// the browser there via HX-Redirect (precedent: orgSettingsAccess's
// HX-Redirect split in handlers_org_settings.go). A namespace with no
// Stripe customer yet (never checked out) bounces back to the billing page
// with a friendly notice instead of a hard error.
func (s *Server) handleSettingsBillingPortal(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.currentUser(r)
	if !ok {
		target := "/login?next=" + url.QueryEscape("/settings")
		if r.Header.Get("HX-Request") == "true" {
			w.Header().Set("HX-Redirect", target)
			w.WriteHeader(http.StatusNoContent)
		} else {
			http.Redirect(w, r, target, http.StatusFound)
		}
		return
	}
	if s.opts.StartPortal == nil {
		s.redirectSettingsBilling(w, r, "billing_disabled")
		return
	}
	returnURL, err := s.absoluteURL(r, "/settings#billing")
	if err != nil {
		log.ErrorContext(r.Context(), "settings billing trusted URL", "ns", user.Handle, "err", err)
		s.redirectSettingsBilling(w, r, "internal")
		return
	}
	portalURL, err := s.opts.StartPortal(r.Context(), user.Handle, returnURL)
	if err != nil {
		if errors.Is(err, billing.ErrNoBillingCustomer) {
			s.redirectSettingsBilling(w, r, "no_customer")
			return
		}
		log.ErrorContext(r.Context(), "settings billing portal", "ns", user.Handle, "err", err)
		s.redirectSettingsBilling(w, r, "internal")
		return
	}
	// The portal URL is Stripe's, not ours -- always send the browser there
	// with a real redirect. htmx posts get HX-Redirect (a body swap can't
	// navigate cross-origin); plain form posts (JS disabled) get a 303.
	redirectTo(w, r, portalURL)
}

// redirectSettingsBilling sends the caller back to the billing section of
// /settings, carrying an error code in the query string when set. htmx posts get
// HX-Redirect; plain form posts get a 303 (same split as redirectOrgSettings
// in handlers_org_settings.go).
func (s *Server) redirectSettingsBilling(w http.ResponseWriter, r *http.Request, errCode string) {
	target := "/settings"
	if errCode != "" {
		target += "?err=" + url.QueryEscape(errCode)
	}
	target += "#billing"
	redirectTo(w, r, target)
}

// settingsBillingErrMessage renders the ?err=<code> query param as a banner.
// Another section's code (the Account section's github_account_*) is not
// billing's to show.
func settingsBillingErrMessage(code string) string {
	switch {
	case code == "", strings.HasPrefix(code, "github_account_"):
		return ""
	case code == "no_customer":
		return "No billing account yet. Upgrade first."
	case code == "billing_disabled":
		return "Billing is not enabled on this server."
	default:
		return "Something went wrong. Try again."
	}
}
