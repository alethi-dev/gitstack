package signup

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// throttleStub scripts Throttler and counts how often it was consulted.
type throttleStub struct {
	allow  bool
	called int
}

func (s *throttleStub) AllowSignup() bool {
	s.called++
	return s.allow
}

// fakeRedeemer scripts InviteRedeemer and records calls.
type fakeRedeemer struct {
	claimErr    error
	inviteULID  string
	inviterULID string

	claims    []string
	completed []string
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
	f.completed = append(f.completed, inviteULID+"="+redeemedBy)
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

func TestAdmitInvitePastClosedGateAndCap(t *testing.T) {
	for _, g := range []Gate{{Mode: "closed"}, {Mode: "open", Full: true}} {
		red := &fakeRedeemer{inviteULID: "01INVITE", inviterULID: "01ALICE"}
		th := &throttleStub{allow: false}
		adm, err := Admission{Gate: g, Invites: red, Throttle: th}.Admit(context.Background(), gh("newbie"), "tok")
		if err != nil {
			t.Fatalf("%+v: Admit: %v", g, err)
		}
		if adm.InviteULID != "01INVITE" || adm.InvitedBy != "01ALICE" {
			t.Errorf("%+v: Admitted = %+v", g, adm)
		}
		// The invite path rides its own quota, never the throttle.
		if th.called != 0 {
			t.Errorf("%+v: throttle consulted %d times on the invite path", g, th.called)
		}
		adm.Complete(context.Background(), "01NEW")
		adm.Release(context.Background())
		if len(red.completed) != 1 || red.completed[0] != "01INVITE=01NEW" || len(red.released) != 1 {
			t.Errorf("%+v: completed %v, released %v", g, red.completed, red.released)
		}
	}
}

func TestAdmitDeadInvite(t *testing.T) {
	dead := &fakeRedeemer{claimErr: fmt.Errorf("%w: not pending", ErrInviteNotClaimable)}
	// The invite was the only way in: the invite-specific error.
	if _, err := (Admission{Gate: Gate{Mode: "closed"}, Invites: dead}).Admit(context.Background(), gh("n"), "tok"); !errors.Is(err, ErrInviteInvalid) {
		t.Errorf("closed + dead invite: err = %v; want ErrInviteInvalid", err)
	}
	// An operational failure is not a dead invite.
	down := &fakeRedeemer{claimErr: errors.New("db is down")}
	if _, err := (Admission{Gate: Gate{Mode: "closed"}, Invites: down}).Admit(context.Background(), gh("n"), "tok"); err == nil || errors.Is(err, ErrInviteInvalid) {
		t.Errorf("closed + claim failure: err = %v; want a non-invite error", err)
	}
	// The gate admits anyway: a stale invite does not block the signup.
	adm, err := Admission{Gate: Gate{Mode: "open"}, Invites: dead}.Admit(context.Background(), gh("n"), "tok")
	if err != nil || adm.InvitedBy != "" {
		t.Errorf("open + dead invite: %+v, %v; want admitted, no inviter", adm, err)
	}
}

func TestAdmitThrottle(t *testing.T) {
	th := &throttleStub{allow: false}
	if _, err := (Admission{Gate: Gate{Mode: "open"}, Throttle: th}).Admit(context.Background(), gh("n"), ""); !errors.Is(err, ErrSignupThrottled) {
		t.Fatalf("open + exhausted: err = %v; want ErrSignupThrottled", err)
	}
	// Closed refuses first; allowlist is operator-bounded: neither consults
	// the throttle.
	th.called = 0
	if _, err := (Admission{Gate: Gate{Mode: "closed"}, Throttle: th}).Admit(context.Background(), gh("n"), ""); !errors.Is(err, ErrSignupClosed) {
		t.Errorf("closed: err = %v; want ErrSignupClosed", err)
	}
	if _, err := (Admission{Gate: Gate{Mode: "allowlist", Allowlist: []string{"n"}}, Throttle: th}).Admit(context.Background(), gh("n"), ""); err != nil {
		t.Errorf("allowlist hit under exhausted cap: %v", err)
	}
	if th.called != 0 {
		t.Errorf("throttle consulted %d times outside open mode", th.called)
	}
	// A nil *Throttle (cap disabled) admits.
	var off *Throttle
	if _, err := (Admission{Gate: Gate{Mode: "open"}, Throttle: off}).Admit(context.Background(), gh("n"), ""); err != nil {
		t.Errorf("disabled throttle: %v", err)
	}
}

// Release and Complete without a claimed invite do nothing.
func TestAdmittedWithoutInviteIsNoOp(t *testing.T) {
	var adm Admitted
	adm.Release(context.Background())
	adm.Complete(context.Background(), "01NEW")
}

// Check decides like Admit but spends nothing.
func TestCheckSpendsNothing(t *testing.T) {
	live := &fakeRedeemer{inviteULID: "01INVITE", inviterULID: "01ALICE"}
	th := &throttleStub{allow: false}
	a := Admission{Gate: Gate{Mode: "closed"}, Invites: live, Throttle: th}
	if err := a.Check(context.Background(), gh("n"), "tok"); err != nil {
		t.Errorf("closed + live invite: %v", err)
	}
	if err := a.Check(context.Background(), gh("n"), ""); !errors.Is(err, ErrSignupClosed) {
		t.Errorf("closed, no invite: %v; want ErrSignupClosed", err)
	}
	dead := &fakeRedeemer{claimErr: fmt.Errorf("%w: gone", ErrInviteNotClaimable)}
	if err := (Admission{Gate: Gate{Mode: "closed"}, Invites: dead}).Check(context.Background(), gh("n"), "tok"); !errors.Is(err, ErrInviteInvalid) {
		t.Errorf("closed + dead invite: %v; want ErrInviteInvalid", err)
	}
	if err := (Admission{Gate: Gate{Mode: "open"}, Throttle: th}).Check(context.Background(), gh("n"), ""); err != nil {
		t.Errorf("open: %v", err)
	}
	if len(live.claims) != 0 || th.called != 0 {
		t.Errorf("Check claimed %v and consulted the throttle %d times; want neither", live.claims, th.called)
	}
}
