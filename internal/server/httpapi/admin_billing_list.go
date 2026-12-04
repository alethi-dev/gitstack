package httpapi

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/billing"
)

// AdminBillingList lists the namespaces behind the overview's billing
// counts for the admin billing page: each paying namespace with its tier,
// subscription status, seats used of seats paid and Stripe dashboard link,
// the past-due ones with their grace end, and the comped ones. Paying and
// past due follow AdminBillingFacts' rule (billingPosture), so the page's
// lists match the overview's counts. It reads the stores `gsadmin billing
// show` and `gsadmin plan show` read, and never calls Stripe.
//
// Cheap enough per page load at today's size: two whole-table reads
// (subscriptions, plans) plus three or four small reads per paying or
// comped namespace (owner, seats, current subscription, customer). A
// failed per-namespace read is logged and leaves its fields empty; a
// failed table read is returned. (nil, nil) when billing is not wired,
// as for AdminBillingFacts.
func (s *Server) AdminBillingList(ctx context.Context) (*adminstate.BillingList, error) {
	if s.billingStore == nil || s.plans == nil {
		return nil, nil
	}
	subs, err := s.billingStore.ListSubscriptions(ctx)
	if err != nil {
		log.ErrorContext(ctx, "admin billing list: list subscriptions", "err", err)
		return nil, err
	}
	stored, err := s.plans.All(ctx)
	if err != nil {
		log.ErrorContext(ctx, "admin billing list: list plans", "err", err)
		return nil, err
	}
	paying, pastDue := billingPosture(subs, stored, time.Now())
	graceEnds := make(map[string]time.Time, len(pastDue))
	for _, pd := range pastDue {
		graceEnds[pd.Namespace] = pd.GraceEnds
	}

	list := &adminstate.BillingList{}
	byNS := make(map[string]adminstate.PayingNamespace, len(paying))
	for _, ns := range paying {
		p := adminstate.PayingNamespace{
			Namespace: ns,
			Tier:      string(stored[ns].Tier),
			GraceEnds: graceEnds[ns],
		}
		s.fillPayingNamespace(ctx, &p)
		byNS[ns] = p
		list.Paying = append(list.Paying, p)
	}
	for _, pd := range pastDue {
		if p, ok := byNS[pd.Namespace]; ok {
			list.PastDue = append(list.PastDue, p)
		}
	}

	var comped []string
	for ns, p := range stored {
		if p.ManagedBy == plans.ManagedManual && p.Tier != plans.TierFree {
			comped = append(comped, ns)
		}
	}
	sort.Strings(comped)
	for _, ns := range comped {
		owner, _ := s.billingListOwner(ctx, ns)
		list.Comped = append(list.Comped, adminstate.CompedNamespace{
			Namespace: ns, Org: owner.Kind == "org", Tier: string(stored[ns].Tier),
		})
	}
	return list, nil
}

// fillPayingNamespace reads p's owner kind, seats used, current
// subscription and Stripe customer, the per-namespace reads `gsadmin
// billing show` makes. Each failed read is logged and leaves its fields
// empty.
func (s *Server) fillPayingNamespace(ctx context.Context, p *adminstate.PayingNamespace) {
	if owner, ok := s.billingListOwner(ctx, p.Namespace); ok {
		p.Org = owner.Kind == "org"
		seats, err := s.seatsForOwner(ctx, owner)
		if err != nil {
			log.ErrorContext(ctx, "admin billing list: count seats", "ns", p.Namespace, "err", err)
		} else {
			p.SeatsUsed = seats
		}
	}
	if sub, err := s.billingStore.SubscriptionByNamespace(ctx, p.Namespace); err != nil {
		log.ErrorContext(ctx, "admin billing list: subscription lookup", "ns", p.Namespace, "err", err)
	} else if sub != nil {
		p.Status, p.Seats, p.PeriodEnd = sub.Status, sub.Quantity, sub.CurrentPeriodEnd
	}
	if cust, err := s.billingStore.CustomerByNamespace(ctx, p.Namespace); err != nil {
		log.ErrorContext(ctx, "admin billing list: customer lookup", "ns", p.Namespace, "err", err)
	} else if cust != nil {
		p.StripeURL = billing.DashboardCustomerURL(cust.StripeCustomerID, s.billing.TestMode())
	}
}

// billingListOwner resolves a plan key to its owner. false when it names
// no user or org (a plan row left from a deleted namespace) or the read
// failed, which is logged.
func (s *Server) billingListOwner(ctx context.Context, ns string) (plans.Owner, bool) {
	owner, err := s.plans.ResolveOwner(ctx, ns)
	switch {
	case errors.Is(err, plans.ErrNamespaceNotFound):
		return plans.Owner{}, false
	case err != nil:
		log.ErrorContext(ctx, "admin billing list: resolve owner", "ns", ns, "err", err)
		return plans.Owner{}, false
	}
	return owner, true
}
