package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/billing"
)

// ErrBillingUnavailable is returned by StartCheckout when billing is not
// configured on this server (no Stripe secret key).
var ErrBillingUnavailable = errors.New("billing: unavailable")

// ErrCheckoutAlreadyPaid is returned by StartCheckout when the namespace's
// previous Checkout Session turned out to be paid while this one was being
// created: the namespace already has a subscription (its plan just has not
// flipped yet), so starting another would bill it twice. Callers send the
// user to the already-paid path.
var ErrCheckoutAlreadyPaid = billing.ErrCheckoutSessionCompleted

// checkoutAPI is the Stripe surface StartCheckout needs. Satisfied by
// *billing.Client; threaded through startCheckoutWith as an explicit
// parameter so tests can fake it without a network dependency, the same
// shape as seatUpdater (billing_seats.go).
type checkoutAPI interface {
	EnsureCustomer(ctx context.Context, ns, email string) (string, error)
	CreateCheckoutSession(ctx context.Context, p billing.CheckoutParams) (billing.CheckoutSession, error)
	ExpireCheckoutSession(ctx context.Context, id string) error
}

// StartCheckout creates/reuses the billing customer for ns and returns the
// Stripe Checkout URL. actor is the initiating user's ULID (recorded on a
// newly created customer row).
//
// Authorization (personal-handle match, org owner/admin, or site admin)
// happens in the caller (ui/server/handlers_buy.go), where the viewer is
// known; this method assumes that check already passed.
//
// The customer is pre-created via the Stripe API on first sight, rather than
// left for Checkout to create and the webhook to record: simpler to reason
// about, and it lets the customer-portal issue work for a namespace that has
// started checkout but not yet finished paying.
func (s *Server) StartCheckout(ctx context.Context, ns, actorULID, actorEmail, interval string, seats int64) (string, error) {
	if s.billing == nil || !s.billing.Enabled() {
		return "", ErrBillingUnavailable
	}
	return s.startCheckoutWith(ctx, s.billing, ns, actorULID, actorEmail, interval, seats)
}

// startCheckoutWith is StartCheckout against an explicit Stripe surface.
//
// ONE OPEN SESSION PER NAMESPACE. Two checkouts started before either
// completes (two tabs, two org admins) could otherwise both be paid, creating
// two subscriptions that bill the namespace twice. So after creating the new
// session this swaps it in as the namespace's recorded session (one
// transaction, returning the one it replaced) and expires the replaced one.
// Creating before swapping is what makes concurrent starts safe: each sees a
// distinct predecessor, so every session but the last recorded one gets
// expired. The webhook forgets the recorded session when it completes.
//
// When the predecessor cannot be expired:
//
//   - It was already paid (ErrCheckoutSessionCompleted): the namespace just
//     bought Pro and the webhook has not flipped its plan yet. The new
//     session is expired and forgotten, and ErrCheckoutAlreadyPaid sends the
//     user to the already-paid path instead of a second payment page.
//   - Anything else (Stripe unreachable, ...): the predecessor may still be
//     payable, so handing out a second session is exactly the double-billing
//     this guards against. The new session is expired, the predecessor is
//     put back as the recorded one (so the next attempt retries expiring it),
//     and the error is returned.
//
// An already-expired predecessor is not an error (ExpireCheckoutSession
// treats it as success). Without a billing store (tests and partial wiring
// only) there is nothing to record and no predecessor to expire.
func (s *Server) startCheckoutWith(ctx context.Context, api checkoutAPI, ns, actorULID, actorEmail, interval string, seats int64) (string, error) {
	customerID := ""
	if s.billingStore != nil {
		existing, err := s.billingStore.CustomerByNamespace(ctx, ns)
		if err != nil {
			log.ErrorContext(ctx, "start checkout: customer lookup", "ns", ns, "err", err)
		} else if existing != nil {
			customerID = existing.StripeCustomerID
		}
	}
	if customerID == "" {
		id, err := api.EnsureCustomer(ctx, ns, actorEmail)
		if err != nil {
			return "", fmt.Errorf("start checkout: ensure customer: %w", err)
		}
		customerID = id
		if s.billingStore != nil {
			if err := s.billingStore.UpsertCustomer(ctx, billing.Customer{
				Namespace:        ns,
				StripeCustomerID: customerID,
				CreatedByULID:    actorULID,
			}); err != nil {
				// The Stripe customer exists either way; a failed local
				// upsert means the next checkout or the
				// checkout.session.completed webhook records the mapping.
				// Not fatal to this request.
				log.ErrorContext(ctx, "start checkout: persist customer", "ns", ns, "err", err)
			}
		}
	}
	successURL := s.cfg.PublicURL + "/buy/success?ns=" + url.QueryEscape(ns)
	cancelURL := s.cfg.PublicURL + "/buy?canceled=1"
	sess, err := api.CreateCheckoutSession(ctx, billing.CheckoutParams{
		Namespace:     ns,
		CustomerID:    customerID,
		CustomerEmail: actorEmail,
		Interval:      interval,
		Quantity:      seats,
		SuccessURL:    successURL,
		CancelURL:     cancelURL,
	})
	if err != nil {
		return "", err
	}
	if s.billingStore != nil {
		if err := s.supersedeCheckoutSession(ctx, api, ns, sess.ID); err != nil {
			return "", err
		}
	}
	// checkout_started: emitted once the Stripe session exists so failed
	// attempts do not count. Distinct id is the acting user's ULID.
	s.analytics.Capture(actorULID, "checkout_started", map[string]any{
		"namespace_kind": s.namespaceKind(ctx, ns),
		"interval":       interval,
		"seats":          seats,
	})
	return sess.URL, nil
}

// supersedeCheckoutSession records sessionID as ns's open Checkout Session
// and expires the one it replaces, abandoning sessionID (and returning an
// error) when that is not safe. See startCheckoutWith for the cases.
func (s *Server) supersedeCheckoutSession(ctx context.Context, api checkoutAPI, ns, sessionID string) error {
	prev, err := s.billingStore.SwapCheckoutSession(ctx, ns, sessionID)
	if err != nil {
		// Unrecorded, this session could never be expired by a later
		// checkout, so it must not be handed out.
		s.abandonCheckoutSession(ctx, api, ns, sessionID)
		return fmt.Errorf("start checkout: record session: %w", err)
	}
	if prev == "" || prev == sessionID {
		return nil
	}
	expireErr := api.ExpireCheckoutSession(ctx, prev)
	if expireErr == nil {
		return nil
	}
	s.abandonCheckoutSession(ctx, api, ns, sessionID)
	if errors.Is(expireErr, billing.ErrCheckoutSessionCompleted) {
		// The predecessor was paid: it is no longer open, so there is
		// nothing to put back.
		if err := s.billingStore.ClearCheckoutSession(ctx, ns, sessionID); err != nil {
			log.ErrorContext(ctx, "start checkout: forget abandoned session", "ns", ns, "session", sessionID, "err", err)
		}
		return ErrCheckoutAlreadyPaid
	}
	if err := s.billingStore.RestoreCheckoutSession(ctx, ns, sessionID, prev); err != nil {
		log.ErrorContext(ctx, "start checkout: restore superseded session", "ns", ns, "session", prev, "err", err)
	}
	return fmt.Errorf("start checkout: expire superseded session %s: %w", prev, expireErr)
}

// abandonCheckoutSession expires a session this request created but will not
// hand out. Best-effort: the browser never sees its URL, so a failure here
// leaves an unreachable session that Stripe expires on its own after 24h.
func (s *Server) abandonCheckoutSession(ctx context.Context, api checkoutAPI, ns, sessionID string) {
	if err := api.ExpireCheckoutSession(ctx, sessionID); err != nil {
		log.ErrorContext(ctx, "start checkout: expire abandoned session", "ns", ns, "session", sessionID, "err", err)
	}
}
