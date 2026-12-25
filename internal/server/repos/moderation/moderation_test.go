package moderation

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/tally"
)

func TestBlocks(t *testing.T) {
	sqlDB := dbtest.Open(t)
	reg := registry.NewPostgresStore(sqlDB)
	if err := reg.Create(t.Context(), registry.Repo{ID: repotest.ID("alice", "pub"), Namespace: "alice", Name: "pub", OwnerULID: "A", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	s := New(sqlDB)
	ctx := context.Background()
	if err := s.Block(ctx, "alice", "pub", "BOB", "A"); err != nil {
		t.Fatal(err)
	}
	if err := s.Block(ctx, "alice", "pub", "BOB", "A"); err != nil {
		t.Fatalf("blocking twice: %v", err)
	}
	if ok, err := s.IsBlocked(ctx, "alice", "pub", "BOB"); err != nil || !ok {
		t.Fatalf("IsBlocked = %v, %v", ok, err)
	}
	if ok, _ := s.IsBlocked(ctx, "alice", "other", "BOB"); ok {
		t.Fatal("a block reached another repo")
	}
	if list, _ := s.List(ctx, "alice", "pub"); len(list) != 1 || list[0].CreatedBy != "A" {
		t.Fatalf("List = %+v", list)
	}
	if ok, err := s.Unblock(ctx, "alice", "pub", "BOB"); err != nil || !ok {
		t.Fatalf("Unblock = %v, %v", ok, err)
	}
	if ok, _ := s.IsBlocked(ctx, "alice", "pub", "BOB"); ok {
		t.Fatal("still blocked")
	}
	var none *Store
	if ok, err := none.IsBlocked(ctx, "alice", "pub", "BOB"); ok || err != nil {
		t.Fatal("a nil store blocked someone")
	}
}

func TestHiddenComments(t *testing.T) {
	sqlDB := dbtest.Open(t)
	reg := registry.NewPostgresStore(sqlDB)
	if err := reg.Create(t.Context(), registry.Repo{ID: repotest.ID("alice", "pub"), Namespace: "alice", Name: "pub", OwnerULID: "A", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	s := New(sqlDB)
	ctx := context.Background()
	if err := s.Hide(ctx, "alice", "pub", "C1", "A"); err != nil {
		t.Fatal(err)
	}
	if err := s.Block(ctx, "alice", "pub", "BOB", "A"); err != nil {
		t.Fatal(err)
	}
	cctx, totals := tally.With(ctx)
	h, err := s.HiddenIn(cctx, "alice", "pub")
	if err != nil || !h.Comments["C1"] || !h.Authors["BOB"] || h.Comments["BOB"] || h.Authors["C1"] || h.Empty() {
		t.Fatalf("HiddenIn = %+v, %v", h, err)
	}
	if n := totals.Count(tally.Postgres); n != 1 {
		t.Errorf("HiddenIn made %d queries, want 1", n)
	}
	if ok, _ := s.Unhide(ctx, "alice", "pub", "C1"); !ok {
		t.Fatal("Unhide found nothing")
	}
	if h, _ := s.HiddenIn(ctx, "alice", "pub"); h.Comments["C1"] {
		t.Fatal("still hidden")
	}
}
