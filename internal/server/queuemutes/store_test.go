package queuemutes_test

import (
	"context"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/queuemutes"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

const (
	alice = "01HX000000000000000000000A"
	bob   = "01HX000000000000000000000B"
)

func TestMuteIsPerPersonAndGoesWithTheRepo(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	us, reg, st := users.NewPostgresStore(sqlDB), registry.NewPostgresStore(sqlDB), queuemutes.NewStore(sqlDB)
	for ulid, handle := range map[string]string{alice: "alice", bob: "bob"} {
		if err := us.Add(ctx, users.User{ULID: ulid, Handle: handle, CreatedAt: "2026-10-01T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	id, err := registry.NewID()
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Create(ctx, registry.Repo{ID: id, Namespace: "alice", Name: "examples", OwnerULID: alice, CreatedAt: "2026-10-01T00:00:00Z", Visibility: registry.VisibilityPrivate}); err != nil {
		t.Fatal(err)
	}
	want := func(when, user string, ids ...string) {
		t.Helper()
		got, err := st.List(ctx, user)
		if err != nil || !slices.Equal(got, ids) {
			t.Fatalf("%s: List = %v, %v; want %v", when, got, err, ids)
		}
	}

	want("before any mute", alice)
	for range 2 { // the second is a no-op
		if err := st.Mute(ctx, alice, id); err != nil {
			t.Fatalf("Mute: %v", err)
		}
	}
	want("muted", alice, id)
	want("someone else", bob)

	for range 2 {
		if err := st.Unmute(ctx, alice, id); err != nil {
			t.Fatalf("Unmute: %v", err)
		}
	}
	want("unmuted", alice)

	if err := st.Mute(ctx, alice, "no-such-repo"); err == nil {
		t.Error("muting a repo that does not exist succeeded")
	}
	if err := st.Mute(ctx, alice, id); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `DELETE FROM repos WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	want("repo deleted", alice)
}
