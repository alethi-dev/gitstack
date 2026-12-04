package server

import (
	"context"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/email"
	"github.com/alethi-dev/gitstack/internal/server/identity/invites"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// InviteSender is the async invite-email seam (#171), satisfied by
// *email.Client. Enabled reports whether real sending is configured: in
// log-only dev mode SendInviteAsync's done callback receives nil WITHOUT any
// mail going out, which is why persisted delivery state is gated on Enabled
// here (see the migration comment on invites.delivery_status).
type InviteSender interface {
	Enabled() bool
	SendInviteAsync(inv email.Invite, done func(error))
}

// deliveryWriteTimeout bounds the done-callback's delivery-status write. The
// callback runs on the email client's detached goroutine long after the
// originating request is gone, so it gets its own background context.
const deliveryWriteTimeout = 10 * time.Second

// sendInviteEmail fires the async invite email for a freshly created (or
// re-sent, i.e. token-rotated) invite and keeps invites.delivery_status in
// step:
//
//   - email enabled: 'pending' is written synchronously before the fire,
//     then the background done callback records 'sent' or 'failed' (with
//     truncated error text);
//   - log-only dev mode: the client logs the rendered email and the status
//     is (re)set to 'none' — never 'sent', since nothing was delivered.
//
// It never returns an error and never blocks on the network: the invite row
// is already committed and email is best-effort by design. Status-write
// failures are logged and otherwise swallowed.
//
// Invites without an email address on record — link-only rows (#176, empty
// inv.Email) and free-form label rows alike — are a full no-op: there is no
// recipient, so nothing fires — not even the log-only dev send — and
// delivery_status keeps the 'none' the row was inserted with.
func (s *Server) sendInviteEmail(ctx context.Context, inviter *users.User, inv invites.Invite, link string) {
	if s.opts.InviteEmail == nil || !invites.IsEmail(inv.Email) {
		return
	}
	msg := email.Invite{
		RecipientEmail: inv.Email,
		InviterName:    inviter.DisplayName,
		InviterHandle:  inviter.Handle,
		InviteURL:      link,
	}
	if exp, err := time.Parse(time.RFC3339, inv.ExpiresAt); err == nil {
		msg.ExpiresAt = exp
	} else {
		// Leave ExpiresAt zero; the send will fail validation and the
		// failure lands in delivery_status like any other send error.
		log.ErrorContext(ctx, "ui invite email: unparseable expires_at", "invite", inv.ULID, "err", err)
	}
	if !s.opts.InviteEmail.Enabled() {
		if err := s.opts.Invites.SetDeliveryStatus(ctx, inv.ULID, invites.DeliveryNone, ""); err != nil {
			log.ErrorContext(ctx, "ui invite delivery status", "invite", inv.ULID, "err", err)
		}
		s.opts.InviteEmail.SendInviteAsync(msg, nil)
		return
	}
	if err := s.opts.Invites.SetDeliveryStatus(ctx, inv.ULID, invites.DeliveryPending, ""); err != nil {
		log.ErrorContext(ctx, "ui invite delivery status", "invite", inv.ULID, "err", err)
	}
	inviteULID := inv.ULID
	s.opts.InviteEmail.SendInviteAsync(msg, func(sendErr error) {
		wctx, cancel := context.WithTimeout(context.Background(), deliveryWriteTimeout)
		defer cancel()
		status, errText := invites.DeliverySent, ""
		if sendErr != nil {
			status, errText = invites.DeliveryFailed, sendErr.Error()
		}
		if err := s.opts.Invites.SetDeliveryStatus(wctx, inviteULID, status, errText); err != nil {
			log.Error("ui invite delivery status", "invite", inviteULID, "status", status, "err", err)
		}
	})
}
