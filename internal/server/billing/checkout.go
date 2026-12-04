package billing

import (
	"context"
	"errors"
	"fmt"

	"github.com/stripe/stripe-go/v82"
)

// ErrBillingDisabled is returned by CreateCheckoutSession and EnsureCustomer
// when the client has no Stripe secret key configured.
var ErrBillingDisabled = errors.New("billing: disabled (no Stripe secret key configured)")

// ErrPriceNotConfigured is returned by CreateCheckoutSession when the
// requested interval has no configured Stripe price ID.
var ErrPriceNotConfigured = errors.New("billing: no price configured for interval")

// CheckoutParams configures a Stripe Checkout Session for a namespace's Pro
// subscription purchase. The webhook (a sibling issue), not this session, is
// the sole writer of account_plans -- creating a session never flips a plan.
type CheckoutParams struct {
	// Namespace is the namespace buying Pro. Recorded as ClientReferenceID
	// and as the subscription's "namespace" metadata key -- the webhook's
	// primary lookup when the checkout completes.
	Namespace string
	// CustomerID is an existing Stripe customer to bill. Empty lets
	// Checkout create one (and prefill CustomerEmail instead).
	CustomerID string
	// CustomerEmail prefills the Checkout email field. Only used when
	// CustomerID is empty -- Stripe ignores it otherwise.
	CustomerEmail string
	// Interval is "monthly" or "annual"; mapped to a configured price via
	// Client.PriceID.
	Interval string
	// Quantity is the seat count for the subscription's line item.
	Quantity int64
	// SuccessURL, CancelURL are passed straight through to Checkout.
	SuccessURL string
	CancelURL  string
}

// checkoutSessionParams builds the Stripe Checkout Session creation params
// for p against the resolved priceID. Split out from CreateCheckoutSession
// so the mapping is unit-testable without a live Stripe backend.
func checkoutSessionParams(p CheckoutParams, priceID string) *stripe.CheckoutSessionCreateParams {
	params := &stripe.CheckoutSessionCreateParams{
		Mode: stripe.String(string(stripe.CheckoutSessionModeSubscription)),
		LineItems: []*stripe.CheckoutSessionCreateLineItemParams{
			{
				Price:    stripe.String(priceID),
				Quantity: stripe.Int64(p.Quantity),
			},
		},
		ClientReferenceID: stripe.String(p.Namespace),
		SuccessURL:        stripe.String(p.SuccessURL),
		CancelURL:         stripe.String(p.CancelURL),
		SubscriptionData: &stripe.CheckoutSessionCreateSubscriptionDataParams{
			Metadata: map[string]string{"namespace": p.Namespace},
		},
	}
	// A known customer bills directly; otherwise let Checkout create one,
	// prefilled with the initiating user's email when we have it.
	if p.CustomerID != "" {
		params.Customer = stripe.String(p.CustomerID)
	} else if p.CustomerEmail != "" {
		params.CustomerEmail = stripe.String(p.CustomerEmail)
	}
	return params
}

// CheckoutSession is a created Stripe Checkout Session: its id (recorded so a
// later checkout can expire it) and the hosted URL to send the browser to.
type CheckoutSession struct {
	ID  string
	URL string
}

// CreateCheckoutSession creates a Stripe Checkout Session in subscription
// mode for p and returns its id and hosted URL for the caller to redirect the
// browser to. Errors when the client is disabled or p.Interval has no
// configured price.
func (c *Client) CreateCheckoutSession(ctx context.Context, p CheckoutParams) (CheckoutSession, error) {
	if !c.Enabled() {
		return CheckoutSession{}, ErrBillingDisabled
	}
	priceID, ok := c.PriceID(p.Interval)
	if !ok {
		return CheckoutSession{}, fmt.Errorf("%w: %q", ErrPriceNotConfigured, p.Interval)
	}
	sess, err := c.sdk.V1CheckoutSessions.Create(ctx, checkoutSessionParams(p, priceID))
	if err != nil {
		return CheckoutSession{}, fmt.Errorf("billing: create checkout session: %w", err)
	}
	return CheckoutSession{ID: sess.ID, URL: sess.URL}, nil
}

// ErrCheckoutSessionCompleted is returned by ExpireCheckoutSession when the
// session could not be expired because the customer already paid it: the
// namespace has (or is about to have) a subscription from that session.
var ErrCheckoutSessionCompleted = errors.New("billing: checkout session already completed")

// ExpireCheckoutSession expires an open Checkout Session so it can no longer
// be paid. A session that is already expired, or that Stripe does not know
// (e.g. created under the other API mode's key), is a success: either way it
// can no longer be paid. A session the customer already paid returns
// ErrCheckoutSessionCompleted.
//
// Stripe refuses to expire any session that is not open, and its error does
// not say which terminal state it is in, so a failed expire is followed by a
// retrieve that asks. expireOutcome holds the decision.
func (c *Client) ExpireCheckoutSession(ctx context.Context, id string) error {
	if !c.Enabled() {
		return ErrBillingDisabled
	}
	_, expireErr := c.sdk.V1CheckoutSessions.Expire(ctx, id, nil)
	if expireErr == nil {
		return nil
	}
	sess, err := c.sdk.V1CheckoutSessions.Retrieve(ctx, id, nil)
	if err != nil {
		var se *stripe.Error
		if errors.As(err, &se) && se.Code == stripe.ErrorCodeResourceMissing {
			return nil
		}
		return fmt.Errorf("billing: expire checkout session %s: %w (status lookup: %v)", id, expireErr, err)
	}
	return expireOutcome(id, sess.Status, expireErr)
}

// expireOutcome maps a session's status after a failed expire call to
// ExpireCheckoutSession's result. Split out so the decision is unit-testable
// without a live Stripe backend, like checkoutSessionParams.
func expireOutcome(id string, status stripe.CheckoutSessionStatus, expireErr error) error {
	switch status {
	case stripe.CheckoutSessionStatusExpired:
		return nil
	case stripe.CheckoutSessionStatusComplete:
		return ErrCheckoutSessionCompleted
	default:
		return fmt.Errorf("billing: expire checkout session %s (status %q): %w", id, status, expireErr)
	}
}

// EnsureCustomer creates a Stripe customer for ns and returns its id. Used
// to pre-create the billing customer the first time a namespace starts
// checkout (see httpapi.Server.StartCheckout), rather than waiting for
// Checkout to create one and the webhook to record it -- simpler to reason
// about, and it lets the customer-portal issue work for a namespace that
// has started checkout but not yet finished paying. email, when non-empty,
// prefills the customer's contact address.
func (c *Client) EnsureCustomer(ctx context.Context, ns, email string) (string, error) {
	if !c.Enabled() {
		return "", ErrBillingDisabled
	}
	params := &stripe.CustomerCreateParams{
		Metadata: map[string]string{"namespace": ns},
	}
	if email != "" {
		params.Email = stripe.String(email)
	}
	cust, err := c.sdk.V1Customers.Create(ctx, params)
	if err != nil {
		return "", fmt.Errorf("billing: create customer: %w", err)
	}
	return cust.ID, nil
}
