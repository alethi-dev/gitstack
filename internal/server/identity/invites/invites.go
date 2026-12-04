// Package invites owns user-to-user signup invites (#170): issuance with
// per-user quotas, single-use hashed tokens, revocation, expiry, and the
// redemption surface the GitHub OAuth callback drives.
//
// Quota accounting: non-revoked, non-expired invites (pending + accepted)
// consume a slot; revoking a pending invite or letting it expire refunds it.
// Site admins bypass the quota check entirely.
//
// Email delivery itself lives in internal/server/email (#171): creating an
// invite never blocks on delivery. This package persists the delivery
// outcome (delivery_status/delivery_error) and rotates tokens for re-sends.
package invites

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Invite statuses as stored in the invites table.
const (
	StatusPending  = "pending"
	StatusAccepted = "accepted"
	StatusRevoked  = "revoked"
	StatusExpired  = "expired"
)

// Email delivery statuses as stored in invites.delivery_status (#171).
// DeliverySent must only ever be persisted when the email client reports
// Enabled() == true: in log-only dev mode a "send" succeeds without any
// mail going out, and that stays DeliveryNone.
const (
	DeliveryNone    = "none"
	DeliveryPending = "pending"
	DeliverySent    = "sent"
	DeliveryFailed  = "failed"
)

// maxDeliveryErrorRunes bounds persisted delivery_error text. Send errors
// can embed Resend response detail; the UI only needs the head of the
// message. Truncation is rune-based so a multibyte character is never split.
const maxDeliveryErrorRunes = 300

// EmailsPerDay is how many invite emails one inviter may send in a rolling
// day, new invites with an address and re-sends together. Site admins are
// not capped, as they have no invite quota. It
// counts sends, not live invites: a revoked invite refunds its quota slot
// but not its email, so a create and revoke loop cannot mail without end.
// It is the default invite quota, so an inviter can email every invite
// they have in one day. Invites with no address send no email and never
// count.
const EmailsPerDay = 10

// TTL is how long a pending invite stays redeemable. After this the invite
// is treated (and lazily marked) as expired and its quota slot is refunded.
const TTL = 30 * 24 * time.Hour

var (
	// ErrQuotaExhausted is returned by Create when the inviter has no
	// remaining invite slots. There is no self-serve way to raise the
	// quota: the product tells the user to contact us and an admin raises
	// it via gsadmin.
	ErrQuotaExhausted = errors.New("invite quota exhausted")
	// ErrInviterDisabled is returned by Create for disabled accounts.
	ErrInviterDisabled = errors.New("disabled accounts cannot send invites")
	// ErrLabelTooLong is returned by Create when the email/label value
	// exceeds maxLabelBytes. It is the only shape check left on the field:
	// the invite flow is link-first (#176) and the value is optional
	// record-keeping — an email address when email-shaped, a free-form
	// label otherwise.
	ErrLabelTooLong = errors.New("invite label too long")
	// ErrDuplicatePending is returned by Create when the inviter already
	// has a pending, unexpired invite for the same email (compared
	// trimmed and case-insensitively). Revoked, expired, and accepted
	// invites do not block, and only email-shaped values are ever
	// deduplicated — link-only invites (empty email) and free-form labels
	// are exempt. The refusal happens before the insert, so no quota
	// slot is consumed.
	ErrDuplicatePending = errors.New("a pending invite for this email already exists")
	// ErrNotFound is returned when the referenced invite does not exist.
	ErrNotFound = errors.New("invite not found")
	// ErrEmailLimit is returned by Create for an invite with an address,
	// and by RotateToken, when the inviter sent EmailsPerDay invite emails
	// in the last day. Nothing is created or rotated; an invite with no
	// address still can be.
	ErrEmailLimit = errors.New("invite email limit reached")
	// ErrNotPending is returned when the invite exists but is not in a
	// claimable/revocable state (already used, revoked, or expired).
	ErrNotPending = errors.New("invite is not pending")
	// ErrLinkOnly is returned by RotateToken for invites with no email
	// address on record — link-only invites (empty email) and label rows
	// alike: there is nothing to re-send, and rotation would silently
	// kill the link the inviter already shared. Owners who want to
	// invalidate a leaked link should revoke (which refunds the slot) and
	// create a new one.
	ErrLinkOnly = errors.New("link-only invites cannot be re-sent")
)

// maxLabelBytes bounds the stored email/label value. 254 is the classic
// email-length ceiling; labels share it so the field stays one column with
// one rule.
const maxLabelBytes = 254

// emailRE is the same permissive shape the marketing waitlist accepts:
// something@something.tld with no whitespace. The address is delivery
// metadata, not identity, so strict RFC validation buys nothing here.
var emailRE = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)

// IsEmail reports whether an invite's email/label value is email-shaped,
// i.e. whether email delivery, dedupe, and re-send apply to it. Everything
// else stored in the field is a free-form label.
func IsEmail(s string) bool { return emailRE.MatchString(s) }

// Invite is the package's row view. RedeemedAt/RedeemedBy are empty until
// the invite is accepted.
type Invite struct {
	ULID        string
	InviterULID string
	// Email is the optional "who is this for" value: an invitee address
	// (stored lowercased) when email-shaped, otherwise a free-form label
	// the inviter keeps for their own records. Only email-shaped values
	// get email delivery, dedupe, and re-send; use IsEmail to tell them
	// apart.
	Email      string
	Status     string
	CreatedAt  string
	ExpiresAt  string
	RedeemedAt string
	RedeemedBy string
	// DeliveryStatus is the email delivery state (Delivery* constants);
	// DeliveryError carries the truncated failure text when it is
	// DeliveryFailed.
	DeliveryStatus string
	DeliveryError  string
}

// Service is the SQLite-backed invite store + business rules. Reads go to
// the read pool, writes (and read-check-write transactions) to the single
// writer, matching the other identity stores.
type Service struct {
	sqlDB *sql.DB     // write pool (single writer); used by db.Tx
	q     *db.Queries // reads
	qw    *db.Queries // writes
	now   func() time.Time
}

// NewService binds one handle for both reads and writes.
func NewService(sqlDB *sql.DB) *Service {
	return NewServiceRW(sqlDB, sqlDB)
}

// NewServiceRW splits reads onto readDB and writes onto writeDB.
func NewServiceRW(readDB, writeDB *sql.DB) *Service {
	return &Service{sqlDB: writeDB, q: db.New(readDB), qw: db.New(writeDB), now: time.Now}
}

// WithNow overrides the clock (tests only). Returns s for chaining.
func (s *Service) WithNow(now func() time.Time) *Service {
	s.now = now
	return s
}

func (s *Service) nowRFC3339() string {
	return s.now().UTC().Format(time.RFC3339)
}

func inviteFromRow(r db.Invite) Invite {
	return Invite{
		ULID:           r.ULID,
		InviterULID:    r.InviterULID,
		Email:          r.Email,
		Status:         r.Status,
		CreatedAt:      r.CreatedAt,
		ExpiresAt:      r.ExpiresAt,
		RedeemedAt:     r.RedeemedAt,
		RedeemedBy:     r.RedeemedBy,
		DeliveryStatus: r.DeliveryStatus,
		DeliveryError:  r.DeliveryError,
	}
}

// Create issues an invite from inviter and returns the stored invite plus
// the raw single-use token. The raw token exists only in this return value
// (and the link built from it) — the row stores its hash, so the caller
// must surface the link immediately.
//
// email is OPTIONAL (#176, link-first invites) and free-form: empty means a
// link-only invite, an email-shaped value (per IsEmail) is an invitee
// address that email delivery applies to, and anything else is a plain
// label for the inviter's own records ("meetup", "Sarah's roommate").
// Label rows behave exactly like link-only invites everywhere but display:
// no email is ever sent and no dedupe applies. Values longer than
// maxLabelBytes refuse with ErrLabelTooLong.
//
// An email-shaped value is normalized (trimmed, lowercased) and
// deduplicated: when the inviter already has a pending, unexpired invite
// for the same address Create refuses with ErrDuplicatePending and
// consumes no quota slot. Revoked, expired, and accepted invites never
// block a new one. An email-shaped invite is also an email sent: Create
// refuses it with ErrEmailLimit once the inviter sent EmailsPerDay in the
// last day (see EmailsPerDay).
//
// The dedupe check, quota check, and the insert run in one transaction on
// the single-writer pool, so two concurrent Creates cannot both squeeze into
// the last slot (or both pass the dedupe check). Admins skip the quota check
// entirely but are still subject to the dedupe rule.
func (s *Service) Create(ctx context.Context, inviter *users.User, email string) (Invite, string, error) {
	if inviter == nil {
		return Invite{}, "", fmt.Errorf("inviter is required")
	}
	if inviter.Disabled {
		return Invite{}, "", ErrInviterDisabled
	}
	email = strings.TrimSpace(email)
	if len(email) > maxLabelBytes {
		return Invite{}, "", ErrLabelTooLong
	}
	// Only email addresses are case-normalized; a label keeps the casing
	// the inviter typed.
	isEmail := IsEmail(email)
	if isEmail {
		email = strings.ToLower(email)
	}
	rawToken, err := auth.NewToken()
	if err != nil {
		return Invite{}, "", fmt.Errorf("mint invite token: %w", err)
	}
	id, err := ulid.New()
	if err != nil {
		return Invite{}, "", fmt.Errorf("mint invite ulid: %w", err)
	}
	now := s.nowRFC3339()
	inv := Invite{
		ULID:           id,
		InviterULID:    inviter.ULID,
		Email:          email,
		Status:         StatusPending,
		CreatedAt:      now,
		ExpiresAt:      s.now().UTC().Add(TTL).Format(time.RFC3339),
		DeliveryStatus: DeliveryNone,
	}
	err = db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		// Duplicate-pending guard: one live pending invite per email per
		// inviter. Runs inside the transaction on the single-writer pool,
		// so two concurrent Creates for the same address cannot both pass
		// the check. Applies to admins too (it is a hygiene rule, not a
		// quota rule); link-only invites (empty email) and label rows are
		// exempt — two invites labeled "meetup" are a legitimate ask. The
		// query's not-expired predicate makes a prior expiry sweep
		// unnecessary for correctness.
		if isEmail {
			dup, err := q.CountPendingInvitesForEmail(ctx, db.CountPendingInvitesForEmailParams{
				InviterULID: inviter.ULID, Now: now, Email: email,
			})
			if err != nil {
				return err
			}
			if dup > 0 {
				return ErrDuplicatePending
			}
		}
		if !inviter.IsAdmin {
			// Sweep lapsed invites first so their slots are refunded
			// before the count.
			if _, err := q.ExpireInvitesByInviter(ctx, db.ExpireInvitesByInviterParams{
				InviterULID: inviter.ULID, Now: now,
			}); err != nil {
				return err
			}
			used, err := q.CountActiveInvites(ctx, db.CountActiveInvitesParams{
				InviterULID: inviter.ULID, Now: now,
			})
			if err != nil {
				return err
			}
			if used >= int64(inviter.InviteQuota) {
				return ErrQuotaExhausted
			}
			// An address is an email sent, capped per day (EmailsPerDay).
			if isEmail {
				if err := s.spendEmail(ctx, q, inviter.ULID, inv.ULID); err != nil {
					return err
				}
			}
		}
		return q.InsertInvite(ctx, db.InsertInviteParams{
			ULID:        inv.ULID,
			InviterULID: inv.InviterULID,
			Email:       inv.Email,
			TokenHash:   auth.HashToken(rawToken),
			CreatedAt:   inv.CreatedAt,
			ExpiresAt:   inv.ExpiresAt,
		})
	})
	if err != nil {
		return Invite{}, "", err
	}
	return inv, rawToken, nil
}

// spendEmail records an invite email from inviterULID for inviteULID in
// q's transaction: ErrEmailLimit, and nothing recorded, when they sent
// EmailsPerDay in the last day. Their sends older than that are dropped.
func (s *Service) spendEmail(ctx context.Context, q *db.Queries, inviterULID, inviteULID string) error {
	now := s.now().UTC()
	dayAgo := now.Add(-24 * time.Hour)
	if err := q.PruneInviteEmailSends(ctx, db.PruneInviteEmailSendsParams{InviterULID: inviterULID, Before: dayAgo}); err != nil {
		return err
	}
	sent, err := q.CountInviteEmailsSince(ctx, db.CountInviteEmailsSinceParams{InviterULID: inviterULID, Since: dayAgo})
	if err != nil {
		return err
	}
	if sent >= EmailsPerDay {
		return ErrEmailLimit
	}
	return q.InsertInviteEmailSend(ctx, db.InsertInviteEmailSendParams{InviterULID: inviterULID, InviteULID: inviteULID, SentAt: now})
}

// Revoke cancels one of inviterULID's own pending invites, refunding the
// quota slot. Returns ErrNotFound for an unknown invite (or someone else's)
// and ErrNotPending when the invite is not revocable anymore.
func (s *Service) Revoke(ctx context.Context, inviterULID, inviteULID string) error {
	rows, err := s.qw.RevokeInvite(ctx, db.RevokeInviteParams{
		ULID: inviteULID, InviterULID: inviterULID,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		row, err := s.q.GetInviteByULID(ctx, inviteULID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && row.InviterULID != inviterULID) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		return ErrNotPending
	}
	return nil
}

// ListByInviter returns all of inviterULID's invites, newest first, after a
// lazy expiry sweep so lapsed pending invites read as expired.
func (s *Service) ListByInviter(ctx context.Context, inviterULID string) ([]Invite, error) {
	if _, err := s.qw.ExpireInvitesByInviter(ctx, db.ExpireInvitesByInviterParams{
		InviterULID: inviterULID, Now: s.nowRFC3339(),
	}); err != nil {
		return nil, err
	}
	rows, err := s.q.ListInvitesByInviter(ctx, inviterULID)
	if err != nil {
		return nil, err
	}
	out := make([]Invite, 0, len(rows))
	for _, r := range rows {
		out = append(out, inviteFromRow(r))
	}
	return out, nil
}

// Used returns the number of quota slots inviterULID currently consumes
// (accepted + still-live pending invites).
func (s *Service) Used(ctx context.Context, inviterULID string) (int, error) {
	n, err := s.q.CountActiveInvites(ctx, db.CountActiveInvitesParams{
		InviterULID: inviterULID, Now: s.nowRFC3339(),
	})
	return int(n), err
}

// Remaining reports how many invites u can still send. unlimited is true
// for site admins, in which case remaining is meaningless (returned as 0).
func (s *Service) Remaining(ctx context.Context, u *users.User) (remaining int, unlimited bool, err error) {
	if u.IsAdmin {
		return 0, true, nil
	}
	used, err := s.Used(ctx, u.ULID)
	if err != nil {
		return 0, false, err
	}
	remaining = u.InviteQuota - used
	if remaining < 0 {
		remaining = 0
	}
	return remaining, false, nil
}

// Claim atomically consumes a pending, unexpired invite identified by its
// raw token, flipping it to accepted. Exactly one concurrent caller can win.
// Returns the claimed invite; ErrNotFound for an unknown token and
// ErrNotPending for a used/revoked/expired one, or one whose inviter is
// disabled (it stays pending: enabling the inviter brings it back). redeemed_by is stamped
// separately via CompleteRedemption once the new user row exists.
//
// The row is read BEFORE the guarded UPDATE: every field except
// status/redeemed_at is immutable, so the post-claim view is constructed
// locally and a failure between the two statements can no longer strand an
// accepted invite whose ULID the caller never saw. Concurrency safety still
// rests entirely on the guarded UPDATE (exactly one winner).
func (s *Service) Claim(ctx context.Context, rawToken string) (Invite, error) {
	if rawToken == "" {
		return Invite{}, ErrNotFound
	}
	hash := auth.HashToken(rawToken)
	row, err := s.q.GetInviteByTokenHash(ctx, hash)
	if errors.Is(err, sql.ErrNoRows) {
		return Invite{}, ErrNotFound
	}
	if err != nil {
		return Invite{}, err
	}
	now := s.nowRFC3339()
	rows, err := s.qw.ClaimInvite(ctx, db.ClaimInviteParams{TokenHash: hash, Now: now})
	if err != nil {
		return Invite{}, err
	}
	if rows == 0 {
		// Row exists but was not claimable (used/revoked/expired, or lost
		// a concurrent race) — matches the previous semantics exactly.
		return Invite{}, ErrNotPending
	}
	inv := inviteFromRow(row)
	inv.Status = StatusAccepted
	inv.RedeemedAt = now
	return inv, nil
}

// Peek reports whether rawToken identifies a currently claimable invite
// without consuming it. Used by the /invite/<token> landing so dead links
// bounce to the login page with a clear error instead of starting OAuth.
func (s *Service) Peek(ctx context.Context, rawToken string) (Invite, error) {
	if rawToken == "" {
		return Invite{}, ErrNotFound
	}
	row, err := s.q.GetInviteByTokenHash(ctx, auth.HashToken(rawToken))
	if errors.Is(err, sql.ErrNoRows) {
		return Invite{}, ErrNotFound
	}
	if err != nil {
		return Invite{}, err
	}
	inv := inviteFromRow(row)
	if inv.Status != StatusPending || inv.ExpiresAt <= s.nowRFC3339() {
		return Invite{}, ErrNotPending
	}
	// A disabled inviter's invite is not claimable (ClaimInvite).
	if disabled, err := s.q.InviterDisabled(ctx, inv.InviterULID); err != nil {
		return Invite{}, err
	} else if disabled {
		return Invite{}, ErrNotPending
	}
	return inv, nil
}

// CompleteRedemption stamps redeemed_by after the invited user's row has
// been provisioned. Best-effort from the caller's perspective: the invite is
// already accepted, so a failure here loses attribution, not admission.
func (s *Service) CompleteRedemption(ctx context.Context, inviteULID, redeemedBy string) error {
	rows, err := s.qw.SetInviteRedeemedBy(ctx, db.SetInviteRedeemedByParams{
		RedeemedBy: redeemedBy, ULID: inviteULID,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

// Release reverts a just-claimed invite back to pending when user
// provisioning failed after the claim, so the slot is not burned by a
// redemption that admitted nobody. Guarded: only accepted invites that were
// never stamped with a redeemer flip back.
func (s *Service) Release(ctx context.Context, inviteULID string) error {
	_, err := s.qw.ReleaseInvite(ctx, inviteULID)
	return err
}

// SetDeliveryStatus records the email delivery state for one invite:
// DeliveryPending when a real send is fired, then DeliverySent or
// DeliveryFailed (with the failure text, truncated) from the send's done
// callback; DeliveryNone re-marks a log-only "send". Writers must gate
// DeliverySent on the email client's Enabled() — see the Delivery*
// constants. Last write wins by design: the synchronous fire and its done
// callback are the only writers.
func (s *Service) SetDeliveryStatus(ctx context.Context, inviteULID, status, deliveryErr string) error {
	switch status {
	case DeliveryNone, DeliveryPending, DeliverySent, DeliveryFailed:
	default:
		return fmt.Errorf("invalid delivery status %q", status)
	}
	if status != DeliveryFailed {
		deliveryErr = ""
	} else if runes := []rune(deliveryErr); len(runes) > maxDeliveryErrorRunes {
		deliveryErr = string(runes[:maxDeliveryErrorRunes])
	}
	rows, err := s.qw.SetInviteDeliveryStatus(ctx, db.SetInviteDeliveryStatusParams{
		DeliveryStatus: status, DeliveryError: deliveryErr, ULID: inviteULID,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

// FailInterruptedDeliveries flips every DeliveryPending row to
// DeliveryFailed with a fixed interrupted-by-restart delivery_error,
// returning the number of rows swept. It must run once at startup, before
// any sends fire: a 'pending' row can only outlive its send goroutine via
// process death, so at startup every 'pending' row is provably dead —
// while calling this with sends in flight would falsely fail them.
func (s *Service) FailInterruptedDeliveries(ctx context.Context) (int64, error) {
	return s.qw.FailInterruptedInviteDeliveries(ctx)
}

// Stats is one user's invite impact (#172): the direct numbers off their
// invites plus the size of their whole invite subtree.
type Stats struct {
	// Sent is every invite the user ever issued, regardless of outcome.
	Sent int
	// Accepted is how many of those were redeemed (pending, revoked, and
	// expired invites are excluded).
	Accepted int
	// TransitiveAccepted counts every provisioned account in the user's
	// invite subtree at any depth — direct invitees, their invitees, and
	// so on. It is derived from users.invited_by, so it counts accounts
	// that exist NOW: it can drift below Accepted if a redeemed account
	// was later deleted.
	TransitiveAccepted int
}

// StatsFor computes inviterULID's invite stats. The transitive count is a
// recursive CTE over users.invited_by, computed on demand — fine at launch
// scale, and the natural place to swap in a denormalized counter if it ever
// shows up on hot pages. The empty-ULID guard is load-bearing: invited_by
// is "" on every organically-signed-up account, so an empty root would seed
// the subtree walk with all of them.
func (s *Service) StatsFor(ctx context.Context, inviterULID string) (Stats, error) {
	if inviterULID == "" {
		return Stats{}, fmt.Errorf("inviter ulid is required")
	}
	sent, err := s.q.CountInvitesByInviter(ctx, inviterULID)
	if err != nil {
		return Stats{}, err
	}
	accepted, err := s.q.CountAcceptedInvitesByInviter(ctx, inviterULID)
	if err != nil {
		return Stats{}, err
	}
	descendants, err := s.q.CountInviteDescendants(ctx, inviterULID)
	if err != nil {
		return Stats{}, err
	}
	return Stats{
		Sent:               int(sent),
		Accepted:           int(accepted),
		TransitiveAccepted: int(descendants),
	}, nil
}

// RotateToken replaces the single-use token on one of inviter's own
// live pending invites, returning the refreshed invite plus the NEW raw
// token. Only the token's hash is stored, so a re-send can never reuse the
// original link: rotation preserves the single-use property and kills the
// old link the moment the guarded UPDATE commits. The row keeps its quota
// slot and its original expires_at.
//
// Rotation exists only for re-send, so it is also gated on delivery
// status: only DeliveryFailed and DeliveryNone rows rotate ('none' covers
// email-bearing rows created while the email client was dormant).
// DeliverySent means the mail was delivered and DeliveryPending means a
// send is in flight; both refuse through the same zero-rows path below.
// Rows without an email address on record — link-only (empty email) and
// label rows alike — never rotate regardless of delivery status: there is
// nothing to re-send, and rotation would only kill the already-shared
// link. They refuse with ErrLinkOnly.
//
// Rotation races safely against a concurrent claim of the old link: the
// single writer serializes them, so either the claim wins (rotation then
// sees a non-pending row and returns ErrNotPending) or the rotation wins
// (the claim's hash lookup misses and the invitee sees a dead link).
// Returns ErrNotFound for an unknown invite (or someone else's),
// ErrLinkOnly for an invite with no email address on record,
// ErrNotPending when the invite is used, revoked, or expired, or when its
// delivery status forbids rotation, and ErrEmailLimit when the inviter sent
// EmailsPerDay invite emails in the last day (the re-send is one more).
func (s *Service) RotateToken(ctx context.Context, inviter *users.User, inviteULID string) (Invite, string, error) {
	if inviter == nil {
		return Invite{}, "", fmt.Errorf("inviter is required")
	}
	inviterULID := inviter.ULID
	// The email-shape gate runs on a plain read BEFORE the guarded UPDATE:
	// SQLite cannot express IsEmail, and the email column is immutable
	// after insert, so the read cannot race the update. It also fronts the
	// ownership check, which keeps the zero-rows diagnosis below to a
	// single meaning (not pending / delivery-gated).
	row, err := s.q.GetInviteByULID(ctx, inviteULID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && row.InviterULID != inviterULID) {
		return Invite{}, "", ErrNotFound
	}
	if err != nil {
		return Invite{}, "", err
	}
	if !IsEmail(row.Email) {
		return Invite{}, "", ErrLinkOnly
	}
	rawToken, err := auth.NewToken()
	if err != nil {
		return Invite{}, "", fmt.Errorf("mint invite token: %w", err)
	}
	// The re-send's email counts against the cap, in the transaction that
	// rotates, so a refused rotation spends nothing.
	err = db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		rows, err := q.RotateInviteToken(ctx, db.RotateInviteTokenParams{
			TokenHash:   auth.HashToken(rawToken),
			ULID:        inviteULID,
			InviterULID: inviterULID,
			Now:         s.nowRFC3339(),
		})
		if err != nil {
			return err
		}
		if rows == 0 {
			return ErrNotPending
		}
		if inviter.IsAdmin {
			return nil
		}
		return s.spendEmail(ctx, q, inviterULID, inviteULID)
	})
	if err != nil {
		return Invite{}, "", err
	}
	row, err = s.q.GetInviteByULID(ctx, inviteULID)
	if err != nil {
		return Invite{}, "", fmt.Errorf("reload rotated invite: %w", err)
	}
	return inviteFromRow(row), rawToken, nil
}
