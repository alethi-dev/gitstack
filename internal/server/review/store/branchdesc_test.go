package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

func TestBranchDescriptionSetLoadRoundTrip(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	if err := store.SetBranchDescription(ctx, openBare(bare), "add-auth", "Auth stack: model → service → UI.", "01HPABCDEFGHJKMNPQRSTVWXYZ"); err != nil {
		t.Fatalf("set: %v", err)
	}
	got, _, err := openBare(bare).LoadBranchDescription(ctx, "add-auth")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got.Branch != "add-auth" || got.Description != "Auth stack: model → service → UI." {
		t.Errorf("round-trip: %+v", got)
	}
	if got.UpdatedAt == "" || got.UpdatedBy != "01HPABCDEFGHJKMNPQRSTVWXYZ" {
		t.Errorf("stamps: %+v", got)
	}
}

func TestBranchDescriptionReplace(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	if err := store.SetBranchDescription(ctx, openBare(bare), "add-auth", "first", ""); err != nil {
		t.Fatalf("set: %v", err)
	}
	if err := store.SetBranchDescription(ctx, openBare(bare), "add-auth", "second", ""); err != nil {
		t.Fatalf("replace: %v", err)
	}
	got, _, err := openBare(bare).LoadBranchDescription(ctx, "add-auth")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got.Description != "second" {
		t.Errorf("Description = %q; want %q", got.Description, "second")
	}
}

func TestBranchDescriptionLoadNotFound(t *testing.T) {
	bare := newBare(t)
	if _, _, err := openBare(bare).LoadBranchDescription(context.Background(), "no-such-branch"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("err = %v; want ErrNotFound", err)
	}
}

func TestBranchDescriptionEmptyClears(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	if err := store.SetBranchDescription(ctx, openBare(bare), "add-auth", "something", ""); err != nil {
		t.Fatalf("set: %v", err)
	}
	if err := store.SetBranchDescription(ctx, openBare(bare), "add-auth", "", ""); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if _, _, err := openBare(bare).LoadBranchDescription(ctx, "add-auth"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("err = %v; want ErrNotFound after clear", err)
	}
	// Clearing an already-unset description is a no-op, not an error.
	if err := store.SetBranchDescription(ctx, openBare(bare), "add-auth", "", ""); err != nil {
		t.Errorf("clear unset: %v", err)
	}
}

// TestBranchDescriptionWhitespaceTrimmed pins the single-choke-point trim: a
// whitespace-only description clears, and surrounding whitespace never lands
// in the stored record regardless of which caller wrote it.
func TestBranchDescriptionWhitespaceTrimmed(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	if err := store.SetBranchDescription(ctx, openBare(bare), "add-auth", "  padded text \n", ""); err != nil {
		t.Fatalf("set: %v", err)
	}
	got, _, err := openBare(bare).LoadBranchDescription(ctx, "add-auth")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got.Description != "padded text" {
		t.Errorf("Description = %q; want trimmed %q", got.Description, "padded text")
	}
	// Whitespace-only equals clear.
	if err := store.SetBranchDescription(ctx, openBare(bare), "add-auth", " \n\t ", ""); err != nil {
		t.Fatalf("whitespace clear: %v", err)
	}
	if _, _, err := openBare(bare).LoadBranchDescription(ctx, "add-auth"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("err = %v; want ErrNotFound after whitespace-only set", err)
	}
}

func TestBranchDescriptionSaveCASRejectsStaleOldSHA(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	d := &store.BranchDescription{Branch: "add-auth", Description: "v1", UpdatedAt: "2026-05-17T10:00:00Z"}
	if _, err := store.SaveBranchDescription(ctx, openBare(bare), d, ""); err != nil {
		t.Fatalf("create: %v", err)
	}
	d.Description = "v2"
	if _, err := store.SaveBranchDescription(ctx, openBare(bare), d, "0000000000000000000000000000000000000001"); !errors.Is(err, store.ErrContention) {
		t.Errorf("err = %v; want ErrContention", err)
	}
}

// TestBranchDescriptionTooLong pins the store-level backstop: the cap is
// enforced at the SetBranchDescription choke point, not just at the HTTP/UI
// edges, and it applies post-trim.
func TestBranchDescriptionTooLong(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	huge := strings.Repeat("a", store.MaxDescriptionBytes+1)
	if err := store.SetBranchDescription(ctx, openBare(bare), "add-auth", huge, ""); !errors.Is(err, store.ErrDescriptionTooLong) {
		t.Errorf("err = %v; want ErrDescriptionTooLong", err)
	}
	if _, _, err := openBare(bare).LoadBranchDescription(ctx, "add-auth"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("err = %v; want ErrNotFound (nothing stored)", err)
	}
	// Exactly at the cap after trimming surrounding whitespace is accepted.
	atCap := "  " + strings.Repeat("a", store.MaxDescriptionBytes) + " \n"
	if err := store.SetBranchDescription(ctx, openBare(bare), "add-auth", atCap, ""); err != nil {
		t.Fatalf("set at cap: %v", err)
	}
}

func TestBranchDescriptionInvalidBranch(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	if err := store.SetBranchDescription(ctx, openBare(bare), "bad branch name", "text", ""); err == nil {
		t.Error("want error for invalid branch name")
	}
	if err := store.SetBranchDescription(ctx, openBare(bare), "_next_push_id", "text", ""); err == nil {
		t.Error("want error for reserved branch name")
	}
}
