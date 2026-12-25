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

// A new person whose GitHub login is a reserved namespace is no longer
// refused: the callback leaves the signup pending, and the picker refuses
// the reserved handle and takes another.
func TestReservedLoginPicksAnotherHandle(t *testing.T) {
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	ps := newPendingStoreAt(now)
	us := users.NewPostgresStore(dbtest.Open(t))
	adm := signup.Admission{Gate: signup.Gate{Mode: "open"}}

	for i, login := range []string{"Changelog", "Terms", "privacy", "DMCA", "signup"} {
		state := "s" + login
		ps.Put(context.Background(), state, Pending{Next: "/", ExpiresAt: now.Add(10 * time.Minute)})
		id := int64(9 + i)
		out, err := HandleCallback(context.Background(), CallbackInput{
			Code: "c", State: state,
			States: ps, Client: &fakeClient{profile: users.GitHubProfile{ID: id, Login: login}},
			Users: us, Admission: adm,
		})
		if err != nil || out.Signup == nil || out.User != nil {
			t.Fatalf("%s: HandleCallback = %+v, %v; want a pending signup", login, out, err)
		}
		if _, ok, _ := us.ByGitHubID(context.Background(), id); ok {
			t.Fatalf("%s: the callback created an account", login)
		}
		in := SignupInput{Pending: *out.Signup, Users: us, Admission: adm}
		in.Handle = signup.NormalizeHandle(login)
		if _, err := CompleteSignup(context.Background(), in); !errors.Is(err, signup.ErrHandleReserved) {
			t.Fatalf("%s: CompleteSignup with the login = %v; want ErrHandleReserved", login, err)
		}
		in.Handle = "picked-" + in.Handle
		res, err := CompleteSignup(context.Background(), in)
		if err != nil || !res.NewUser || res.User.Handle != in.Handle || res.User.GitHubLogin != login {
			t.Fatalf("%s: CompleteSignup with another handle = %+v, %v", login, res, err)
		}
	}
}

// An existing user who renames to a reserved name on GitHub still signs in
// and keeps the handle they have.
func TestHandleCallbackKeepsHandleOnRenameToReservedLogin(t *testing.T) {
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	ps := newPendingStoreAt(now)
	ps.Put(context.Background(), "s", Pending{Next: "/", ExpiresAt: now.Add(10 * time.Minute)})
	us := users.NewPostgresStore(dbtest.Open(t))
	if _, err := us.Create(context.Background(), users.NewGitHubUser(users.GitHubProfile{ID: 7, Login: "alice"}, "", "")); err != nil {
		t.Fatal(err)
	}

	out, err := HandleCallback(context.Background(), CallbackInput{
		Code: "c", State: "s",
		States: ps, Client: &fakeClient{profile: users.GitHubProfile{ID: 7, Login: "admin"}},
		Users: us, Admission: signup.Admission{Gate: signup.Gate{Mode: "open"}},
	})
	if err != nil {
		t.Fatalf("HandleCallback: %v; want nil", err)
	}
	if out.User == nil || out.User.Handle != "alice" {
		t.Errorf("User = %+v; want handle alice", out.User)
	}
}
