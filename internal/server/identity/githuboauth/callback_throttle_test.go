package githuboauth

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/signup"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// throttleStub scripts SignupThrottle and records whether it was
// consulted at all.
type throttleStub struct {
	allow  bool
	called int
}

func (s *throttleStub) AllowSignup() bool {
	s.called++
	return s.allow
}

// throttleInput builds a CallbackInput for one callback attempt against
// us, arming a fresh pending state each call.
func throttleInput(t *testing.T, us users.Store, gate signup.Gate, th signup.Throttler, ghID int64, login string) CallbackInput {
	t.Helper()
	now := time.Date(2026, 7, 22, 12, 0, 0, 0, time.UTC)
	ps := newPendingStoreAt(now)
	ps.Put(context.Background(), "s", Pending{Next: "/", ExpiresAt: now.Add(10 * time.Minute)})
	return CallbackInput{
		Code: "c", State: "s",
		States: ps,
		Client: &fakeClient{profile: users.GitHubProfile{
			ID: ghID, Login: login, Email: login + "@example.com",
		}},
		Users:     us,
		Admission: signup.Admission{Gate: gate, Throttle: th},
	}
}

func TestHandleCallbackThrottlesOpenModeSignup(t *testing.T) {
	us := users.NewPostgresStore(dbtest.Open(t))
	th := &throttleStub{allow: false}

	_, err := signIn(context.Background(),
		throttleInput(t, us, signup.Gate{Mode: "open"}, th, 42, "newbie"))
	if !errors.Is(err, signup.ErrSignupThrottled) {
		t.Fatalf("err = %v; want signup.ErrSignupThrottled", err)
	}
	if th.called != 1 {
		t.Errorf("throttle consulted %d times; want 1", th.called)
	}
	// A throttled signup must create nothing.
	if _, ok, _ := us.ByGitHubID(context.Background(), 42); ok {
		t.Error("throttled signup still created the user")
	}

	// Once the cap refills, the same identity signs up normally.
	th.allow = true
	out, err := signIn(context.Background(),
		throttleInput(t, us, signup.Gate{Mode: "open"}, th, 42, "newbie"))
	if err != nil {
		t.Fatalf("HandleCallback after refill: %v", err)
	}
	if !out.NewUser || out.User == nil || out.User.Handle != "newbie" {
		t.Errorf("post-refill result = %+v", out)
	}
}

func TestHandleCallbackThrottleSkipsExistingUsers(t *testing.T) {
	us := users.NewPostgresStore(dbtest.Open(t))
	// Provision the account first (throttle admits).
	if _, err := signIn(context.Background(),
		throttleInput(t, us, signup.Gate{Mode: "open"}, &throttleStub{allow: true}, 7, "veteran")); err != nil {
		t.Fatalf("provisioning callback: %v", err)
	}

	// An exhausted cap must not lock out logins.
	th := &throttleStub{allow: false}
	out, err := signIn(context.Background(),
		throttleInput(t, us, signup.Gate{Mode: "open"}, th, 7, "veteran"))
	if err != nil {
		t.Fatalf("login under exhausted cap: %v", err)
	}
	if out.NewUser {
		t.Error("NewUser = true on login; want false")
	}
	if th.called != 0 {
		t.Errorf("throttle consulted %d times for a login; want 0", th.called)
	}
}

// failingLookupStore wraps a Store, failing the new-vs-existing lookups
// the way a transient database read failure would.
type failingLookupStore struct {
	users.Store
	err error
}

func (f *failingLookupStore) ByGitHubID(context.Context, int64) (*users.User, bool, error) {
	return nil, false, f.err
}

func (f *failingLookupStore) ByIdentity(context.Context, string, string, string) (*users.User, bool, error) {
	return nil, false, f.err
}

func TestHandleCallbackStoreFailureDoesNotBurnSignupCap(t *testing.T) {
	us := users.NewPostgresStore(dbtest.Open(t))
	// Provision an existing account (throttle admits).
	if _, err := signIn(context.Background(),
		throttleInput(t, us, signup.Gate{Mode: "open"}, &throttleStub{allow: true}, 7, "veteran")); err != nil {
		t.Fatalf("provisioning callback: %v", err)
	}

	// The next login hits a transient store failure on the new-vs-existing
	// lookup while the cap is exhausted. Misclassifying the failure as
	// "new user" would burn cap budget on an account that already exists,
	// or bounce this EXISTING user's login as signup_throttled. The
	// callback must instead fail with the retryable store error.
	th := &throttleStub{allow: false}
	in := throttleInput(t, us, signup.Gate{Mode: "open"}, th, 7, "veteran")
	in.Users = &failingLookupStore{Store: us, err: errors.New("disk I/O error")}

	_, err := signIn(context.Background(), in)
	if !errors.Is(err, ErrUsersUnavailable) {
		t.Fatalf("err = %v; want ErrUsersUnavailable", err)
	}
	if errors.Is(err, signup.ErrSignupThrottled) {
		t.Error("existing user's login bounced as signup_throttled on a store failure")
	}
	if th.called != 0 {
		t.Errorf("throttle consulted %d times on a store failure; want 0", th.called)
	}

	// Once the store recovers, the same identity logs in normally even
	// with the cap still exhausted: no signup-cap token was ever spent.
	out, err := signIn(context.Background(),
		throttleInput(t, us, signup.Gate{Mode: "open"}, th, 7, "veteran"))
	if err != nil {
		t.Fatalf("login after store recovery: %v", err)
	}
	if out.NewUser {
		t.Error("NewUser = true after recovery; want false")
	}
	if th.called != 0 {
		t.Errorf("throttle consulted %d times across failure and recovery; want 0", th.called)
	}
}

func TestHandleCallbackThrottleSkipsInvitedSignup(t *testing.T) {
	us := users.NewPostgresStore(dbtest.Open(t))
	th := &throttleStub{allow: false}
	red := &fakeRedeemer{inviteULID: "inv-1", inviterULID: "user-inviter"}

	in := throttleInput(t, us, signup.Gate{Mode: "open"}, th, 42, "invited")
	in.InviteToken = "tok"
	in.Admission.Invites = red

	// A valid invite is its own capped admission path: the velocity cap
	// must not burn the invite or refuse the signup.
	out, err := signIn(context.Background(), in)
	if err != nil {
		t.Fatalf("invited signup under exhausted cap: %v", err)
	}
	if !out.NewUser {
		t.Error("NewUser = false for invited signup; want true")
	}
	if th.called != 0 {
		t.Errorf("throttle consulted %d times for invited signup; want 0", th.called)
	}
	if len(red.completed) != 1 {
		t.Errorf("invite redemption completed %d times; want 1", len(red.completed))
	}
}

func TestHandleCallbackThrottleNotConsultedOutsideOpenMode(t *testing.T) {
	// Closed mode: the gate refuses first; the throttle stays untouched
	// so closed-mode behavior is byte-for-byte unchanged.
	us := users.NewPostgresStore(dbtest.Open(t))
	th := &throttleStub{allow: false}
	_, err := signIn(context.Background(),
		throttleInput(t, us, signup.Gate{Mode: "closed"}, th, 42, "newbie"))
	if !errors.Is(err, signup.ErrSignupClosed) {
		t.Fatalf("closed-mode err = %v; want signup.ErrSignupClosed", err)
	}
	if th.called != 0 {
		t.Errorf("throttle consulted %d times in closed mode; want 0", th.called)
	}

	// Allowlist mode: the operator bounded the admissible set already, so
	// an allowlisted signup succeeds even with the cap exhausted.
	out, err := signIn(context.Background(),
		throttleInput(t, us, signup.Gate{Mode: "allowlist", Allowlist: []string{"newbie"}}, th, 42, "newbie"))
	if err != nil {
		t.Fatalf("allowlist signup under exhausted cap: %v", err)
	}
	if !out.NewUser {
		t.Error("NewUser = false for allowlisted signup; want true")
	}
	if th.called != 0 {
		t.Errorf("throttle consulted %d times in allowlist mode; want 0", th.called)
	}
}
