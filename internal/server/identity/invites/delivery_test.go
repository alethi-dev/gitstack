package invites

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func getInvite(t *testing.T, svc *Service, inviterULID, ulid string) Invite {
	t.Helper()
	list, err := svc.ListByInviter(context.Background(), inviterULID)
	if err != nil {
		t.Fatalf("ListByInviter: %v", err)
	}
	for _, inv := range list {
		if inv.ULID == ulid {
			return inv
		}
	}
	t.Fatalf("invite %s not found in listing", ulid)
	return Invite{}
}

func TestSetDeliveryStatusTransitions(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)
	ctx := context.Background()

	inv, _, err := svc.Create(ctx, alice, "friend@example.com")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Fresh rows carry the schema default.
	if got := getInvite(t, svc, alice.ULID, inv.ULID); got.DeliveryStatus != DeliveryNone || got.DeliveryError != "" {
		t.Fatalf("fresh invite delivery = %q/%q; want none/empty", got.DeliveryStatus, got.DeliveryError)
	}

	// fire -> pending
	if err := svc.SetDeliveryStatus(ctx, inv.ULID, DeliveryPending, ""); err != nil {
		t.Fatalf("SetDeliveryStatus(pending): %v", err)
	}
	if got := getInvite(t, svc, alice.ULID, inv.ULID); got.DeliveryStatus != DeliveryPending {
		t.Errorf("delivery = %q; want pending", got.DeliveryStatus)
	}

	// done(nil) -> sent; any stale error text is cleared
	if err := svc.SetDeliveryStatus(ctx, inv.ULID, DeliverySent, "ignored for non-failed"); err != nil {
		t.Fatalf("SetDeliveryStatus(sent): %v", err)
	}
	if got := getInvite(t, svc, alice.ULID, inv.ULID); got.DeliveryStatus != DeliverySent || got.DeliveryError != "" {
		t.Errorf("delivery = %q/%q; want sent/empty", got.DeliveryStatus, got.DeliveryError)
	}

	// done(err) -> failed + error text
	if err := svc.SetDeliveryStatus(ctx, inv.ULID, DeliveryFailed, "resend returned status 500"); err != nil {
		t.Fatalf("SetDeliveryStatus(failed): %v", err)
	}
	got := getInvite(t, svc, alice.ULID, inv.ULID)
	if got.DeliveryStatus != DeliveryFailed || got.DeliveryError != "resend returned status 500" {
		t.Errorf("delivery = %q/%q; want failed/error text", got.DeliveryStatus, got.DeliveryError)
	}

	// back to none clears the error (re-send in log-only mode)
	if err := svc.SetDeliveryStatus(ctx, inv.ULID, DeliveryNone, ""); err != nil {
		t.Fatalf("SetDeliveryStatus(none): %v", err)
	}
	if got := getInvite(t, svc, alice.ULID, inv.ULID); got.DeliveryStatus != DeliveryNone || got.DeliveryError != "" {
		t.Errorf("delivery = %q/%q; want none/empty", got.DeliveryStatus, got.DeliveryError)
	}
}

func TestSetDeliveryStatusValidatesAndTruncates(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)
	ctx := context.Background()

	inv, _, err := svc.Create(ctx, alice, "friend@example.com")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := svc.SetDeliveryStatus(ctx, inv.ULID, "bounced", ""); err == nil {
		t.Error("SetDeliveryStatus accepted an out-of-set status")
	}
	if err := svc.SetDeliveryStatus(ctx, "01NOPE", DeliverySent, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetDeliveryStatus(unknown ulid) = %v; want ErrNotFound", err)
	}

	// Long failure text is truncated rune-safely; multibyte runes at the
	// boundary must not be split into invalid UTF-8.
	long := strings.Repeat("eé", maxDeliveryErrorRunes) // 2x the rune budget
	if err := svc.SetDeliveryStatus(ctx, inv.ULID, DeliveryFailed, long); err != nil {
		t.Fatalf("SetDeliveryStatus(long): %v", err)
	}
	got := getInvite(t, svc, alice.ULID, inv.ULID)
	if runes := []rune(got.DeliveryError); len(runes) != maxDeliveryErrorRunes {
		t.Errorf("delivery_error = %d runes; want %d", len(runes), maxDeliveryErrorRunes)
	}
	if !strings.HasPrefix(long, got.DeliveryError) {
		t.Error("truncated delivery_error is not a prefix of the original")
	}
}

func TestRotateTokenKillsOldLinkAndKeepsSlot(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)
	ctx := context.Background()

	inv, oldRaw, err := svc.Create(ctx, alice, "friend@example.com")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	usedBefore, err := svc.Used(ctx, alice.ULID)
	if err != nil {
		t.Fatalf("Used: %v", err)
	}

	rotated, newRaw, err := svc.RotateToken(ctx, alice, inv.ULID)
	if err != nil {
		t.Fatalf("RotateToken: %v", err)
	}
	if newRaw == "" || newRaw == oldRaw {
		t.Fatalf("RotateToken returned raw token %q; want a fresh non-empty token", newRaw)
	}
	if rotated.ULID != inv.ULID || rotated.Email != inv.Email {
		t.Errorf("rotated invite = %+v; want same row", rotated)
	}
	if rotated.ExpiresAt != inv.ExpiresAt {
		t.Errorf("expires_at changed on rotation: %q -> %q", inv.ExpiresAt, rotated.ExpiresAt)
	}

	// The old link is dead...
	if _, err := svc.Peek(ctx, oldRaw); !errors.Is(err, ErrNotFound) {
		t.Errorf("Peek(old token) = %v; want ErrNotFound", err)
	}
	if _, err := svc.Claim(ctx, oldRaw); !errors.Is(err, ErrNotFound) {
		t.Errorf("Claim(old token) = %v; want ErrNotFound", err)
	}
	// ...and the new one is claimable exactly once.
	claimed, err := svc.Claim(ctx, newRaw)
	if err != nil {
		t.Fatalf("Claim(new token): %v", err)
	}
	if claimed.ULID != inv.ULID {
		t.Errorf("claimed %s; want %s", claimed.ULID, inv.ULID)
	}
	if _, err := svc.Claim(ctx, newRaw); !errors.Is(err, ErrNotPending) {
		t.Errorf("second Claim(new token) = %v; want ErrNotPending", err)
	}

	// Quota accounting untouched: the row kept its slot through rotation
	// (pending before, accepted after — both consume one slot).
	usedAfter, err := svc.Used(ctx, alice.ULID)
	if err != nil {
		t.Fatalf("Used: %v", err)
	}
	if usedAfter != usedBefore {
		t.Errorf("used slots changed across rotation+claim: %d -> %d", usedBefore, usedAfter)
	}
}

func TestRotateTokenAuthorization(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)
	bob := seedUser(t, us, "bob", false)
	ctx := context.Background()

	inv, oldRaw, err := svc.Create(ctx, alice, "friend@example.com")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Someone else's invite is indistinguishable from a missing one.
	if _, _, err := svc.RotateToken(ctx, bob, inv.ULID); !errors.Is(err, ErrNotFound) {
		t.Errorf("RotateToken(bob, alice's invite) = %v; want ErrNotFound", err)
	}
	if _, _, err := svc.RotateToken(ctx, alice, "01NOPE"); !errors.Is(err, ErrNotFound) {
		t.Errorf("RotateToken(unknown) = %v; want ErrNotFound", err)
	}
	// A failed rotation must not have touched the stored hash.
	if _, err := svc.Peek(ctx, oldRaw); err != nil {
		t.Errorf("Peek(old token) after refused rotations = %v; want claimable", err)
	}
}

func TestRotateTokenDeliveryStatusGate(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)
	ctx := context.Background()

	cases := []struct {
		status  string
		errText string
		allowed bool
	}{
		{DeliveryNone, "", true},
		{DeliveryFailed, "resend returned status 500", true},
		{DeliveryPending, "", false},
		{DeliverySent, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.status, func(t *testing.T) {
			inv, oldRaw, err := svc.Create(ctx, alice, tc.status+"@example.com")
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			if tc.status != DeliveryNone {
				if err := svc.SetDeliveryStatus(ctx, inv.ULID, tc.status, tc.errText); err != nil {
					t.Fatalf("SetDeliveryStatus(%s): %v", tc.status, err)
				}
			}
			_, newRaw, err := svc.RotateToken(ctx, alice, inv.ULID)
			if tc.allowed {
				if err != nil {
					t.Fatalf("RotateToken(delivery %s) = %v; want success", tc.status, err)
				}
				if newRaw == "" || newRaw == oldRaw {
					t.Errorf("RotateToken(delivery %s) raw token %q; want a fresh token", tc.status, newRaw)
				}
				return
			}
			if !errors.Is(err, ErrNotPending) {
				t.Fatalf("RotateToken(delivery %s) = %v; want ErrNotPending", tc.status, err)
			}
			// A refused rotation must not have touched the stored hash.
			if _, err := svc.Peek(ctx, oldRaw); err != nil {
				t.Errorf("Peek(old token) after refused rotation = %v; want claimable", err)
			}
		})
	}
}

func TestRotateTokenRefusesLinkOnly(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)
	ctx := context.Background()

	// Link-only invite: empty email, delivery status stays at the schema
	// default ('none'). Rotation must refuse — there is nothing to
	// re-send, and rotating would kill the already-shared link.
	inv, oldRaw, err := svc.Create(ctx, alice, "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, _, err := svc.RotateToken(ctx, alice, inv.ULID); !errors.Is(err, ErrLinkOnly) {
		t.Fatalf("RotateToken(link-only) = %v; want ErrLinkOnly", err)
	}
	// The refused rotation must not have touched the stored hash: the
	// original link is still live and claimable.
	if _, err := svc.Peek(ctx, oldRaw); err != nil {
		t.Errorf("Peek(old token) after refused rotation = %v; want claimable", err)
	}
	claimed, err := svc.Claim(ctx, oldRaw)
	if err != nil {
		t.Fatalf("Claim(old token) after refused rotation = %v; want claimable", err)
	}
	if claimed.ULID != inv.ULID {
		t.Errorf("claimed %s; want %s", claimed.ULID, inv.ULID)
	}
}

// TestRotateTokenRefusesLabelRows pins the service-level email-shape gate: a
// label row satisfies the SQL guard (non-empty email column, delivery
// 'none'), so only the IsEmail check in RotateToken stands between a
// re-send request and silently killing the already-shared link.
func TestRotateTokenRefusesLabelRows(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)
	ctx := context.Background()

	inv, oldRaw, err := svc.Create(ctx, alice, "met at the conf")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, _, err := svc.RotateToken(ctx, alice, inv.ULID); !errors.Is(err, ErrLinkOnly) {
		t.Fatalf("RotateToken(label row) = %v; want ErrLinkOnly", err)
	}
	// The refused rotation must not have touched the stored hash.
	if _, err := svc.Peek(ctx, oldRaw); err != nil {
		t.Errorf("Peek(old token) after refused rotation = %v; want claimable", err)
	}
}

func TestFailInterruptedDeliveriesSweepsOnlyPending(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)
	ctx := context.Background()

	seed := func(status, errText string) Invite {
		t.Helper()
		inv, _, err := svc.Create(ctx, alice, status+"@example.com")
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if status != DeliveryNone {
			if err := svc.SetDeliveryStatus(ctx, inv.ULID, status, errText); err != nil {
				t.Fatalf("SetDeliveryStatus(%s): %v", status, err)
			}
		}
		return inv
	}
	none := seed(DeliveryNone, "")
	pending := seed(DeliveryPending, "")
	sent := seed(DeliverySent, "")
	failed := seed(DeliveryFailed, "resend returned status 500")

	n, err := svc.FailInterruptedDeliveries(ctx)
	if err != nil {
		t.Fatalf("FailInterruptedDeliveries: %v", err)
	}
	if n != 1 {
		t.Errorf("FailInterruptedDeliveries swept %d rows; want 1", n)
	}

	// Only the 'pending' row flips, carrying the sweep's error text.
	got := getInvite(t, svc, alice.ULID, pending.ULID)
	if got.DeliveryStatus != DeliveryFailed || got.DeliveryError != "delivery interrupted by a server restart" {
		t.Errorf("swept row delivery = %q/%q; want failed/restart text", got.DeliveryStatus, got.DeliveryError)
	}
	// The other statuses are untouched.
	if got := getInvite(t, svc, alice.ULID, none.ULID); got.DeliveryStatus != DeliveryNone || got.DeliveryError != "" {
		t.Errorf("none row delivery = %q/%q; want none/empty", got.DeliveryStatus, got.DeliveryError)
	}
	if got := getInvite(t, svc, alice.ULID, sent.ULID); got.DeliveryStatus != DeliverySent || got.DeliveryError != "" {
		t.Errorf("sent row delivery = %q/%q; want sent/empty", got.DeliveryStatus, got.DeliveryError)
	}
	if got := getInvite(t, svc, alice.ULID, failed.ULID); got.DeliveryStatus != DeliveryFailed || got.DeliveryError != "resend returned status 500" {
		t.Errorf("failed row delivery = %q/%q; want failed/original text", got.DeliveryStatus, got.DeliveryError)
	}
}

func TestRotateTokenRefusesNonPendingAndExpired(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)
	ctx := context.Background()

	// Revoked invite.
	revoked, _, err := svc.Create(ctx, alice, "revoked@example.com")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := svc.Revoke(ctx, alice.ULID, revoked.ULID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, _, err := svc.RotateToken(ctx, alice, revoked.ULID); !errors.Is(err, ErrNotPending) {
		t.Errorf("RotateToken(revoked) = %v; want ErrNotPending", err)
	}

	// Accepted invite.
	accepted, raw, err := svc.Create(ctx, alice, "accepted@example.com")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := svc.Claim(ctx, raw); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if _, _, err := svc.RotateToken(ctx, alice, accepted.ULID); !errors.Is(err, ErrNotPending) {
		t.Errorf("RotateToken(accepted) = %v; want ErrNotPending", err)
	}

	// Expired invite (still marked pending; the guard is the expiry check).
	expired, _, err := svc.Create(ctx, alice, "expired@example.com")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	svc.WithNow(func() time.Time { return testNow.Add(TTL + time.Hour) })
	if _, _, err := svc.RotateToken(ctx, alice, expired.ULID); !errors.Is(err, ErrNotPending) {
		t.Errorf("RotateToken(expired) = %v; want ErrNotPending", err)
	}
}
