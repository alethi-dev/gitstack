package httpapi

import (
	"context"
	"errors"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/billing"
)

// errSubscriptionCancel marks a retireAccountBilling failure on the Stripe
// side (a subscription could not be canceled), which handleAdminUserDelete
// reports as a 502 rather than an internal error.
var errSubscriptionCancel = errors.New("subscription cancel failed")

// retireAccountBilling ends everything billing ties to ns, the personal
// namespace of an account about to be deleted, and must run before the
// account is: first the Stripe side (cancelAccountSubscriptions, then the
// recorded open checkout session is expired so the departing owner cannot
// still pay it), then the local records (billing.Store.ForgetNamespace).
//
// The local half matters because billing_customers, billing_subscriptions
// and billing_checkout_sessions are keyed by the namespace STRING, and a
// freed handle can be claimed again. Left behind, they would hand the next
// owner of the handle the old Stripe customer (StartCheckout reuses it, and
// the billing portal would show the old owner's invoices, email and saved
// cards), and route the old subscription's webhooks and reconcile writes to
// the new owner's plan. The Stripe customer itself is kept, for the records.
//
// A non-nil error means the caller MUST abort the deletion: either a
// subscription may still be billing, or the records a new owner would
// inherit are still there. The account is intact, so the admin can retry.
// With billing disabled there is no Stripe to talk to, so only the local
// records are forgotten; a live subscription left in them is logged for an
// operator to cancel in Stripe by hand.
func (s *Server) retireAccountBilling(ctx context.Context, ns string) error {
	if s.billingStore == nil {
		return nil
	}
	if err := s.cancelAccountSubscriptions(ctx, ns); err != nil {
		return fmt.Errorf("%w: %w", errSubscriptionCancel, err)
	}
	if s.billing.Enabled() {
		s.expireAccountCheckout(ctx, ns)
	} else if subs, err := s.billingStore.SubscriptionsByNamespace(ctx, ns); err == nil {
		for _, sub := range subs {
			if !billing.IsTerminalStatus(sub.Status) {
				log.WarnContext(ctx, "account delete: billing disabled, subscription left live in Stripe; cancel it by hand",
					"namespace", ns, "subscription", sub.ID, "status", sub.Status)
			}
		}
	}
	if err := s.billingStore.ForgetNamespace(ctx, ns); err != nil {
		return fmt.Errorf("forget billing records for %s: %w", ns, err)
	}
	return nil
}

// expireAccountCheckout expires ns's recorded open checkout session, if any.
// Best-effort: the webhook's ownership check (billing.Applier) already
// refuses a completed session whose customer is not the namespace's current
// one, so a failure here only leaves that narrower guard in place. Logged.
func (s *Server) expireAccountCheckout(ctx context.Context, ns string) {
	id, err := s.billingStore.CheckoutSession(ctx, ns)
	if err != nil || id == "" {
		if err != nil {
			log.ErrorContext(ctx, "account delete: read checkout session", "namespace", ns, "err", err)
		}
		return
	}
	expire := s.billingCheckoutExpire
	if expire == nil {
		expire = s.billing.ExpireCheckoutSession
	}
	if err := expire(ctx, id); err != nil {
		log.ErrorContext(ctx, "account delete: expire checkout session", "namespace", ns, "session", id, "err", err)
	}
}

// cancelAccountSubscriptions cancels every live Stripe subscription billed to
// ns, the personal namespace of an account about to be deleted. Without it
// the subscription keeps charging the card forever: nothing in GitStack
// references it once the user row is gone, and its webhooks are dropped
// because the namespace no longer resolves.
//
// The cancel is immediate and plain (billing.Client.CancelSubscription: no
// proration credit, no final invoice). Rows already terminal are skipped
// without a Stripe call. A cancelled row is marked canceled locally too, so
// the mirror agrees with Stripe before the deleted webhook arrives (which it
// then drops, the namespace being gone).
//
// A non-nil error means at least one subscription may still be billing, and
// the caller MUST abort the deletion: the account is still intact, so the
// admin can retry, whereas deleting it would orphan a paying subscription
// with nobody left to cancel it from our side. Skips cleanly (nil) when
// billing is not enabled: there is no Stripe to cancel against. Called
// through retireAccountBilling.
func (s *Server) cancelAccountSubscriptions(ctx context.Context, ns string) error {
	if !s.billing.Enabled() || s.billingStore == nil {
		return nil
	}
	cancel := s.billingSubscriptionCancel
	if cancel == nil {
		cancel = s.billing.CancelSubscription
	}
	subs, err := s.billingStore.SubscriptionsByNamespace(ctx, ns)
	if err != nil {
		return fmt.Errorf("list subscriptions for %s: %w", ns, err)
	}
	for _, sub := range subs {
		if billing.IsTerminalStatus(sub.Status) {
			continue
		}
		if err := cancel(ctx, sub.ID); err != nil {
			return fmt.Errorf("cancel subscription %s: %w", sub.ID, err)
		}
		sub.Status = "canceled"
		if err := s.billingStore.UpsertSubscription(ctx, sub); err != nil {
			// Stripe is the source of truth and it is canceled there; a
			// stale local row only matters to reports, so do not fail a
			// deletion over it.
			log.ErrorContext(ctx, "account delete: mark subscription canceled", "namespace", ns, "subscription", sub.ID, "err", err)
		}
		log.InfoContext(ctx, "account delete: canceled subscription", "namespace", ns, "subscription", sub.ID)
	}
	return nil
}
