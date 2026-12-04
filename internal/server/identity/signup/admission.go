package signup

import (
	"context"
	"errors"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/log"
)

// ErrInviteInvalid is returned by Admission.Admit when a new user arrived
// with an invite token that could not admit them (unknown, already used,
// revoked, or expired) AND the gate would not admit them either. The HTTP
// layer maps it to /login?err=invite_invalid.
var ErrInviteInvalid = errors.New("invite invalid")

// ErrInviteNotClaimable is returned by InviteRedeemer.Claim when the token is
// unknown, already used, revoked, or expired, as opposed to an operational
// failure (DB down), which must NOT be reported to the user as a dead invite.
var ErrInviteNotClaimable = errors.New("invite not claimable")

// ErrSignupThrottled is returned by Admission.Admit when a new account would
// be admitted by the open gate but the account-creation velocity cap is
// exhausted (#201). The HTTP layer maps it to signup_throttled; retrying
// later succeeds once the cap refills. Existing users, invited users, and
// non-open signup modes are never throttled.
var ErrSignupThrottled = errors.New("signup throttled")

// Throttler bounds the rate of account creation in open signup mode (#201).
// Consulted only for genuinely new users admitted by the open gate: existing
// users just sign in, invite redemptions ride the invite path's own per-user
// quota, and closed/allowlist admissions are operator-bounded already.
type Throttler interface {
	// AllowSignup reports whether one more account creation fits the
	// budget, consuming from it when it does.
	AllowSignup() bool
}

// InviteRedeemer is the invite-redemption slice of the invites service.
// Kept as a local interface so this package does not import invites.
type InviteRedeemer interface {
	// Claim atomically consumes a pending, unexpired invite token and
	// returns the invite's ULID and the inviter's user ULID. Exactly one
	// concurrent caller can win a given token.
	Claim(ctx context.Context, rawToken string) (inviteULID, inviterULID string, err error)
	// CompleteRedemption stamps the redeeming user's ULID after
	// provisioning.
	CompleteRedemption(ctx context.Context, inviteULID, redeemedBy string) error
	// Release reverts a just-claimed invite back to pending when
	// provisioning failed, refunding the inviter's slot.
	Release(ctx context.Context, inviteULID string) error
	// Peek reports whether rawToken is a claimable invite without
	// consuming it, returning the inviter's user ULID; a dead token is
	// ErrInviteNotClaimable.
	Peek(ctx context.Context, rawToken string) (inviterULID string, err error)
}

// Admission is everything that decides whether a new account may be created.
type Admission struct {
	Gate Gate
	// Invites is the invite-redemption surface. Optional: nil disables
	// invite handling (an invite token is then ignored).
	Invites InviteRedeemer
	// Throttle is the account-creation velocity cap. Optional: nil
	// disables throttling.
	Throttle Throttler
}

// Admitted is a granted admission. When an invite admitted the signup it
// names the invite and the inviter, and the caller settles the claim once
// the account exists (Complete) or failed to be created (Release).
type Admitted struct {
	// InviteULID is the claimed invite, "" when no invite was used.
	InviteULID string
	// InvitedBy is the inviter's user ULID, "" when no invite was used.
	InvitedBy string

	invites InviteRedeemer
}

// Check reports whether the new account req describes would be admitted
// now, spending nothing: no invite is claimed and no throttle slot taken.
// A signup checks when the provider has vouched for the person, before they
// pick a handle, and Admit decides again when the account is made. The
// throttle is left to Admit, since asking it spends a slot.
func (a Admission) Check(ctx context.Context, req Request, inviteToken string) error {
	gateErr := a.Gate.Decide(req)
	if gateErr == nil || inviteToken == "" || a.Invites == nil {
		return gateErr
	}
	if _, err := a.Invites.Peek(ctx, inviteToken); err != nil {
		if errors.Is(err, ErrInviteNotClaimable) {
			return fmt.Errorf("%w: %v", ErrInviteInvalid, err)
		}
		return fmt.Errorf("invite peek: %w", err)
	}
	return nil
}

// Admit decides whether the new account req describes may be created, and
// spends what admission costs: an invite's single use, a throttle slot. Call
// it only for a genuinely new user, right before creating the account.
//
// A valid invite admits regardless of the gate: invites are an additional
// admission path. The claim runs even when the gate would admit anyway, so
// invited_by is recorded in open and allowlist modes too.
func (a Admission) Admit(ctx context.Context, req Request, inviteToken string) (Admitted, error) {
	gateErr := a.Gate.Decide(req)
	var adm Admitted
	if inviteToken != "" && a.Invites != nil {
		id, inviter, claimErr := a.Invites.Claim(ctx, inviteToken)
		switch {
		case claimErr == nil:
			adm = Admitted{InviteULID: id, InvitedBy: inviter, invites: a.Invites}
		case gateErr != nil:
			// The invite was this user's only way in and it is dead:
			// surface the invite-specific error, not the generic gate one.
			// Operational failures (DB down) are NOT dead invites; they
			// propagate as-is so the HTTP layer logs and 500s instead of
			// telling the user their live invite is invalid.
			if errors.Is(claimErr, ErrInviteNotClaimable) {
				return Admitted{}, fmt.Errorf("%w: %v", ErrInviteInvalid, claimErr)
			}
			return Admitted{}, fmt.Errorf("invite claim: %w", claimErr)
		default:
			// The gate admits the user anyway; a stale invite cookie must
			// not block the signup.
			log.InfoContext(ctx, "invite claim failed for gate-admitted signup",
				"method", string(req.Method), "github_login", req.GitHubLogin, "err", claimErr)
		}
	}
	if gateErr != nil && adm.InviteULID == "" {
		return Admitted{}, gateErr
	}

	// Account-creation velocity cap (#201). Runs after the gate and the
	// invite claim so only signups admitted by the OPEN gate are subject to
	// it: closed and allowlist modes are operator-bounded, and an invited
	// user is on the invite path's own per-user quota.
	if adm.InviteULID == "" && a.Gate.OpenMode() &&
		a.Throttle != nil && !a.Throttle.AllowSignup() {
		return Admitted{}, ErrSignupThrottled
	}
	return adm, nil
}

// Release refunds a claimed invite after the account could not be created,
// so the invite is not burned by a signup that admitted nobody. A no-op when
// no invite was claimed.
func (a Admitted) Release(ctx context.Context) {
	if a.InviteULID == "" || a.invites == nil {
		return
	}
	if err := a.invites.Release(ctx, a.InviteULID); err != nil {
		log.ErrorContext(ctx, "invite release after failed signup",
			"invite", a.InviteULID, "err", err)
	}
}

// Complete stamps the new account on the claimed invite. Attribution only:
// the invite is already accepted, so a failure is logged, never returned.
// A no-op when no invite was claimed.
func (a Admitted) Complete(ctx context.Context, userULID string) {
	if a.InviteULID == "" || a.invites == nil {
		return
	}
	if err := a.invites.CompleteRedemption(ctx, a.InviteULID, userULID); err != nil {
		log.ErrorContext(ctx, "invite redemption stamp failed",
			"invite", a.InviteULID, "user", userULID, "err", err)
	}
}
