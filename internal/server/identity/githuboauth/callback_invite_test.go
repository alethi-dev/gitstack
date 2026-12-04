package githuboauth

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/signup"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// fakeRedeemer scripts the InviteRedeemer surface and records calls.
type fakeRedeemer struct {
	claimErr    error
	inviteULID  string
	inviterULID string

	claims    []string
	completed []struct{ invite, redeemer string }
	released  []string
}

func (f *fakeRedeemer) Claim(_ context.Context, raw string) (string, string, error) {
	f.claims = append(f.claims, raw)
	if f.claimErr != nil {
		return "", "", f.claimErr
	}
	return f.inviteULID, f.inviterULID, nil
}

func (f *fakeRedeemer) CompleteRedemption(_ context.Context, inviteULID, redeemedBy string) error {
	f.completed = append(f.completed, struct{ invite, redeemer string }{inviteULID, redeemedBy})
	return nil
}

func (f *fakeRedeemer) Release(_ context.Context, inviteULID string) error {
	f.released = append(f.released, inviteULID)
	return nil
}

func (f *fakeRedeemer) Peek(context.Context, string) (string, error) {
	if f.claimErr != nil {
		return "", f.claimErr
	}
	return f.inviterULID, nil
}

func inviteCallbackInput(t *testing.T, mode string, red signup.InviteRedeemer, token string) (CallbackInput, users.Store) {
	t.Helper()
	now := time.Date(2026, 7, 16, 12, 0, 0, 0, time.UTC)
	ps := newPendingStoreAt(now)
	ps.Put(context.Background(), "s", Pending{Next: "/", ExpiresAt: now.Add(10 * time.Minute)})
	us := users.NewSQLiteStore(dbtest.Open(t))
	return CallbackInput{
		Code: "c", State: "s",
		States: ps,
		Client: &fakeClient{profile: users.GitHubProfile{
			ID: 42, Login: "newbie", Email: "n@example.com",
		}},
		Users:       us,
		Admission:   signup.Admission{Gate: signup.Gate{Mode: mode}, Invites: red},
		InviteToken: token,
	}, us
}

func TestCallbackInviteAdmitsNewUserPastClosedGate(t *testing.T) {
	red := &fakeRedeemer{inviteULID: "01INVITE", inviterULID: "01ALICE"}
	in, us := inviteCallbackInput(t, "closed", red, "raw-token")

	out, err := signIn(context.Background(), in)
	if err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
	if out.User == nil || out.User.Handle != "newbie" {
		t.Fatalf("User = %+v", out.User)
	}
	// invited_by recorded during provisioning.
	stored, ok, _ := us.ByGitHubID(context.Background(), 42)
	if !ok || stored.InvitedBy != "01ALICE" {
		t.Errorf("stored.InvitedBy = %q; want 01ALICE", stored.InvitedBy)
	}
	if len(red.completed) != 1 || red.completed[0].invite != "01INVITE" || red.completed[0].redeemer != stored.ULID {
		t.Errorf("completed = %+v; want invite 01INVITE stamped with %s", red.completed, stored.ULID)
	}
	if len(red.released) != 0 {
		t.Errorf("released = %v; want none", red.released)
	}
}

func TestCallbackInviteAdmitsNewUserPastUserCap(t *testing.T) {
	// The user cap (#249) closes an open gate, but a valid invite is the
	// operator's past-the-cap admission path, exactly like closed mode.
	// The signup throttle must not be consulted on the invite path.
	red := &fakeRedeemer{inviteULID: "01INVITE", inviterULID: "01ALICE"}
	in, us := inviteCallbackInput(t, "open", red, "raw-token")
	in.Admission.Gate = signup.Gate{Mode: "open", Full: true}
	th := &throttleStub{allow: false}
	in.Admission.Throttle = th

	out, err := signIn(context.Background(), in)
	if err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
	if out.User == nil || out.User.Handle != "newbie" {
		t.Fatalf("User = %+v", out.User)
	}
	stored, ok, _ := us.ByGitHubID(context.Background(), 42)
	if !ok || stored.InvitedBy != "01ALICE" {
		t.Errorf("stored.InvitedBy = %q; want 01ALICE", stored.InvitedBy)
	}
	if th.called != 0 {
		t.Errorf("throttle consulted %d times on the invite path; want 0", th.called)
	}
}

func TestCallbackNoInviteAtUserCapIsErrServerFull(t *testing.T) {
	// Without an invite, a full server refuses an open-mode signup with
	// the capacity error and provisions nothing.
	in, us := inviteCallbackInput(t, "open", nil, "")
	in.Admission.Gate = signup.Gate{Mode: "open", Full: true}

	_, err := signIn(context.Background(), in)
	if !errors.Is(err, signup.ErrServerFull) {
		t.Fatalf("err = %v; want signup.ErrServerFull", err)
	}
	if _, ok, _ := us.ByGitHubID(context.Background(), 42); ok {
		t.Error("refused signup still created the user")
	}
}

func TestCallbackDeadInviteWithClosedGateIsErrInviteInvalid(t *testing.T) {
	red := &fakeRedeemer{claimErr: fmt.Errorf("%w: not pending", signup.ErrInviteNotClaimable)}
	in, us := inviteCallbackInput(t, "closed", red, "raw-token")

	_, err := signIn(context.Background(), in)
	if !errors.Is(err, signup.ErrInviteInvalid) {
		t.Fatalf("err = %v; want signup.ErrInviteInvalid", err)
	}
	if _, ok, _ := us.ByGitHubID(context.Background(), 42); ok {
		t.Errorf("rejected user was inserted anyway")
	}
}

func TestCallbackOperationalClaimFailureIsNotErrInviteInvalid(t *testing.T) {
	// An operational failure (DB down) during the claim must NOT be reported
	// to the user as a dead invite — it should propagate so the HTTP layer
	// logs and 500s.
	red := &fakeRedeemer{claimErr: errors.New("db is down")}
	in, us := inviteCallbackInput(t, "closed", red, "raw-token")

	_, err := signIn(context.Background(), in)
	if err == nil {
		t.Fatal("expected an error")
	}
	if errors.Is(err, signup.ErrInviteInvalid) {
		t.Fatalf("err = %v; must NOT be signup.ErrInviteInvalid for an operational failure", err)
	}
	if _, ok, _ := us.ByGitHubID(context.Background(), 42); ok {
		t.Errorf("user was inserted despite the failed callback")
	}
}

func TestCallbackDeadInviteWithOpenGateStillAdmits(t *testing.T) {
	red := &fakeRedeemer{claimErr: errors.New("expired")}
	in, us := inviteCallbackInput(t, "open", red, "raw-token")

	out, err := signIn(context.Background(), in)
	if err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
	if out.User == nil {
		t.Fatal("no user")
	}
	stored, _, _ := us.ByGitHubID(context.Background(), 42)
	if stored.InvitedBy != "" {
		t.Errorf("InvitedBy = %q; want empty (claim failed)", stored.InvitedBy)
	}
}

func TestCallbackValidInviteWithOpenGateRecordsInviter(t *testing.T) {
	red := &fakeRedeemer{inviteULID: "01INVITE", inviterULID: "01ALICE"}
	in, us := inviteCallbackInput(t, "open", red, "raw-token")

	if _, err := signIn(context.Background(), in); err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
	stored, _, _ := us.ByGitHubID(context.Background(), 42)
	if stored.InvitedBy != "01ALICE" {
		t.Errorf("InvitedBy = %q; want 01ALICE (invite tree recorded even in open mode)", stored.InvitedBy)
	}
}

func TestCallbackReleasesInviteWhenProvisioningFails(t *testing.T) {
	red := &fakeRedeemer{inviteULID: "01INVITE", inviterULID: "01ALICE"}
	in, us := inviteCallbackInput(t, "closed", red, "raw-token")
	// Occupy the handle with a non-GitHub user so the insert path fails
	// AFTER the invite claim succeeded.
	uid, err := ulid.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := us.Add(context.Background(), users.User{
		ULID: uid, Handle: "newbie",
		CreatedAt: "2026-07-16T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := signIn(context.Background(), in); err == nil {
		t.Fatal("expected upsert failure")
	}
	if len(red.released) != 1 || red.released[0] != "01INVITE" {
		t.Errorf("released = %v; want [01INVITE] (slot refunded)", red.released)
	}
	if len(red.completed) != 0 {
		t.Errorf("completed = %v; want none", red.completed)
	}
}

func TestCallbackExistingUserNeverClaimsInvite(t *testing.T) {
	red := &fakeRedeemer{inviteULID: "01INVITE", inviterULID: "01ALICE"}
	in, us := inviteCallbackInput(t, "closed", red, "raw-token")
	// Pre-provision the GitHub identity so the callback sees an existing user.
	if _, err := us.Create(context.Background(), users.NewGitHubUser(users.GitHubProfile{ID: 42, Login: "newbie"}, "", "")); err != nil {
		t.Fatal(err)
	}

	out, err := signIn(context.Background(), in)
	if err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
	if out.User == nil {
		t.Fatal("no user")
	}
	if len(red.claims) != 0 {
		t.Errorf("Claim was called for an existing user: %v", red.claims)
	}
	stored, _, _ := us.ByGitHubID(context.Background(), 42)
	if stored.InvitedBy != "" {
		t.Errorf("existing user gained InvitedBy = %q", stored.InvitedBy)
	}
}
