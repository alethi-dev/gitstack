package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// plantInvalid stores an option-shaped record for id (base_sha
// "--exec=<v>"), one the store refuses to load, and returns its body.
func plantInvalid(t *testing.T, bare, id, v string) {
	t.Helper()
	bad := validReviewWithPatchset()
	bad.ReviewID = id
	bad.Patchsets[0].BaseSHA = "--exec=" + v
	body, err := store.MarshalReview(bad)
	if err != nil {
		t.Fatal(err)
	}
	reviewdbtest.PlantRecord(t, bare, id, body)
}

// The audit flags an option-shaped record next to a good one, and the
// prune deletes it, its ops and its pin, and nothing else.
func TestPruneInvalidReviewsDeletesOnlyFlaggedRecords(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	reviewWithPatchsets(t, bare, "R1", realCommit(t, bare, "r1"))
	plantInvalid(t, bare, "R2", "true")
	plantLooseRef(t, bare, "refs/gitstack/reviews/R2/patchsets/1", realCommit(t, bare, "r2"))

	audit, err := store.AuditReviews(ctx, openBare(bare), bare)
	if err != nil {
		t.Fatal(err)
	}
	if len(audit.Invalid) != 1 || audit.Invalid[0].ReviewID != "R2" || audit.Invalid[0].Kind != store.AuditKindValidation {
		t.Fatalf("Invalid = %+v; want R2 by validation", audit.Invalid)
	}
	rep, err := store.PruneInvalidReviews(ctx, openBare(bare), bare, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(rep.Records, ",") != "R2" || strings.Join(rep.Refs, ",") != "refs/gitstack/reviews/R2/patchsets/1" {
		t.Errorf("prune = %+v; want R2's record and pin", rep)
	}
	if _, _, err := openBare(bare).LoadReview(ctx, "R1"); err != nil {
		t.Errorf("R1 did not survive the prune: %v", err)
	}
	if _, _, err := openBare(bare).LoadReview(ctx, "R2"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("R2 after the prune: %v, want ErrNotFound", err)
	}
}

// The prune deletes a record only while its version is still the one the
// audit saw: one rewritten in between is refused (ErrContention) with
// nothing deleted, and a fresh prune audits it again and deletes it.
func TestPruneInvalidReviewsRefusesAMovedRecord(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	plantInvalid(t, bare, "R2", "true")
	plantInvalid(t, bare, "R3", "true")
	audit, err := store.AuditReviews(ctx, openBare(bare), bare)
	if err != nil {
		t.Fatal(err)
	}
	if len(audit.Invalid) != 2 {
		t.Fatalf("Invalid = %+v; want R2 and R3", audit.Invalid)
	}
	plantInvalid(t, bare, "R2", "false") // a new version the audit never saw
	if err := store.DeleteRecords(ctx, openBare(bare), audit.Invalid); !errors.Is(err, store.ErrContention) {
		t.Fatalf("delete after R2 moved: err = %v, want ErrContention", err)
	}
	ids, err := openBare(bare).ListReviewIDs(ctx)
	if err != nil || strings.Join(ids, ",") != "R2,R3" {
		t.Errorf("records after the refused delete = %v, %v; want R2 and R3 kept", ids, err)
	}
	rep, err := store.PruneInvalidReviews(ctx, openBare(bare), bare, false)
	if err != nil || strings.Join(rep.Records, ",") != "R2,R3" {
		t.Errorf("a fresh prune = %+v, %v; want R2 and R3 deleted", rep, err)
	}
}

// A pin dangling under a record the prune deletes anyway goes with the
// record, listed once, not planned again by the dangling-patchset repair.
func TestPruneInvalidReviewsCountsPinUnderDeletedRecordOnce(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	plantInvalid(t, bare, "R3", "true")
	plantLooseRef(t, bare, "refs/gitstack/reviews/R3/patchsets/1", missingSHA)
	rep, err := store.PruneInvalidReviews(ctx, openBare(bare), bare, false)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, ref := range rep.Refs {
		if ref == "refs/gitstack/reviews/R3/patchsets/1" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("pin listed %d times in %v; want once", count, rep.Refs)
	}
	if _, err := refs.ReadTip(ctx, bare, "refs/gitstack/reviews/R3/patchsets/1"); !errors.Is(err, refs.ErrNoSuchRef) {
		t.Errorf("pin still exists: %v", err)
	}
}

// The audit reports a patchset whose tip object is missing on a record
// that loads (the pin kind), with its number and whether the row is still
// there; the prune removes exactly that pin and those rows, and the record
// and its healthy patchsets stay.
func TestAuditReviewsReportsDanglingPatchsets(t *testing.T) {
	bare := newBare(t)
	ctx := context.Background()
	c := realCommit(t, bare, "c")
	reviewWithPatchsets(t, bare, "R1", c, missingSHA)
	plantLooseRef(t, bare, "refs/gitstack/reviews/R1/patchsets/2", missingSHA)
	reviewWithPatchsets(t, bare, "R2", c, missingSHA) // row only

	rep, err := store.AuditReviews(ctx, openBare(bare), bare)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Invalid) != 2 {
		t.Fatalf("Invalid = %+v; want two pin findings", rep.Invalid)
	}
	byID := map[string]store.AuditFinding{}
	for _, f := range rep.Invalid {
		byID[f.ReviewID] = f
	}
	r1, r2 := byID["R1"], byID["R2"]
	if r1.Kind != store.AuditKindPin || r1.Patchset != 2 || !r1.HasRow || r1.Ref != "refs/gitstack/reviews/R1/patchsets/2" || r1.BlobSHA != missingSHA ||
		!strings.Contains(r1.Error, "pin and record row") {
		t.Errorf("R1 finding = %+v; want the pin kind, patchset 2, pin and row", r1)
	}
	if r2.Kind != store.AuditKindPin || r2.Patchset != 2 || r2.Ref != "" || !strings.Contains(r2.Error, "pin already gone") {
		t.Errorf("R2 finding = %+v; want a row-only pin finding", r2)
	}
	got, err := store.PruneInvalidReviews(ctx, openBare(bare), bare, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Refs, ",") != "refs/gitstack/reviews/R1/patchsets/2" || strings.Join(got.Rows, ",") != "R1/2,R2/2" {
		t.Errorf("prune = %+v; want one pin and two rows", got)
	}
	for _, id := range []string{"R1", "R2"} {
		rec, _, err := openBare(bare).LoadReview(ctx, id)
		if err != nil || len(rec.Patchsets) != 1 || rec.Patchsets[0].TipSHA != c {
			t.Errorf("%s after the prune = %+v, %v; want only its real patchset", id, rec, err)
		}
	}
}
