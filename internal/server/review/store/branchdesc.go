package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// MaxDescriptionBytes caps a stack description. Generous enough for a long
// markdown overview, small enough to reject accidental file pastes. Shared by
// every write surface (HTTP API, web UI) so the limit cannot drift.
const MaxDescriptionBytes = 64 * 1024

// ErrDescriptionTooLong is returned by SetBranchDescription when the trimmed
// description exceeds MaxDescriptionBytes. The HTTP/UI edges check the cap
// first for friendly errors; this is the store-level backstop for any direct
// caller.
var ErrDescriptionTooLong = fmt.Errorf("reviewstore: description exceeds %d bytes", MaxDescriptionBytes)

// BranchDescription is the stack-level description record for a branch's
// review stack, keyed by branch — not by any review — so restructuring the
// stack (split/fold/reorder) or rewriting the manifest never loses it. It is
// stored as a stack_descriptions row.
// Field names track the JSON wire format.
type BranchDescription struct {
	Branch      string `json:"branch"`
	Description string `json:"description"`
	UpdatedAt   string `json:"updated_at"`
	UpdatedBy   string `json:"updated_by_ulid,omitempty"`
}

// SaveBranchDescription writes d through h as a unit of work of its own,
// comparing the stored version with oldVersion ("" to create).
// ErrContention when it moved; it returns the new version.
func SaveBranchDescription(ctx context.Context, h *Handle, d *BranchDescription, oldVersion string) (string, error) {
	var version string
	err := Apply(ctx, h, func(w Writer) error {
		var err error
		version, err = w.SaveBranchDescription(ctx, d, oldVersion)
		return err
	})
	return version, err
}

// SetBranchDescription is the load/edit/CAS-save loop for the description,
// through h as a unit of work of its own: it replaces the description text
// (creating the record when absent) and stamps updated_at/updated_by.
// Leading/trailing whitespace is trimmed at this single choke point so no
// caller can store a whitespace-only record; an empty (or whitespace-only)
// description deletes the record.
func SetBranchDescription(ctx context.Context, h *Handle, branch, description, updatedByULID string) error {
	return Apply(ctx, h, func(w Writer) error {
		return setBranchDescription(ctx, w, branch, description, updatedByULID)
	})
}

// SetBranchDescriptionIfUnset is SetBranchDescription for a branch whose
// stack has no description (none, or only whitespace), in the same unit of
// work as the check; a branch that has one keeps it.
func SetBranchDescriptionIfUnset(ctx context.Context, h *Handle, branch, description, updatedByULID string) error {
	return Apply(ctx, h, func(w Writer) error {
		existing, _, err := w.LoadBranchDescription(ctx, branch)
		switch {
		case errors.Is(err, ErrNotFound):
		case err != nil:
			return err
		case strings.TrimSpace(existing.Description) != "":
			return nil
		}
		return setBranchDescription(ctx, w, branch, description, updatedByULID)
	})
}

func setBranchDescription(ctx context.Context, w Writer, branch, description, updatedByULID string) error {
	description = strings.TrimSpace(description)
	if description == "" {
		return w.DeleteBranchDescription(ctx, branch)
	}
	if len(description) > MaxDescriptionBytes {
		return ErrDescriptionTooLong
	}
	backoff := 2 * time.Millisecond
	for attempt := 0; attempt < maxRetries; attempt++ {
		_, oldSHA, err := w.LoadBranchDescription(ctx, branch)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		d := &BranchDescription{
			Branch:      branch,
			Description: description,
			UpdatedAt:   time.Now().UTC().Format(time.RFC3339),
			UpdatedBy:   updatedByULID,
		}
		if _, err := w.SaveBranchDescription(ctx, d, oldSHA); err != nil {
			if errors.Is(err, ErrContention) {
				time.Sleep(backoff)
				backoff *= 2
				continue
			}
			return err
		}
		return nil
	}
	return ErrContention
}

// DeleteBranchDescription removes branch's description through h, as a
// unit of work of its own, with the stack's reviewer list: every caller
// clears them when the stack goes away. An absent record is not an error
// (clearing an unset description is a no-op).
func DeleteBranchDescription(ctx context.Context, h *Handle, branch string) error {
	return Apply(ctx, h, func(w Writer) error {
		if err := w.DeleteBranchDescription(ctx, branch); err != nil {
			return err
		}
		return w.DeleteStackReviewers(ctx, branch)
	})
}
