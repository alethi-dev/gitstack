package billing

import (
	"context"
	"errors"
	"fmt"

	"github.com/stripe/stripe-go/v82"
)

// UpdateSubscriptionQuantity sets the quantity on the subscription's single
// seat item. Stripe applies its default proration (create_prorations): a
// mid-cycle seat add bills the prorated difference immediately on the next
// invoice, a mid-cycle seat removal credits it back. This method never
// changes that behavior.
//
// The subscription has exactly one item, the Pro seat price, by construction
// (#181), so the first item returned by Stripe is always the seat item. The
// item id itself is not stored locally (billing.Subscription tracks the
// subscription id, not its item id), so this fetches the subscription fresh
// to resolve it rather than assuming a cached value is still current.
func (c *Client) UpdateSubscriptionQuantity(ctx context.Context, subscriptionID string, quantity int64) error {
	if c == nil || c.sdk == nil {
		return errors.New("billing: client not configured")
	}
	sub, err := c.GetSubscription(ctx, subscriptionID)
	if err != nil {
		return fmt.Errorf("fetch subscription %s: %w", subscriptionID, err)
	}
	itemID, err := subscriptionItemID(sub)
	if err != nil {
		return err
	}
	if _, err := c.sdk.V1SubscriptionItems.Update(ctx, itemID, &stripe.SubscriptionItemUpdateParams{
		Quantity: stripe.Int64(quantity),
	}); err != nil {
		return fmt.Errorf("update subscription item %s quantity: %w", itemID, err)
	}
	return nil
}

// CancelSubscription cancels a subscription immediately, with Stripe's
// defaults: no proration credit and no final invoice, so nothing is refunded
// and nothing more is charged. Used when the account that owns it is
// deleted. A subscription that is already over (canceled or
// incomplete_expired), or that Stripe does not know, is a success: either
// way it can no longer bill anyone. Stripe refuses to cancel an ended
// subscription without saying so in a stable error code, so a failed cancel
// is followed by a retrieve that asks, like ExpireCheckoutSession.
func (c *Client) CancelSubscription(ctx context.Context, subscriptionID string) error {
	if !c.Enabled() {
		return ErrBillingDisabled
	}
	_, cancelErr := c.sdk.V1Subscriptions.Cancel(ctx, subscriptionID, nil)
	if cancelErr == nil {
		return nil
	}
	sub, err := c.GetSubscription(ctx, subscriptionID)
	if err != nil {
		var se *stripe.Error
		if errors.As(err, &se) && se.Code == stripe.ErrorCodeResourceMissing {
			return nil
		}
		return fmt.Errorf("billing: cancel subscription %s: %w (status lookup: %v)", subscriptionID, cancelErr, err)
	}
	if IsTerminalStatus(string(sub.Status)) {
		return nil
	}
	return fmt.Errorf("billing: cancel subscription %s (status %q): %w", subscriptionID, sub.Status, cancelErr)
}

// subscriptionItemID resolves the id of a subscription's single seat item.
// Split out from UpdateSubscriptionQuantity so the empty-items branch is
// unit-testable without a live Stripe backend -- the same convention as
// checkoutSessionParams in checkout.go (see TestCheckoutSessionParams in
// checkout_test.go).
func subscriptionItemID(sub *stripe.Subscription) (string, error) {
	if sub.Items == nil || len(sub.Items.Data) == 0 {
		return "", fmt.Errorf("subscription %s has no items", sub.ID)
	}
	return sub.Items.Data[0].ID, nil
}
