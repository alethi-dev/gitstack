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

// connectedNotSignIn is a store holding kit, whose GitHub account 7 is
// connected but is not one of kit's sign-in methods (kit signs in with a
// passkey).
func connectedNotSignIn(t *testing.T) (users.Store, *users.User) {
	t.Helper()
	ctx := context.Background()
	us := users.NewPostgresStore(dbtest.Open(t))
	kit, err := us.Create(ctx, users.NewUser{Handle: "kit", Identity: users.Identity{
		Method: users.MethodPasskey, Provider: "gitstack.example", Subject: "cred-kit"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := us.SetGitHubAccount(ctx, kit.ULID, users.GitHubAccount{ID: 7, Login: "kit-gh"}); err != nil {
		t.Fatal(err)
	}
	if err := us.RemoveIdentity(ctx, kit.ULID, users.MethodGitHub, "", "7", nil); err != nil {
		t.Fatal(err)
	}
	return us, kit
}

// A GitHub account that is someone's connected account but not their
// sign-in signs no one in, and starts no signup: github_not_sign_in.
func TestHandleCallbackRefusesConnectedAccountNotSignIn(t *testing.T) {
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	ps := newPendingStoreAt(now)
	ps.Put(context.Background(), "s", Pending{Next: "/kit", ExpiresAt: now.Add(10 * time.Minute)})
	us, kit := connectedNotSignIn(t)
	out, err := HandleCallback(context.Background(), CallbackInput{
		Code: "c", State: "s", States: ps, Users: us,
		Admission: signup.Admission{Gate: signup.Gate{Mode: "open"}},
		Client:    &fakeClient{profile: users.GitHubProfile{ID: 7, Login: "kit-renamed"}},
	})
	if !errors.Is(err, ErrGitHubNotSignIn) {
		t.Fatalf("HandleCallback = %+v, %v; want ErrGitHubNotSignIn", out, err)
	}
	if out.User != nil || out.Signup != nil || out.Next != "/kit" {
		t.Errorf("result = %+v; want no user, no signup, next kept", out)
	}
	if got, _ := us.ByULID(context.Background(), kit.ULID); got.GitHubLogin != "kit-gh" {
		t.Errorf("the refused sign-in refreshed kit's GitHub login to %q", got.GitHubLogin)
	}
}

// The same account reaching the confirm page (its sign-in removed after the
// callback) is refused before admission, so it spends no invite.
func TestCompleteSignupRefusesConnectedAccountNotSignIn(t *testing.T) {
	us, _ := connectedNotSignIn(t)
	red := &fakeRedeemer{inviteULID: "01INVITE", inviterULID: "01ALICE"}
	_, err := CompleteSignup(context.Background(), SignupInput{
		Pending: signup.Pending{Method: signup.MethodGitHub, GitHub: users.GitHubProfile{ID: 7, Login: "kit-gh"}, InviteToken: "tok"},
		Handle:  "kit2", Users: us,
		Admission: signup.Admission{Gate: signup.Gate{Mode: "closed"}, Invites: red},
	})
	if !errors.Is(err, ErrGitHubNotSignIn) {
		t.Fatalf("CompleteSignup = %v; want ErrGitHubNotSignIn", err)
	}
	if len(red.claims) != 0 {
		t.Errorf("the refusal claimed the invite: %v", red.claims)
	}
	if _, ok := us.ByHandle(context.Background(), "kit2"); ok {
		t.Error("a second account was made")
	}
}

// staleHit is a store whose ByIdentity still finds the sign-in that was
// unlinked a moment ago, so the refresh that follows finds none.
type staleHit struct{ users.Store }

func (s staleHit) ByIdentity(context.Context, string, string, string) (*users.User, bool, error) {
	return &users.User{}, true, nil
}

// A sign-in unlinked between the lookup and the refresh is refused as
// github_not_sign_in, not a server error.
func TestHandleCallbackSignInUnlinkedMidway(t *testing.T) {
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	ps := newPendingStoreAt(now)
	ps.Put(context.Background(), "s", Pending{Next: "/", ExpiresAt: now.Add(10 * time.Minute)})
	us, _ := connectedNotSignIn(t)
	_, err := HandleCallback(context.Background(), CallbackInput{
		Code: "c", State: "s", States: ps, Users: staleHit{us},
		Admission: signup.Admission{Gate: signup.Gate{Mode: "open"}},
		Client:    &fakeClient{profile: users.GitHubProfile{ID: 7, Login: "kit-gh"}},
	})
	if !errors.Is(err, ErrGitHubNotSignIn) {
		t.Fatalf("HandleCallback = %v; want ErrGitHubNotSignIn", err)
	}
}

// firstMiss is a store whose first lookups by GitHub account miss, as they
// do for a signup whose other tab finishes between this one's check and its
// create.
type firstMiss struct {
	users.Store
	identityRead, accountRead bool
}

func (s *firstMiss) ByIdentity(ctx context.Context, method, provider, subject string) (*users.User, bool, error) {
	if !s.identityRead {
		s.identityRead = true
		return nil, false, nil
	}
	return s.Store.ByIdentity(ctx, method, provider, subject)
}

func (s *firstMiss) ByGitHubID(ctx context.Context, id int64) (*users.User, bool, error) {
	if !s.accountRead {
		s.accountRead = true
		return nil, false, nil
	}
	return s.Store.ByGitHubID(ctx, id)
}

// Two tabs finishing one signup: the one whose create finds the identity
// taken signs in the account the other made, and gives its invite back.
func TestCompleteSignupLosingTabSignsInTheWinner(t *testing.T) {
	ctx := context.Background()
	base := users.NewPostgresStore(dbtest.Open(t))
	gh := users.GitHubProfile{ID: 42, Login: "newbie"}
	winner, err := base.Create(ctx, users.NewGitHubUser(gh, "newbie", ""))
	if err != nil {
		t.Fatal(err)
	}
	red := &fakeRedeemer{inviteULID: "01INVITE", inviterULID: "01ALICE"}
	res, err := CompleteSignup(ctx, SignupInput{
		Pending: signup.Pending{Method: signup.MethodGitHub, GitHub: gh, InviteToken: "tok"},
		Handle:  "newbie2", Users: &firstMiss{Store: base},
		Admission: signup.Admission{Gate: signup.Gate{Mode: "closed"}, Invites: red},
	})
	if err != nil || res.NewUser || res.User.ULID != winner.ULID {
		t.Fatalf("CompleteSignup = %+v, %v; want the winner signed in", res, err)
	}
	if len(red.released) != 1 || len(red.completed) != 0 {
		t.Errorf("invite: released %v, completed %v; want it given back", red.released, red.completed)
	}
}
