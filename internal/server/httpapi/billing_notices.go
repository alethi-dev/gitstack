package httpapi

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/email"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// The billing grace warnings (docs/design/2026-11-21-transactional-email.md,
// "The grace sweep"): when a payment fails, a few days before the namespace
// goes read-only, and when it has. Stripe sends its own receipts and
// failed-payment mail; these say what happens in GitStack.
//
// They go to the namespace's owners and admins (an org), or the account
// itself (a personal namespace), at their contact emails. Each stage goes
// to each person once per grace period: the outbox key names the
// subscription, its grace deadline (set once per period, never moved),
// the stage and the person, and the outbox queues a key once. The billing
// sweep sends them; it is a cluster job, and two sweeps at once queue the
// same keys, which is still one email each.

// graceReminderLead is how long before the deadline the reminder goes out.
const graceReminderLead = 3 * 24 * time.Hour

// graceStageName names a stage in the outbox key.
func graceStageName(stage email.GraceStage) string {
	switch stage {
	case email.GraceStarted:
		return "started"
	case email.GraceEnding:
		return "ending"
	default:
		return "readonly"
	}
}

// graceStageAt is the stage a running grace window ending at until is in
// at now: started until the reminder lead, ending after.
func graceStageAt(until, now time.Time) email.GraceStage {
	if until.Sub(now) <= graceReminderLead {
		return email.GraceEnding
	}
	return email.GraceStarted
}

// graceNoticesOnce sends the started and ending warnings for every
// subscription in a running grace window whose namespace is billed through
// Stripe. A comped (manually managed) namespace never goes read-only, so it
// gets none. Only the stage the window is in now is sent: a server that was
// down when the window opened sends the reminder, not a late "payment
// failed" beside it.
func (s *Server) graceNoticesOnce(ctx context.Context) {
	if s.notices == nil || s.billingStore == nil || s.plans == nil {
		return
	}
	now := time.Now().UTC()
	subs, err := s.billingStore.InGrace(ctx, now)
	if err != nil {
		log.WarnContext(ctx, "grace notices: list subscriptions in grace", "err", err)
		return
	}
	for _, sub := range subs {
		if ctx.Err() != nil {
			return
		}
		owner, err := s.plans.ResolveOwner(ctx, sub.Namespace)
		if err != nil {
			log.WarnContext(ctx, "grace notices: resolve owner", "subscription", sub.ID, "namespace", sub.Namespace, "err", err)
			continue
		}
		if _, managedBy, exists, err := s.plans.Info(ctx, owner.Handle); err != nil {
			log.WarnContext(ctx, "grace notices: plan info", "namespace", owner.Handle, "err", err)
			continue
		} else if exists && managedBy == plans.ManagedManual {
			continue
		}
		s.sendGraceNotice(ctx, sub, owner, graceStageAt(sub.GraceUntil, now))
	}
}

// graceReadOnlyNotice is the billing sweep's hook for a namespace its grace
// expiry left on Free (just demoted, or found demoted already): the
// read-only warning, once per grace period.
func (s *Server) graceReadOnlyNotice(ctx context.Context, sub billing.Subscription, owner plans.Owner) {
	s.sendGraceNotice(ctx, sub, owner, email.GraceReadOnly)
}

// sendGraceNotice queues stage's warning about sub to each of owner's
// billing contacts not sent it yet.
func (s *Server) sendGraceNotice(ctx context.Context, sub billing.Subscription, owner plans.Owner, stage email.GraceStage) {
	if s.notices == nil || sub.GraceUntil.IsZero() {
		return
	}
	personal := owner.Kind != "org"
	billingPath := "/settings#billing"
	if !personal {
		billingPath = "/" + url.PathEscape(owner.Handle) + "/-/settings"
	}
	for _, u := range s.graceRecipients(ctx, owner) {
		key := fmt.Sprintf("grace:%s:%d:%s:%s", sub.ID, sub.GraceUntil.Unix(), graceStageName(stage), u.ULID)
		if s.notices.Queued(ctx, key) {
			continue
		}
		s.notices.Grace(ctx, key, s.notices.Contact(ctx, u), email.Grace{
			Stage: stage, Namespace: owner.Handle, Personal: personal,
			Until: sub.GraceUntil, BillingURL: s.notices.URL(billingPath),
		})
	}
}

// graceRecipients is who hears about owner's billing: the account itself,
// or an org's owners and admins (who see its billing banners).
func (s *Server) graceRecipients(ctx context.Context, owner plans.Owner) []*users.User {
	if owner.Kind != "org" {
		if u, ok := s.users.ByHandle(ctx, owner.Handle); ok {
			return []*users.User{u}
		}
		return nil
	}
	if s.orgMembers == nil {
		return nil
	}
	var out []*users.User
	for _, m := range s.orgMembers.ListByOrg(ctx, owner.Handle) {
		if m.Role != registry.OrgRoleOwner && m.Role != registry.OrgRoleAdmin {
			continue
		}
		if u, ok := s.users.ByULID(ctx, m.UserULID); ok {
			out = append(out, u)
		}
	}
	return out
}
