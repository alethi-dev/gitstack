package email

import (
	"context"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
)

// inviteSendTimeout bounds one background invite send including the whole
// retry budget (3 attempts with sub-second backoff normally finishes in a
// few seconds; the headroom covers slow networks).
const inviteSendTimeout = 2 * time.Minute

// SendInvite renders the invite email and sends it synchronously (with the
// client's retry/backoff policy). In log-only dev mode (no API key,
// Enabled() == false) it logs the rendered email and returns nil even though
// no mail was sent, so callers persisting a "sent" delivery status must gate
// it on Enabled().
func (c *Client) SendInvite(ctx context.Context, inv Invite) error {
	msg, err := RenderInvite(inv)
	if err != nil {
		return err
	}
	if err := c.Send(ctx, msg); err != nil {
		return err
	}
	if c.Enabled() {
		log.InfoContext(ctx, "email: invite sent", "to", msg.To)
	}
	return nil
}

// SendInviteAsync is the fire-and-forget seam for invite creation: it
// returns immediately and never surfaces an error to the caller, so a
// Resend outage can never fail (or lose) the already-committed invite.
// The send runs in the background, detached from the caller's request
// context, with bounded retries; failures are logged. done, when non-nil,
// receives the final result exactly once so the caller can record delivery
// state for the invites settings page. In log-only dev mode (no API key,
// Enabled() == false) done receives nil without any mail being sent, so a
// caller persisting a "sent" status must gate it on Enabled().
func (c *Client) SendInviteAsync(inv Invite, done func(error)) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), inviteSendTimeout)
		defer cancel()
		err := c.SendInvite(ctx, inv)
		if err != nil {
			// No recipient address: an Error line goes to PostHog with
			// its attributes. The inviter and the expiry find the invite.
			log.Error("email: invite send failed",
				"inviter", inv.InviterHandle,
				"expires", inv.ExpiresAt.UTC().Format(time.RFC3339),
				"err", err,
			)
		}
		if done != nil {
			done(err)
		}
	}()
}
