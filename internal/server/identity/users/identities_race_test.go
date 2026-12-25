package users_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// Two removals at once of a user's two sign-in methods: each sees the
// other's method still there, so only the serializable transaction keeps
// the user from losing both. Exactly one goes, the other is refused as the
// last.
func TestRemoveIdentityRaceKeepsLastMethod(t *testing.T) {
	ctx := context.Background()
	read, write := dbtest.OpenRW(t)
	us := users.NewPostgresStoreRW(read, write)
	for i := range 20 {
		u, err := us.Create(ctx, users.NewGitHubUser(users.GitHubProfile{ID: int64(500 + i), Login: fmt.Sprintf("racer%d", i)}, "", ""))
		if err != nil {
			t.Fatal(err)
		}
		key := fmt.Sprintf("cred-%d", i)
		if err := us.AddIdentity(ctx, users.Identity{UserULID: u.ULID, Method: users.MethodPasskey, Provider: "gitstack.example", Subject: key}); err != nil {
			t.Fatal(err)
		}
		var ghErr, pkErr error
		dbtest.Together(
			func() { ghErr = us.RemoveIdentity(ctx, u.ULID, users.MethodGitHub, "", fmt.Sprint(500+i), nil) },
			func() { pkErr = us.RemoveIdentity(ctx, u.ULID, users.MethodPasskey, "gitstack.example", key, nil) },
		)
		if (ghErr == nil) == (pkErr == nil) {
			t.Fatalf("round %d: github err %v, passkey err %v; want exactly one removed", i, ghErr, pkErr)
		}
		if refused := errors.Join(ghErr, pkErr); !errors.Is(refused, users.ErrLastSignInMethod) {
			t.Fatalf("round %d: refusal %v; want ErrLastSignInMethod", i, refused)
		}
		if ids, err := us.Identities(ctx, u.ULID); err != nil || len(ids) != 1 {
			t.Fatalf("round %d: identities %+v, %v; want one left", i, ids, err)
		}
	}
}

// The guard counts working methods under the race too: a user with GitHub,
// a passkey that works and one that does not (made for another host). Two
// removals at once of the two that work each see the other's still there;
// the transaction lets exactly one go, so the passkey for another host is
// never all that is left.
func TestRemoveIdentityRaceKeepsAWorkingMethod(t *testing.T) {
	ctx := context.Background()
	read, write := dbtest.OpenRW(t)
	us := users.NewPostgresStoreRW(read, write)
	works := func(id users.Identity) bool {
		return id.Method == users.MethodGitHub || id.Provider == "gitstack.example"
	}
	for i := range 20 {
		u, err := us.Create(ctx, users.NewGitHubUser(users.GitHubProfile{ID: int64(700 + i), Login: fmt.Sprintf("works%d", i)}, "", ""))
		if err != nil {
			t.Fatal(err)
		}
		good, stale := fmt.Sprintf("good-%d", i), fmt.Sprintf("stale-%d", i)
		for _, id := range []users.Identity{
			{UserULID: u.ULID, Method: users.MethodPasskey, Provider: "gitstack.example", Subject: good},
			{UserULID: u.ULID, Method: users.MethodPasskey, Provider: "old.example", Subject: stale},
		} {
			if err := us.AddIdentity(ctx, id); err != nil {
				t.Fatal(err)
			}
		}
		var ghErr, pkErr error
		dbtest.Together(
			func() { ghErr = us.RemoveIdentity(ctx, u.ULID, users.MethodGitHub, "", fmt.Sprint(700+i), works) },
			func() { pkErr = us.RemoveIdentity(ctx, u.ULID, users.MethodPasskey, "gitstack.example", good, works) },
		)
		if (ghErr == nil) == (pkErr == nil) {
			t.Fatalf("round %d: github err %v, passkey err %v; want exactly one removed", i, ghErr, pkErr)
		}
		if refused := errors.Join(ghErr, pkErr); !errors.Is(refused, users.ErrLastSignInMethod) {
			t.Fatalf("round %d: refusal %v; want ErrLastSignInMethod", i, refused)
		}
		ids, err := us.Identities(ctx, u.ULID)
		if err != nil || len(ids) != 2 {
			t.Fatalf("round %d: identities %+v, %v; want two left", i, ids, err)
		}
		if !users.CanRemove(ids, users.MethodPasskey, "old.example", stale, works) {
			t.Fatalf("round %d: identities %+v; want one that works besides the stale passkey", i, ids)
		}
	}
}

// Two signups at once for one handle, with different GitHub accounts: both
// can read the handle free, so the transaction decides. Exactly one gets
// it, and the other is refused as a taken handle, never with the
// database's unique violation.
func TestCreateRaceSameHandle(t *testing.T) {
	ctx := context.Background()
	read, write := dbtest.OpenRW(t)
	us := users.NewPostgresStoreRW(read, write)
	for i := range 20 {
		handle := fmt.Sprintf("same%d", i)
		var errs [2]error
		dbtest.Together(
			func() {
				_, errs[0] = us.Create(ctx, users.NewGitHubUser(users.GitHubProfile{ID: int64(2000 + 2*i), Login: "a"}, handle, ""))
			},
			func() {
				_, errs[1] = us.Create(ctx, users.NewGitHubUser(users.GitHubProfile{ID: int64(2001 + 2*i), Login: "b"}, handle, ""))
			},
		)
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("round %d: errs %v; want exactly one signup", i, errs)
		}
		if refused := errors.Join(errs[0], errs[1]); !errors.Is(refused, users.ErrHandleTaken) {
			t.Fatalf("round %d: refusal %v; want ErrHandleTaken", i, refused)
		}
	}
}

// A signup with a GitHub account while another user connects the same
// account: exactly one holds it, and the other is refused with the
// store's error (the signup's ErrIdentityTaken or ErrGitHubAccountTaken,
// the connect's ErrGitHubAccountTaken).
func TestCreateRaceConnect(t *testing.T) {
	ctx := context.Background()
	read, write := dbtest.OpenRW(t)
	us := users.NewPostgresStoreRW(read, write)
	for i := range 20 {
		holder, err := us.Create(ctx, users.NewUser{Handle: fmt.Sprintf("holder%d", i), Identity: users.Identity{
			Method: users.MethodPasskey, Provider: "gitstack.example", Subject: fmt.Sprintf("cred-h%d", i)}})
		if err != nil {
			t.Fatal(err)
		}
		id := int64(3000 + i)
		var createErr, connectErr error
		dbtest.Together(
			func() {
				_, createErr = us.Create(ctx, users.NewGitHubUser(users.GitHubProfile{ID: id, Login: "gh"}, fmt.Sprintf("signup%d", i), ""))
			},
			func() {
				_, connectErr = us.SetGitHubAccount(ctx, holder.ULID, users.GitHubAccount{ID: id, Login: "gh"})
			},
		)
		if (createErr == nil) == (connectErr == nil) {
			t.Fatalf("round %d: signup err %v, connect err %v; want exactly one", i, createErr, connectErr)
		}
		if createErr != nil && !errors.Is(createErr, users.ErrIdentityTaken) && !errors.Is(createErr, users.ErrGitHubAccountTaken) {
			t.Fatalf("round %d: signup err = %v; want ErrIdentityTaken or ErrGitHubAccountTaken", i, createErr)
		}
		if connectErr != nil && !errors.Is(connectErr, users.ErrGitHubAccountTaken) {
			t.Fatalf("round %d: connect err = %v; want ErrGitHubAccountTaken", i, connectErr)
		}
		u, ok, err := us.ByIdentity(ctx, users.MethodGitHub, "", fmt.Sprint(id))
		if err != nil || !ok || u.GitHubID != id {
			t.Fatalf("round %d: the account's sign-in = (%+v, %v, %v); want its holder", i, u, ok, err)
		}
	}
}

// Two admins removing each other's admin at once: each sees the other
// still there, so only the serializable transaction keeps the server from
// losing both. Exactly one goes; the other is refused as the last admin.
func TestSetAccessRaceKeepsAnAdmin(t *testing.T) {
	ctx := context.Background()
	read, write := dbtest.OpenRW(t)
	us := users.NewPostgresStoreRW(read, write)
	no := false
	for i := range 20 {
		var pair [2]string
		for j := range pair {
			u, err := us.Create(ctx, users.NewGitHubUser(users.GitHubProfile{ID: int64(900 + 2*i + j), Login: fmt.Sprintf("admin%d-%d", i, j)}, "", ""))
			if err != nil {
				t.Fatal(err)
			}
			yes := true
			if _, err := us.SetAccess(ctx, u.ULID, users.AccessChange{Admin: &yes}); err != nil {
				t.Fatal(err)
			}
			pair[j] = u.ULID
		}
		var aErr, bErr error
		dbtest.Together(
			func() { _, aErr = us.SetAccess(ctx, pair[0], users.AccessChange{Admin: &no}) },
			func() { _, bErr = us.SetAccess(ctx, pair[1], users.AccessChange{Admin: &no}) },
		)
		if (aErr == nil) == (bErr == nil) {
			t.Fatalf("round %d: errs %v and %v; want exactly one demoted", i, aErr, bErr)
		}
		if refused := errors.Join(aErr, bErr); !errors.Is(refused, users.ErrLastAdmin) {
			t.Fatalf("round %d: refusal %v; want ErrLastAdmin", i, refused)
		}
		// The survivor is demoted outside the race, so each round starts
		// with no admin but its own pair.
		for _, uid := range pair {
			if u, _ := us.ByULID(ctx, uid); u.IsAdmin {
				// Past the last-admin guard on purpose: the store's
				// writers keep one admin.
				if _, err := db.New(write).SetUserAccess(ctx, db.SetUserAccessParams{IsAdmin: false, Disabled: u.Disabled, ULID: uid}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}
