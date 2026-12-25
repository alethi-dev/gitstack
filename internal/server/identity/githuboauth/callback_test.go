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

// fakeClient is a deterministic Client for tests.
type fakeClient struct {
	exchangeErr error
	profile     users.GitHubProfile
	getUserErr  error
}

func (f *fakeClient) Exchange(_ context.Context, _ string) (string, error) {
	if f.exchangeErr != nil {
		return "", f.exchangeErr
	}
	return "access-tok", nil
}
func (f *fakeClient) GetUser(_ context.Context, _ string) (users.GitHubProfile, error) {
	if f.getUserErr != nil {
		return users.GitHubProfile{}, f.getUserErr
	}
	return f.profile, nil
}

// flowResult is what signIn returns: the account signed in, and whether
// the flow created it.
type flowResult struct {
	User    *users.User
	NewUser bool
	Next    string
}

// signIn is what a browser does across /auth/github/callback and, for a new
// person, /signup/confirm with the handle their login suggests (the picker's
// prefill): the callback, then CompleteSignup.
func signIn(ctx context.Context, in CallbackInput) (flowResult, error) {
	out, err := HandleCallback(ctx, in)
	if err != nil {
		return flowResult{Next: out.Next}, err
	}
	if out.Signup == nil {
		return flowResult{User: out.User, Next: out.Next}, nil
	}
	res, err := CompleteSignup(ctx, SignupInput{
		Pending:   *out.Signup,
		Handle:    signup.SuggestHandle(out.Signup.GitHub.Login),
		Users:     in.Users,
		Admission: in.Admission,
	})
	if err != nil {
		return flowResult{Next: out.Next}, err
	}
	return flowResult{User: res.User, NewUser: res.NewUser, Next: out.Next}, nil
}

func newPendingStoreAt(t time.Time) *PendingStore {
	clock := t
	return NewPendingStore(func() time.Time { return clock })
}

func TestHandleCallbackInsertsNewUser(t *testing.T) {
	now := time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)
	ps := newPendingStoreAt(now)
	ps.Put(context.Background(), "state-x", Pending{Next: "/joel/site", ExpiresAt: now.Add(10 * time.Minute)})

	us := users.NewPostgresStore(dbtest.Open(t))
	client := &fakeClient{profile: users.GitHubProfile{
		ID: 42, Login: "newbie", Email: "n@example.com", DisplayName: "Newbie",
	}}
	gate := signup.Gate{Mode: "open"}

	out, err := signIn(context.Background(), CallbackInput{
		Code: "code-x", State: "state-x",
		States: ps, Client: client, Users: us,
		Admission: signup.Admission{Gate: gate},
	})
	if err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
	if out.User == nil || out.User.Handle != "newbie" {
		t.Errorf("User = %+v", out.User)
	}
	if out.Next != "/joel/site" {
		t.Errorf("Next = %q; want /joel/site", out.Next)
	}
	if !out.NewUser {
		t.Errorf("NewUser = false on first callback; want true")
	}

	// The same GitHub identity coming back is a login, not a signup.
	ps.Put(context.Background(), "state-y", Pending{Next: "/", ExpiresAt: now.Add(10 * time.Minute)})
	again, err := signIn(context.Background(), CallbackInput{
		Code: "code-y", State: "state-y",
		States: ps, Client: client, Users: us,
		Admission: signup.Admission{Gate: gate},
	})
	if err != nil {
		t.Fatalf("HandleCallback (repeat): %v", err)
	}
	if again.NewUser {
		t.Errorf("NewUser = true on repeat callback; want false")
	}
}

func TestHandleCallbackRejectsBadState(t *testing.T) {
	now := time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)
	ps := newPendingStoreAt(now)
	us := users.NewPostgresStore(dbtest.Open(t))
	client := &fakeClient{}
	gate := signup.Gate{Mode: "open"}

	_, err := HandleCallback(context.Background(), CallbackInput{
		Code: "c", State: "missing",
		States: ps, Client: client, Users: us, Admission: signup.Admission{Gate: gate},
	})
	if !errors.Is(err, ErrStateInvalid) {
		t.Errorf("err=%v; want ErrStateInvalid", err)
	}
}

func TestHandleCallbackSignupGateBlocks(t *testing.T) {
	now := time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)
	ps := newPendingStoreAt(now)
	ps.Put(context.Background(), "s", Pending{Next: "/", ExpiresAt: now.Add(10 * time.Minute)})
	us := users.NewPostgresStore(dbtest.Open(t))
	client := &fakeClient{profile: users.GitHubProfile{ID: 99, Login: "eve", Email: "e@example.com"}}
	gate := signup.Gate{Mode: "closed"}

	_, err := signIn(context.Background(), CallbackInput{
		Code: "c", State: "s",
		States: ps, Client: client, Users: us, Admission: signup.Admission{Gate: gate},
	})
	if !errors.Is(err, signup.ErrSignupClosed) {
		t.Errorf("err=%v; want signup.ErrSignupClosed", err)
	}
	// And the user must NOT have been minted.
	if _, ok, _ := us.ByGitHubID(context.Background(), 99); ok {
		t.Errorf("rejected user was inserted anyway")
	}
}

// A GitHub rename never renames the GitStack account: the login updates,
// the handle stays.
func TestHandleCallbackKeepsHandleWhenGitHubLoginChanges(t *testing.T) {
	now := time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)
	ps := newPendingStoreAt(now)
	ps.Put(context.Background(), "s", Pending{Next: "/", ExpiresAt: now.Add(10 * time.Minute)})

	us := users.NewPostgresStore(dbtest.Open(t))
	if _, err := us.Create(context.Background(), users.NewGitHubUser(users.GitHubProfile{
		ID: 7, Login: "alice", Email: "a@example.com", DisplayName: "Alice",
	}, "", "")); err != nil {
		t.Fatal(err)
	}

	client := &fakeClient{profile: users.GitHubProfile{
		ID: 7, Login: "alice-renamed", Email: "a@example.com", DisplayName: "Alice",
	}}
	out, err := signIn(context.Background(), CallbackInput{
		Code: "c", State: "s",
		States: ps, Client: client, Users: us,
		Admission: signup.Admission{Gate: signup.Gate{Mode: "open"}},
	})
	if err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
	if out.User.Handle != "alice" || out.User.GitHubLogin != "alice-renamed" {
		t.Errorf("handle %q, login %q; want alice, alice-renamed", out.User.Handle, out.User.GitHubLogin)
	}
}

// A new user whose login is someone else's handle is refused with
// ErrHandleTaken, and nothing is created.
func TestHandleCallbackRefusesTakenHandle(t *testing.T) {
	now := time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)
	ps := newPendingStoreAt(now)
	ps.Put(context.Background(), "s", Pending{Next: "/", ExpiresAt: now.Add(10 * time.Minute)})

	us := users.NewPostgresStore(dbtest.Open(t))
	if _, err := us.Create(context.Background(), users.NewGitHubUser(users.GitHubProfile{ID: 7, Login: "alice"}, "", "")); err != nil {
		t.Fatal(err)
	}
	// alice renames on GitHub; a newcomer takes the login "alice".
	ps.Put(context.Background(), "s0", Pending{Next: "/", ExpiresAt: now.Add(10 * time.Minute)})
	if _, err := signIn(context.Background(), CallbackInput{
		Code: "c", State: "s0", States: ps, Users: us, Admission: signup.Admission{Gate: signup.Gate{Mode: "open"}},
		Client: &fakeClient{profile: users.GitHubProfile{ID: 7, Login: "alice-renamed"}},
	}); err != nil {
		t.Fatal(err)
	}

	_, err := signIn(context.Background(), CallbackInput{
		Code: "c", State: "s", States: ps, Users: us, Admission: signup.Admission{Gate: signup.Gate{Mode: "open"}},
		Client: &fakeClient{profile: users.GitHubProfile{ID: 8, Login: "alice"}},
	})
	if !errors.Is(err, signup.ErrHandleTaken) {
		t.Fatalf("signIn = %v; want ErrHandleTaken", err)
	}
	if _, ok, _ := us.ByGitHubID(context.Background(), 8); ok {
		t.Error("refused newcomer was created anyway")
	}
}

// TestHandleCallbackStoresVerifiedEmails: each sign-in writes the
// verified emails GitHub reported, so a user's work email fills in on
// their next sign-in.
func TestHandleCallbackStoresVerifiedEmails(t *testing.T) {
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	ps := newPendingStoreAt(now)
	us := users.NewPostgresStore(dbtest.Open(t))
	if _, err := us.Create(context.Background(), users.NewGitHubUser(users.GitHubProfile{ID: 7, Login: "joel", Email: "joel@personal.example"}, "", "")); err != nil {
		t.Fatal(err)
	}
	ps.Put(context.Background(), "s", Pending{Next: "/", ExpiresAt: now.Add(10 * time.Minute)})
	out, err := signIn(context.Background(), CallbackInput{
		Code: "c", State: "s", States: ps, Users: us, Admission: signup.Admission{Gate: signup.Gate{Mode: "open"}},
		Client: &fakeClient{profile: users.GitHubProfile{
			ID: 7, Login: "joel", Email: "joel@personal.example",
			VerifiedEmails: []string{"joel@personal.example", "joel@work.example"},
		}},
	})
	if err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
	emails, err := us.Emails(context.Background(), out.User.ULID)
	if err != nil {
		t.Fatal(err)
	}
	if len(emails) != 2 || emails[1].Address != "joel@work.example" {
		t.Errorf("Emails after sign-in = %+v; want both verified emails", emails)
	}
}

// The callback creates nothing for a new person: it hands back a pending
// signup carrying the handle typed on /signup and the sign-in's next and
// attribution. A second signup finishing for the same GitHub account (two
// tabs) just signs in.
func TestHandleCallbackLeavesNewUserPending(t *testing.T) {
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	ps := newPendingStoreAt(now)
	ps.Put(context.Background(), "s", Pending{Next: "/joel/site", Handle: "octo", UTM: map[string]string{"utm_source": "bsky"}, ExpiresAt: now.Add(10 * time.Minute)})
	us := users.NewPostgresStore(dbtest.Open(t))
	in := CallbackInput{
		Code: "c", State: "s", States: ps, Users: us,
		Admission: signup.Admission{Gate: signup.Gate{Mode: "open"}},
		Client:    &fakeClient{profile: users.GitHubProfile{ID: 42, Login: "Octo-Cat"}},
	}
	out, err := HandleCallback(context.Background(), in)
	if err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
	p := out.Signup
	if out.User != nil || p == nil || p.Handle != "octo" || p.Next != "/joel/site" ||
		p.UTM["utm_source"] != "bsky" || p.GitHub.ID != 42 || p.Method != signup.MethodGitHub {
		t.Fatalf("result = %+v, signup %+v", out, p)
	}
	if _, ok, _ := us.ByGitHubID(context.Background(), 42); ok {
		t.Fatal("the callback created the account")
	}

	first, err := CompleteSignup(context.Background(), SignupInput{Pending: *p, Handle: "octo", Users: us, Admission: in.Admission})
	if err != nil || !first.NewUser || first.User.Handle != "octo" {
		t.Fatalf("CompleteSignup = %+v, %v", first, err)
	}
	second, err := CompleteSignup(context.Background(), SignupInput{Pending: *p, Handle: "other", Users: us, Admission: in.Admission})
	if err != nil || second.NewUser || second.User.ULID != first.User.ULID {
		t.Fatalf("second CompleteSignup = %+v, %v; want the same account signed in", second, err)
	}
}

// Syntax refusals come before admission: an invalid handle spends no
// invite.
func TestCompleteSignupInvalidHandleSpendsNothing(t *testing.T) {
	us := users.NewPostgresStore(dbtest.Open(t))
	red := &fakeRedeemer{inviteULID: "01INVITE", inviterULID: "01ALICE"}
	_, err := CompleteSignup(context.Background(), SignupInput{
		Pending: signup.Pending{GitHub: users.GitHubProfile{ID: 42, Login: "newbie"}, InviteToken: "tok"},
		Handle:  "not valid", Users: us,
		Admission: signup.Admission{Gate: signup.Gate{Mode: "closed"}, Invites: red},
	})
	if !errors.Is(err, signup.ErrHandleInvalid) {
		t.Fatalf("err = %v; want ErrHandleInvalid", err)
	}
	if len(red.claims) != 0 {
		t.Errorf("an invalid handle claimed the invite: %v", red.claims)
	}
}

// TestHandleCallbackReauth: a re-authentication's state signs no one in
// and reports the account GitHub vouched for, "" for a GitHub account no
// one signs in with, and refreshes nothing.
func TestHandleCallbackReauth(t *testing.T) {
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	us := users.NewPostgresStore(dbtest.Open(t))
	octo, err := us.Create(ctx, users.NewGitHubUser(users.GitHubProfile{ID: 7, Login: "octo"}, "octo", ""))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		profile users.GitHubProfile
		want    string
	}{
		{"own account", users.GitHubProfile{ID: 7, Login: "octo-renamed"}, octo.ULID},
		{"no one's", users.GitHubProfile{ID: 8, Login: "stranger"}, ""},
	} {
		ps := newPendingStoreAt(now)
		ps.Put(context.Background(), "s", Pending{Next: "/login/cli?h=x", ReauthUser: octo.ULID, ExpiresAt: now.Add(10 * time.Minute)})
		out, err := HandleCallback(ctx, CallbackInput{
			Code: "c", State: "s", States: ps, Users: us, Client: &fakeClient{profile: tc.profile},
			Admission: signup.Admission{Gate: signup.Gate{Mode: "open"}},
		})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if out.User != nil || out.Signup != nil || out.Reauth == nil {
			t.Fatalf("%s: result %+v; want a re-authentication alone", tc.name, out)
		}
		if out.Reauth.For != octo.ULID || out.Reauth.Proved != tc.want || out.Next != "/login/cli?h=x" {
			t.Errorf("%s: reauth %+v next %q; want for octo, proved %q", tc.name, out.Reauth, out.Next, tc.want)
		}
	}
	if u, _ := us.ByULID(ctx, octo.ULID); u.GitHubLogin != "octo" {
		t.Errorf("GitHubLogin = %q; a re-authentication refreshed the profile", u.GitHubLogin)
	}
	if _, ok := us.ByHandle(ctx, "stranger"); ok {
		t.Error("a re-authentication made an account")
	}
}
