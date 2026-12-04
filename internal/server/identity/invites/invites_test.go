package invites

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

var testNow = time.Date(2026, 7, 16, 12, 0, 0, 0, time.UTC)

func newTestService(t *testing.T) (*Service, users.Store) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	svc := NewService(sqlDB).WithNow(func() time.Time { return testNow })
	return svc, users.NewSQLiteStore(sqlDB)
}

func seedUser(t *testing.T, us users.Store, handle string, admin bool) *users.User {
	t.Helper()
	uid, err := ulid.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := us.Add(context.Background(), users.User{
		ULID: uid, Handle: handle, CreatedAt: testNow.Format(time.RFC3339),
		IsAdmin: admin,
	}); err != nil {
		t.Fatalf("seed user %s: %v", handle, err)
	}
	u, ok := us.ByULID(context.Background(), uid)
	if !ok {
		t.Fatalf("seeded user %s not found", handle)
	}
	return u
}

// seedInvitedUser adds a provisioned account with invited_by stamped, as the
// OAuth callback does when a signup redeems an invite.
func seedInvitedUser(t *testing.T, us users.Store, handle, invitedBy string) *users.User {
	t.Helper()
	uid, err := ulid.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := us.Add(context.Background(), users.User{
		ULID: uid, Handle: handle, CreatedAt: testNow.Format(time.RFC3339),
		InvitedBy: invitedBy,
	}); err != nil {
		t.Fatalf("seed invited user %s: %v", handle, err)
	}
	u, ok := us.ByULID(context.Background(), uid)
	if !ok {
		t.Fatalf("seeded user %s not found", handle)
	}
	return u
}

// acceptInvite creates an invite from inviter, claims it, and stamps
// redeemedBy — the full redemption path a provisioned signup takes.
func acceptInvite(t *testing.T, svc *Service, inviter *users.User, redeemedBy string) {
	t.Helper()
	inv, raw, err := svc.Create(context.Background(), inviter, "friend@example.com")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := svc.Claim(context.Background(), raw); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if err := svc.CompleteRedemption(context.Background(), inv.ULID, redeemedBy); err != nil {
		t.Fatalf("CompleteRedemption: %v", err)
	}
}

// TestStatsMultiLevelTree covers the #172 acceptance tree: root invited A
// and B, A invited C — root sees direct 2/2 and a transitive count of 3 —
// plus non-accepted invites excluded from accepted counts, leaf and
// zero-invite users seeing zeros, and a user outside any tree.
func TestStatsMultiLevelTree(t *testing.T) {
	svc, us := newTestService(t)
	root := seedUser(t, us, "root", false)

	// One invite issued long ago that lapsed: counts as sent, not accepted.
	svc.WithNow(func() time.Time { return testNow.Add(-TTL - time.Hour) })
	if _, _, err := svc.Create(context.Background(), root, "lapsed@example.com"); err != nil {
		t.Fatal(err)
	}
	svc.WithNow(func() time.Time { return testNow })
	if _, err := svc.ListByInviter(context.Background(), root.ULID); err != nil {
		t.Fatal(err) // lazy sweep flips the lapsed invite to expired
	}

	// Two accepted invites provision A and B under root; A's accepted
	// invite provisions C under A.
	a := seedInvitedUser(t, us, "aa", root.ULID)
	b := seedInvitedUser(t, us, "bb", root.ULID)
	acceptInvite(t, svc, root, a.ULID)
	acceptInvite(t, svc, root, b.ULID)
	c := seedInvitedUser(t, us, "cc", a.ULID)
	acceptInvite(t, svc, a, c.ULID)

	// A still-pending and a revoked invite from root: sent, not accepted.
	if _, _, err := svc.Create(context.Background(), root, "pending@example.com"); err != nil {
		t.Fatal(err)
	}
	revoked, _, err := svc.Create(context.Background(), root, "revoked@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Revoke(context.Background(), root.ULID, revoked.ULID); err != nil {
		t.Fatal(err)
	}

	// A disjoint user with their own invitee must not leak into root's tree.
	loner := seedUser(t, us, "loner", false)
	lonerKid := seedInvitedUser(t, us, "lonerkid", loner.ULID)
	acceptInvite(t, svc, loner, lonerKid.ULID)

	for _, tc := range []struct {
		who  *users.User
		want Stats
	}{
		{root, Stats{Sent: 5, Accepted: 2, TransitiveAccepted: 3}},
		{a, Stats{Sent: 1, Accepted: 1, TransitiveAccepted: 1}},
		{b, Stats{Sent: 0, Accepted: 0, TransitiveAccepted: 0}},
		{c, Stats{Sent: 0, Accepted: 0, TransitiveAccepted: 0}},
		{loner, Stats{Sent: 1, Accepted: 1, TransitiveAccepted: 1}},
	} {
		got, err := svc.StatsFor(context.Background(), tc.who.ULID)
		if err != nil {
			t.Fatalf("StatsFor(%s): %v", tc.who.Handle, err)
		}
		if got != tc.want {
			t.Errorf("StatsFor(%s) = %+v; want %+v", tc.who.Handle, got, tc.want)
		}
	}
}

func TestStatsDeepChainAndEmptyGuard(t *testing.T) {
	svc, us := newTestService(t)
	root := seedUser(t, us, "root", false)

	// A four-deep chain root -> d1 -> d2 -> d3: every level is in root's
	// subtree exactly once.
	prev := root
	for _, h := range []string{"d1", "d2", "d3"} {
		kid := seedInvitedUser(t, us, h, prev.ULID)
		acceptInvite(t, svc, prev, kid.ULID)
		prev = kid
	}
	got, err := svc.StatsFor(context.Background(), root.ULID)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Stats{Sent: 1, Accepted: 1, TransitiveAccepted: 3}); got != want {
		t.Errorf("root stats = %+v; want %+v", got, want)
	}

	// The empty-ULID guard: '' is the invited_by of every organic account,
	// so it must be refused rather than counting them all as descendants.
	if _, err := svc.StatsFor(context.Background(), ""); err == nil {
		t.Error("StatsFor(\"\") = nil error; want refusal")
	}
}

func TestCreateStoresHashNotRawToken(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)

	inv, raw, err := svc.Create(context.Background(), alice, "friend@example.com")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if raw == "" {
		t.Fatal("no raw token returned")
	}
	if inv.Status != StatusPending {
		t.Errorf("status = %q; want pending", inv.Status)
	}
	if inv.Email != "friend@example.com" {
		t.Errorf("email = %q", inv.Email)
	}
	// The raw token must round-trip through Peek (hash lookup) and never
	// appear in the listing rows.
	if _, err := svc.Peek(context.Background(), raw); err != nil {
		t.Errorf("Peek(raw) = %v; want claimable", err)
	}
	list, err := svc.ListByInviter(context.Background(), alice.ULID)
	if err != nil {
		t.Fatalf("ListByInviter: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("len(list) = %d", len(list))
	}
	if list[0].ExpiresAt != testNow.Add(TTL).Format(time.RFC3339) {
		t.Errorf("expires_at = %q; want created+30d", list[0].ExpiresAt)
	}
}

// TestCreateAcceptsFreeFormLabels covers the email-or-label field: any
// non-email string is stored as a label with the inviter's casing kept (only
// email addresses are lowercased), duplicates are allowed (the dedupe rule is
// email hygiene, not label hygiene), and label rows are link-only for
// delivery purposes. The only shape check left is the length cap.
func TestCreateAcceptsFreeFormLabels(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)

	for _, label := range []string{"nope", "a@b", "two words@example.com", "Sarah's roommate"} {
		inv, raw, err := svc.Create(context.Background(), alice, "  "+label+"  ")
		if err != nil {
			t.Fatalf("Create(%q) err = %v; want label invite", label, err)
		}
		if inv.Email != label {
			t.Errorf("Create(%q).Email = %q; want trimmed original casing", label, inv.Email)
		}
		if inv.DeliveryStatus != DeliveryNone {
			t.Errorf("Create(%q).DeliveryStatus = %q; want %q", label, inv.DeliveryStatus, DeliveryNone)
		}
		if _, err := svc.Peek(context.Background(), raw); err != nil {
			t.Errorf("Peek(label token) = %v; want claimable", err)
		}
	}
	// The same label twice is fine: dedupe applies only to email addresses.
	if _, _, err := svc.Create(context.Background(), alice, "nope"); err != nil {
		t.Errorf("Create(duplicate label) err = %v; want nil", err)
	}
	// An email-shaped value still lowercases on the way in.
	inv, _, err := svc.Create(context.Background(), alice, "Friend@Example.COM")
	if err != nil {
		t.Fatal(err)
	}
	if inv.Email != "friend@example.com" {
		t.Errorf("email-shaped value stored as %q; want lowercased", inv.Email)
	}
}

func TestCreateRejectsLongLabelAndDisabledInviter(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)

	if _, _, err := svc.Create(context.Background(), alice, strings.Repeat("x", maxLabelBytes+1)); !errors.Is(err, ErrLabelTooLong) {
		t.Errorf("Create(overlong label) err = %v; want ErrLabelTooLong", err)
	}
	if _, _, err := svc.Create(context.Background(), alice, strings.Repeat("x", maxLabelBytes)); err != nil {
		t.Errorf("Create(label at the cap) err = %v; want nil", err)
	}

	disabled := *alice
	disabled.Disabled = true
	if _, _, err := svc.Create(context.Background(), &disabled, "x@example.com"); !errors.Is(err, ErrInviterDisabled) {
		t.Errorf("disabled inviter err = %v; want ErrInviterDisabled", err)
	}
}

// TestCreateWithoutEmailIsLinkOnly covers link-first invites (#176): the
// email is optional, an all-whitespace address normalizes to empty, and the
// resulting row is a normal claimable pending invite with delivery 'none'.
func TestCreateWithoutEmailIsLinkOnly(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)

	for _, email := range []string{"", "   "} {
		inv, raw, err := svc.Create(context.Background(), alice, email)
		if err != nil {
			t.Fatalf("Create(%q) err = %v; want link-only invite", email, err)
		}
		if inv.Email != "" {
			t.Errorf("Create(%q).Email = %q; want empty", email, inv.Email)
		}
		if inv.DeliveryStatus != DeliveryNone {
			t.Errorf("Create(%q).DeliveryStatus = %q; want %q", email, inv.DeliveryStatus, DeliveryNone)
		}
		if _, err := svc.Peek(context.Background(), raw); err != nil {
			t.Errorf("Peek(link-only token) = %v; want claimable", err)
		}
	}
	// Link-only invites consume quota slots like any other invite.
	if used, err := svc.Used(context.Background(), alice.ULID); err != nil || used != 2 {
		t.Errorf("Used = %d, %v; want 2", used, err)
	}
}

// TestCreateRefusesDuplicatePending covers the one-live-pending-invite-per-
// email rule: duplicates are blocked case-insensitively and whitespace-
// trimmed without consuming quota, while revoked, expired, and accepted
// invites (and other inviters, and link-only invites) never block.
func TestCreateRefusesDuplicatePending(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)
	bob := seedUser(t, us, "bob", false)

	if _, _, err := svc.Create(context.Background(), alice, "friend@example.com"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Exact, case-flipped, and whitespace-padded resubmissions all refuse.
	for _, email := range []string{"friend@example.com", "FRIEND@Example.COM", "  friend@example.com  "} {
		if _, _, err := svc.Create(context.Background(), alice, email); !errors.Is(err, ErrDuplicatePending) {
			t.Errorf("Create(%q) err = %v; want ErrDuplicatePending", email, err)
		}
	}
	// The refusal consumed no quota slot.
	if used, err := svc.Used(context.Background(), alice.ULID); err != nil || used != 1 {
		t.Errorf("Used after refusals = %d, %v; want 1", used, err)
	}
	// A different inviter is unaffected by alice's pending invite.
	if _, _, err := svc.Create(context.Background(), bob, "friend@example.com"); err != nil {
		t.Errorf("Create(bob, same email) err = %v; want nil", err)
	}
}

func TestCreateAllowsSameEmailAfterRevokeExpiryAndAccept(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)

	// Revoked: the address frees up immediately.
	inv, _, err := svc.Create(context.Background(), alice, "again@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Revoke(context.Background(), alice.ULID, inv.ULID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Create(context.Background(), alice, "again@example.com"); err != nil {
		t.Fatalf("Create after revoke: %v", err)
	}

	// Expired: advance the clock past the TTL; the guard's own expiry
	// predicate must unblock the address even before any lazy sweep runs.
	svc.WithNow(func() time.Time { return testNow.Add(TTL + time.Hour) })
	if _, _, err := svc.Create(context.Background(), alice, "again@example.com"); err != nil {
		t.Fatalf("Create after expiry: %v", err)
	}

	// Accepted: a claimed invite for an address does not block a new one.
	svc.WithNow(func() time.Time { return testNow })
	_, raw, err := svc.Create(context.Background(), alice, "joined@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Claim(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Create(context.Background(), alice, "joined@example.com"); err != nil {
		t.Fatalf("Create after accept: %v", err)
	}
}

func TestQuotaExhaustionAndRevokeRefund(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)
	if alice.InviteQuota != 10 {
		t.Fatalf("default quota = %d; want 10", alice.InviteQuota)
	}

	// Distinct addresses: the duplicate-pending guard would otherwise
	// refuse before the quota is ever reached.
	var lastULID, lastEmail string
	for i := 0; i < 10; i++ {
		email := fmt.Sprintf("friend%d@example.com", i)
		inv, _, err := svc.Create(context.Background(), alice, email)
		if err != nil {
			t.Fatalf("Create #%d: %v", i+1, err)
		}
		lastULID = inv.ULID
		lastEmail = email
	}
	if _, _, err := svc.Create(context.Background(), alice, "eleventh@example.com"); !errors.Is(err, ErrQuotaExhausted) {
		t.Fatalf("11th Create err = %v; want ErrQuotaExhausted", err)
	}
	remaining, unlimited, err := svc.Remaining(context.Background(), alice)
	if err != nil || unlimited || remaining != 0 {
		t.Errorf("Remaining = (%d, %v, %v); want (0, false, nil)", remaining, unlimited, err)
	}

	// Revoking a pending invite refunds the slot; reusing the revoked
	// invite's address also proves a revoked row does not block a new one.
	if err := svc.Revoke(context.Background(), alice.ULID, lastULID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	// The refund is a slot, not an email: alice emailed EmailsPerDay
	// invites today, so the new one waits for tomorrow.
	if _, _, err := svc.Create(context.Background(), alice, lastEmail); !errors.Is(err, ErrEmailLimit) {
		t.Fatalf("Create after refund, same day = %v; want ErrEmailLimit", err)
	}
	svc.WithNow(func() time.Time { return testNow.Add(25 * time.Hour) })
	if _, _, err := svc.Create(context.Background(), alice, lastEmail); err != nil {
		t.Fatalf("Create after refund: %v", err)
	}
}

func TestAdminBypassesQuota(t *testing.T) {
	svc, us := newTestService(t)
	root := seedUser(t, us, "root", true)

	// Distinct addresses: admins bypass the quota but not the
	// duplicate-pending guard.
	for i := 0; i < 12; i++ {
		if _, _, err := svc.Create(context.Background(), root, fmt.Sprintf("friend%d@example.com", i)); err != nil {
			t.Fatalf("admin Create #%d: %v", i+1, err)
		}
	}
	if _, unlimited, err := svc.Remaining(context.Background(), root); err != nil || !unlimited {
		t.Errorf("Remaining(admin) unlimited = %v, err = %v; want true, nil", unlimited, err)
	}
}

func TestClaimIsSingleUse(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)
	inv, raw, err := svc.Create(context.Background(), alice, "friend@example.com")
	if err != nil {
		t.Fatal(err)
	}

	got, err := svc.Claim(context.Background(), raw)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if got.ULID != inv.ULID || got.InviterULID != alice.ULID {
		t.Errorf("claimed %+v; want invite %s by %s", got, inv.ULID, alice.ULID)
	}
	if got.Status != StatusAccepted {
		t.Errorf("claimed status = %q; want %q", got.Status, StatusAccepted)
	}
	if want := testNow.Format(time.RFC3339); got.RedeemedAt != want {
		t.Errorf("claimed redeemed_at = %q; want %q", got.RedeemedAt, want)
	}
	if _, err := svc.Claim(context.Background(), raw); !errors.Is(err, ErrNotPending) {
		t.Errorf("second Claim err = %v; want ErrNotPending", err)
	}
	if _, err := svc.Claim(context.Background(), "no-such-token"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown Claim err = %v; want ErrNotFound", err)
	}

	if err := svc.CompleteRedemption(context.Background(), inv.ULID, "01NEWUSER"); err != nil {
		t.Fatalf("CompleteRedemption: %v", err)
	}
	list, _ := svc.ListByInviter(context.Background(), alice.ULID)
	if list[0].Status != StatusAccepted || list[0].RedeemedBy != "01NEWUSER" {
		t.Errorf("post-redemption row = %+v", list[0])
	}
	// An accepted invite still consumes the quota slot.
	if used, _ := svc.Used(context.Background(), alice.ULID); used != 1 {
		t.Errorf("used = %d; want 1", used)
	}
}

func TestClaimRejectsRevokedAndExpired(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)

	inv, raw, err := svc.Create(context.Background(), alice, "friend@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Revoke(context.Background(), alice.ULID, inv.ULID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Claim(context.Background(), raw); !errors.Is(err, ErrNotPending) {
		t.Errorf("revoked Claim err = %v; want ErrNotPending", err)
	}
	if _, err := svc.Peek(context.Background(), raw); !errors.Is(err, ErrNotPending) {
		t.Errorf("revoked Peek err = %v; want ErrNotPending", err)
	}

	// A second invite that lapses past the TTL: advance the clock.
	_, raw2, err := svc.Create(context.Background(), alice, "friend@example.com")
	if err != nil {
		t.Fatal(err)
	}
	svc.WithNow(func() time.Time { return testNow.Add(TTL + time.Hour) })
	if _, err := svc.Claim(context.Background(), raw2); !errors.Is(err, ErrNotPending) {
		t.Errorf("expired Claim err = %v; want ErrNotPending", err)
	}
	// The lazy sweep marks it expired and refunds the slot.
	list, err := svc.ListByInviter(context.Background(), alice.ULID)
	if err != nil {
		t.Fatal(err)
	}
	var sawExpired bool
	for _, i := range list {
		if i.Status == StatusExpired {
			sawExpired = true
		}
	}
	if !sawExpired {
		t.Errorf("no expired invite in %+v", list)
	}
	if used, _ := svc.Used(context.Background(), alice.ULID); used != 0 {
		t.Errorf("used after expiry+revoke = %d; want 0", used)
	}
}

// An invite from an account that was disabled after sending it redeems no
// one: Peek and Claim refuse it as not pending, and it stays pending, so
// enabling the account again brings the link back.
func TestClaimRefusesADisabledInvitersInvite(t *testing.T) {
	ctx := context.Background()
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)
	_, raw, err := svc.Create(ctx, alice, "friend@example.com")
	if err != nil {
		t.Fatal(err)
	}
	yes, no := true, false
	if _, err := us.SetAccess(ctx, alice.ULID, users.AccessChange{Disabled: &yes}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Peek(ctx, raw); !errors.Is(err, ErrNotPending) {
		t.Errorf("Peek of a disabled inviter's invite = %v; want ErrNotPending", err)
	}
	if _, err := svc.Claim(ctx, raw); !errors.Is(err, ErrNotPending) {
		t.Errorf("Claim of a disabled inviter's invite = %v; want ErrNotPending", err)
	}
	if _, err := us.SetAccess(ctx, alice.ULID, users.AccessChange{Disabled: &no}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Claim(ctx, raw); err != nil {
		t.Errorf("Claim after the inviter is enabled again = %v; want nil", err)
	}
}

// Invite emails are capped per inviter per rolling day, counting sends:
// revoking an invite refunds its quota slot but not its email, so a create
// and revoke loop stops at EmailsPerDay. A re-send counts too, link-only
// invites never do, and a day later the inviter can send again.
func TestInviteEmailsCappedPerDay(t *testing.T) {
	ctx := context.Background()
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)
	for i := range EmailsPerDay - 1 {
		inv, _, err := svc.Create(ctx, alice, fmt.Sprintf("friend%d@example.com", i))
		if err != nil {
			t.Fatalf("email invite %d: %v", i, err)
		}
		if err := svc.Revoke(ctx, alice.ULID, inv.ULID); err != nil {
			t.Fatal(err)
		}
	}
	last, _, err := svc.Create(ctx, alice, "last@example.com")
	if err != nil {
		t.Fatalf("email invite %d: %v", EmailsPerDay, err)
	}
	if _, _, err := svc.Create(ctx, alice, "one-more@example.com"); !errors.Is(err, ErrEmailLimit) {
		t.Fatalf("email invite past the cap = %v; want ErrEmailLimit", err)
	}
	if err := svc.SetDeliveryStatus(ctx, last.ULID, DeliveryFailed, "bounced"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.RotateToken(ctx, alice, last.ULID); !errors.Is(err, ErrEmailLimit) {
		t.Fatalf("re-send past the cap = %v; want ErrEmailLimit", err)
	}
	if _, _, err := svc.Create(ctx, alice, ""); err != nil {
		t.Fatalf("link-only invite past the cap = %v; want it made", err)
	}
	if _, _, err := svc.Create(ctx, alice, "meetup"); err != nil {
		t.Fatalf("label invite past the cap = %v; want it made", err)
	}

	svc.WithNow(func() time.Time { return testNow.Add(24*time.Hour + time.Minute) })
	if _, _, err := svc.RotateToken(ctx, alice, last.ULID); err != nil {
		t.Fatalf("re-send a day later = %v; want it sent", err)
	}
	if _, _, err := svc.Create(ctx, alice, "tomorrow@example.com"); err != nil {
		t.Fatalf("email invite a day later = %v; want it made", err)
	}
	// Another inviter has a cap of their own, and a site admin none.
	bob := seedUser(t, us, "bob", false)
	if _, _, err := svc.Create(ctx, bob, "friend@example.com"); err != nil {
		t.Fatalf("bob's invite: %v", err)
	}
	root := seedUser(t, us, "root", true)
	for i := range EmailsPerDay + 1 {
		if _, _, err := svc.Create(ctx, root, fmt.Sprintf("guest%d@example.com", i)); err != nil {
			t.Fatalf("admin email invite %d: %v", i, err)
		}
	}
}

func TestRevokeGuards(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)
	bob := seedUser(t, us, "bob", false)

	inv, raw, err := svc.Create(context.Background(), alice, "friend@example.com")
	if err != nil {
		t.Fatal(err)
	}
	// Someone else's invite reads as not-found, not not-pending.
	if err := svc.Revoke(context.Background(), bob.ULID, inv.ULID); !errors.Is(err, ErrNotFound) {
		t.Errorf("cross-user Revoke err = %v; want ErrNotFound", err)
	}
	if err := svc.Revoke(context.Background(), alice.ULID, "01NOPE"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown Revoke err = %v; want ErrNotFound", err)
	}
	if _, err := svc.Claim(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if err := svc.Revoke(context.Background(), alice.ULID, inv.ULID); !errors.Is(err, ErrNotPending) {
		t.Errorf("accepted Revoke err = %v; want ErrNotPending", err)
	}
}

func TestReleaseRevertsUnstampedClaim(t *testing.T) {
	svc, us := newTestService(t)
	alice := seedUser(t, us, "alice", false)
	inv, raw, err := svc.Create(context.Background(), alice, "friend@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Claim(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if err := svc.Release(context.Background(), inv.ULID); err != nil {
		t.Fatalf("Release: %v", err)
	}
	// Back to claimable.
	if _, err := svc.Claim(context.Background(), raw); err != nil {
		t.Errorf("Claim after Release err = %v; want nil", err)
	}
	// A completed redemption must NOT be releasable.
	if err := svc.CompleteRedemption(context.Background(), inv.ULID, "01NEWUSER"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Release(context.Background(), inv.ULID); err != nil {
		t.Fatalf("Release (stamped): %v", err)
	}
	if _, err := svc.Claim(context.Background(), raw); !errors.Is(err, ErrNotPending) {
		t.Errorf("stamped invite became claimable again: err = %v", err)
	}
}
