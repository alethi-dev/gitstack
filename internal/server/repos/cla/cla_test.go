package cla

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// An agreement is to one blob of one repo's CLA, by one account.
func TestAgreements(t *testing.T) {
	sqlDB := dbtest.Open(t)
	reg := registry.NewPostgresStore(sqlDB)
	for _, name := range []string{"pub", "other"} {
		if err := reg.Create(t.Context(), registry.Repo{ID: repotest.ID("alice", name), Namespace: "alice", Name: name, OwnerULID: "A", CreatedAt: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	s := New(sqlDB)
	ctx := context.Background()
	if ok, err := s.Agreed(ctx, "alice", "pub", "EVE", "b1"); err != nil || ok {
		t.Fatalf("Agreed before agreeing = %v, %v", ok, err)
	}
	if err := s.Agree(ctx, "alice", "pub", "EVE", "b1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Agree(ctx, "alice", "pub", "EVE", "b1"); err != nil {
		t.Fatalf("agreeing twice: %v", err)
	}
	for _, tt := range []struct {
		name, user, blob string
		want             bool
	}{
		{"pub", "EVE", "b1", true},
		{"pub", "EVE", "b2", false},
		{"pub", "BOB", "b1", false},
		{"other", "EVE", "b1", false},
	} {
		if ok, err := s.Agreed(ctx, "alice", tt.name, tt.user, tt.blob); err != nil || ok != tt.want {
			t.Errorf("Agreed(%s, %s, %s) = %v, %v; want %v", tt.name, tt.user, tt.blob, ok, err, tt.want)
		}
	}
	if err := s.ForgetUser(ctx, "EVE"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.Agreed(ctx, "alice", "pub", "EVE", "b1"); ok {
		t.Fatal("an agreement outlived its account")
	}
	var none *Store
	if ok, err := none.Agreed(ctx, "alice", "pub", "EVE", "b1"); ok || err != nil {
		t.Fatalf("nil store Agreed = %v, %v", ok, err)
	}
}
