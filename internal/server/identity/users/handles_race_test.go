package users_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// A user signing up and an org being created with one handle at once:
// both check the other table first and can both see a miss, so only the
// handles table stops them. Exactly one gets the handle.
func TestHandleRaceUserAndOrg(t *testing.T) {
	ctx := context.Background()
	read, write := dbtest.OpenRW(t)
	us := users.NewPostgresStoreRW(read, write)
	ons := registry.NewOrgNamespacePostgresStoreRW(read, write)
	for i := range 20 {
		handle := fmt.Sprintf("race%d", i)
		uid, err := ulid.New()
		if err != nil {
			t.Fatal(err)
		}
		var userErr, orgErr error
		dbtest.Together(
			func() { userErr = us.Add(ctx, users.User{ULID: uid, Handle: handle, CreatedAt: "t"}) },
			func() {
				orgErr = ons.Add(ctx, registry.OrgNamespace{Handle: handle, GitHubOwner: handle, CreatedAt: "t"})
			},
		)
		if (userErr == nil) == (orgErr == nil) {
			t.Fatalf("round %d: user err %v, org err %v; want exactly one to take %q", i, userErr, orgErr, handle)
		}
		_, isUser := us.ByHandle(ctx, handle)
		_, isOrg := ons.ByHandle(ctx, handle)
		if isUser == isOrg {
			t.Fatalf("round %d: %q is a user: %v, an org: %v; want exactly one", i, handle, isUser, isOrg)
		}
	}
}

// The same race through a GitHub signup.
func TestHandleRaceSignupAndOrg(t *testing.T) {
	ctx := context.Background()
	read, write := dbtest.OpenRW(t)
	us := users.NewPostgresStoreRW(read, write)
	ons := registry.NewOrgNamespacePostgresStoreRW(read, write)
	for i := range 20 {
		handle := fmt.Sprintf("signup%d", i)
		var userErr, orgErr error
		dbtest.Together(
			func() {
				_, userErr = us.Create(ctx, users.NewGitHubUser(users.GitHubProfile{ID: int64(1000 + i), Login: handle}, "", ""))
			},
			func() {
				orgErr = ons.Add(ctx, registry.OrgNamespace{Handle: handle, GitHubOwner: handle, CreatedAt: "t"})
			},
		)
		if (userErr == nil) == (orgErr == nil) {
			t.Fatalf("round %d: signup err %v, org err %v; want exactly one", i, userErr, orgErr)
		}
		if userErr != nil && !errors.Is(userErr, users.ErrHandleTaken) {
			t.Fatalf("round %d: signup err = %v; want ErrHandleTaken", i, userErr)
		}
		if orgErr != nil && !errors.Is(orgErr, registry.ErrHandleTaken) {
			t.Fatalf("round %d: org err = %v; want ErrHandleTaken", i, orgErr)
		}
	}
}

// A handle follows its owner: a rename frees the old handle and takes the
// new one, and deleting the user or the org frees it for the other kind.
func TestHandleClaimFollowsRenameAndDelete(t *testing.T) {
	ctx := context.Background()
	read, write := dbtest.OpenRW(t)
	us := users.NewPostgresStoreRW(read, write)
	ons := registry.NewOrgNamespacePostgresStoreRW(read, write)
	uid, err := ulid.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := us.Add(ctx, users.User{ULID: uid, Handle: "alice", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := ons.Add(ctx, registry.OrgNamespace{Handle: "alice", CreatedAt: "t"}); !errors.Is(err, registry.ErrHandleTaken) {
		t.Fatalf("org on a user's handle: err = %v; want ErrHandleTaken", err)
	}
	u, _ := us.ByULID(ctx, uid)
	u.Handle = "alicia"
	if err := us.Update(ctx, *u); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if err := ons.Add(ctx, registry.OrgNamespace{Handle: "alice", CreatedAt: "t"}); err != nil {
		t.Fatalf("org on the old handle after the rename: %v", err)
	}
	if err := ons.Add(ctx, registry.OrgNamespace{Handle: "alicia", CreatedAt: "t"}); !errors.Is(err, registry.ErrHandleTaken) {
		t.Fatalf("org on the new handle: err = %v; want ErrHandleTaken", err)
	}
	if err := ons.Delete(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	if err := us.Delete(ctx, uid); err != nil {
		t.Fatal(err)
	}
	other, err := ulid.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := us.Add(ctx, users.User{ULID: other, Handle: "alice", CreatedAt: "t"}); err != nil {
		t.Fatalf("user on a deleted org's handle: %v", err)
	}
	if err := ons.Add(ctx, registry.OrgNamespace{Handle: "alicia", CreatedAt: "t"}); err != nil {
		t.Fatalf("org on a deleted user's handle: %v", err)
	}
}
