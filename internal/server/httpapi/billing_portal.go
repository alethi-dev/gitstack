package httpapi

import (
	"context"
	"errors"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/ui/views"
)

// billingDateFormat renders a time.Time as the human date the settings
// pages show ("July 31, 2026"), matching the invite-expiry formatting in
// ui/server/handlers_settings_invites.go.
const billingDateFormat = "January 2, 2006"

// StartPortal returns a Stripe Billing Portal URL for ns's billing
// customer. Returns billing.ErrNoBillingCustomer when the namespace has
// never checked out (no billing_customers row) -- callers (the settings
// billing POST handlers) turn that into a friendly "upgrade first" notice
// rather than a hard error. Never called from a GET render: a portal
// session is minted only in direct response to the "Manage billing" click.
func (s *Server) StartPortal(ctx context.Context, ns, returnURL string) (string, error) {
	if s.billingStore == nil || !s.billing.Enabled() {
		return "", billing.ErrNoBillingCustomer
	}
	cust, err := s.billingStore.CustomerByNamespace(ctx, ns)
	if err != nil {
		log.ErrorContext(ctx, "billing: portal customer lookup", "ns", ns, "err", err)
		return "", err
	}
	if cust == nil {
		return "", billing.ErrNoBillingCustomer
	}
	return s.billing.CreatePortalSession(ctx, cust.StripeCustomerID, returnURL)
}

// NamespaceGrace is the two fields of BillingState the console's grace
// banner shows: whether ns is in a payment grace window and when it ends
// (billingDateFormat), from the resolver alone. It reads none of the
// settings page's other state, and in a request the resolver answers from
// the memo the read-only check filled.
func (s *Server) NamespaceGrace(ctx context.Context, ns string) (inGrace bool, ends string) {
	if s.resolver == nil {
		return false, ""
	}
	eff := s.resolver.Effective(ctx, ns)
	if !eff.InGrace {
		return false, ""
	}
	return true, eff.GraceEnds.Format(billingDateFormat)
}

// BillingState composes the effective-plan resolver (#180), the plans
// store's managed_by, and the billing store's customer/subscription rows
// into the SSR view model consumed by the settings billing pages. It never
// calls Stripe -- portal sessions are created only by StartPortal in
// response to a POST. Errors from any one dependency degrade that piece of
// the state to its zero-ish default rather than failing the whole page:
// billing state here is advisory display, not the entitlement authority
// (Resolver.Effective and account_plans remain that).
func (s *Server) BillingState(ctx context.Context, ns string) (views.BillingState, error) {
	state := views.BillingState{
		Tier:      string(plans.TierFree),
		ManagedBy: plans.ManagedManual,
		Seats:     1,
	}

	if s.resolver != nil {
		eff := s.resolver.Effective(ctx, ns)
		state.Tier = string(eff.Tier)
		state.InGrace = eff.InGrace
		if eff.InGrace {
			state.GraceEnds = eff.GraceEnds.Format(billingDateFormat)
		}
	}

	if s.plans != nil {
		owner, err := s.plans.ResolveOwner(ctx, ns)
		if err != nil {
			if !errors.Is(err, plans.ErrNamespaceNotFound) {
				log.ErrorContext(ctx, "billing state: resolve owner", "ns", ns, "err", err)
			}
		} else if _, managedBy, _, err := s.plans.Info(ctx, owner.Handle); err != nil {
			log.ErrorContext(ctx, "billing state: plan info", "ns", ns, "owner", owner.Handle, "err", err)
		} else {
			state.ManagedBy = managedBy
		}
	}

	if s.orgNamespaces != nil && s.orgMembers != nil {
		if org, found := s.orgNamespaces.ByHandle(ctx, ns); found {
			if seats, err := s.orgMembers.CountByOrg(ctx, org.Handle); err != nil {
				log.ErrorContext(ctx, "billing state: count org members", "ns", ns, "err", err)
			} else {
				state.Seats = seats
			}
		}
	}

	if s.billingStore != nil {
		cust, err := s.billingStore.CustomerByNamespace(ctx, ns)
		if err != nil {
			log.ErrorContext(ctx, "billing state: customer lookup", "ns", ns, "err", err)
		} else if cust != nil {
			state.HasCustomer = true
		}
		sub, err := s.billingStore.SubscriptionByNamespace(ctx, ns)
		if err != nil {
			log.ErrorContext(ctx, "billing state: subscription lookup", "ns", ns, "err", err)
		} else if sub != nil && !sub.CurrentPeriodEnd.IsZero() {
			state.PeriodEnd = sub.CurrentPeriodEnd.Format(billingDateFormat)
		}
	}

	return state, nil
}
