package billing

import (
	"context"
	"errors"

	"github.com/stripe/stripe-go/v82"
)

// ErrNoBillingCustomer is returned by callers that need an existing Stripe
// customer (the portal session flow) when a namespace has never checked
// out. Store.CustomerByNamespace itself models "no customer yet" as (nil,
// nil) -- deliberately not an error there, since an unpurchased namespace is
// the common case -- so this sentinel exists at the layer that DOES require
// one (httpapi.Server.StartPortal). Defined here, in package billing, rather
// than in httpapi so ui/server can check it via errors.Is without importing
// httpapi (which itself imports ui/server elsewhere; the reverse edge would
// cycle).
var ErrNoBillingCustomer = errors.New("billing: no customer for namespace")

// CreatePortalSession returns a Stripe Billing Portal URL for the customer.
// The portal is Stripe-hosted: card updates, invoice history, and
// cancellation all happen there, so this is the only Stripe call the portal
// flow ever needs. Callers must not invoke this on a GET render -- a portal
// session should be minted only in direct response to a user action (see
// httpapi.Server.StartPortal).
func (c *Client) CreatePortalSession(ctx context.Context, customerID, returnURL string) (string, error) {
	if !c.Enabled() {
		return "", errors.New("billing: stripe client is disabled")
	}
	params := &stripe.BillingPortalSessionCreateParams{
		Customer:  stripe.String(customerID),
		ReturnURL: stripe.String(returnURL),
	}
	sess, err := c.sdk.V1BillingPortalSessions.Create(ctx, params)
	if err != nil {
		return "", err
	}
	return sess.URL, nil
}
