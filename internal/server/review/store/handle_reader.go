package store

import (
	"context"
	"encoding/json"
	"time"
)

// The Handle's Reader methods: each reads through the handle's backend, and
// fails with ErrHandleClosed once the handle is closed, so an operation
// cannot read review data past the point it gave its handle back.

// LoadReview implements Reader.
func (h *Handle) LoadReview(ctx context.Context, reviewID string) (*Review, string, error) {
	r, err := h.reader()
	if err != nil {
		return nil, "", err
	}
	return r.LoadReview(ctx, reviewID)
}

// ListReviewRecords implements Reader.
func (h *Handle) ListReviewRecords(ctx context.Context, f Filter) ([]Record, error) {
	r, err := h.reader()
	if err != nil {
		return nil, err
	}
	return r.ListReviewRecords(ctx, f)
}

// ListReviewIDs implements Reader.
func (h *Handle) ListReviewIDs(ctx context.Context) ([]string, error) {
	r, err := h.reader()
	if err != nil {
		return nil, err
	}
	return r.ListReviewIDs(ctx)
}

// PatchsetTips implements Reader.
func (h *Handle) PatchsetTips(ctx context.Context) ([]PatchsetTip, error) {
	r, err := h.reader()
	if err != nil {
		return nil, err
	}
	return r.PatchsetTips(ctx)
}

// ReviewVersions implements Reader.
func (h *Handle) ReviewVersions(ctx context.Context, reviewIDs []string) (map[string]string, error) {
	r, err := h.reader()
	if err != nil {
		return nil, err
	}
	return r.ReviewVersions(ctx, reviewIDs)
}

// RecordsVersion implements Reader.
func (h *Handle) RecordsVersion(ctx context.Context) (string, error) {
	r, err := h.reader()
	if err != nil {
		return "", err
	}
	return r.RecordsVersion(ctx)
}

// ScanReviewRecords implements Reader.
func (h *Handle) ScanReviewRecords(ctx context.Context, fn func(Record)) (RecordScan, error) {
	r, err := h.reader()
	if err != nil {
		return RecordScan{}, err
	}
	return r.ScanReviewRecords(ctx, fn)
}

// NextReviewID implements Reader.
func (h *Handle) NextReviewID(ctx context.Context) (int, error) {
	r, err := h.reader()
	if err != nil {
		return 0, err
	}
	return r.NextReviewID(ctx)
}

// ReviewOps implements Reader.
func (h *Handle) ReviewOps(ctx context.Context, reviewID string) ([]AuthorOps, error) {
	r, err := h.reader()
	if err != nil {
		return nil, err
	}
	return r.ReviewOps(ctx, reviewID)
}

// UserOps implements Reader.
func (h *Handle) UserOps(ctx context.Context, reviewID, authorULID string) ([]json.RawMessage, error) {
	r, err := h.reader()
	if err != nil {
		return nil, err
	}
	return r.UserOps(ctx, reviewID, authorULID)
}

// ReviewsOps implements Reader.
func (h *Handle) ReviewsOps(ctx context.Context, reviewIDs []string, f OpFilter) (map[string][]AuthorOps, error) {
	r, err := h.reader()
	if err != nil {
		return nil, err
	}
	return r.ReviewsOps(ctx, reviewIDs, f)
}

// OpVersions implements Reader.
func (h *Handle) OpVersions(ctx context.Context, reviewIDs []string) (map[string]string, error) {
	r, err := h.reader()
	if err != nil {
		return nil, err
	}
	return r.OpVersions(ctx, reviewIDs)
}

// ReviewSummaries implements Reader.
func (h *Handle) ReviewSummaries(ctx context.Context, reviewIDs []string) (map[string]Summary, error) {
	r, err := h.reader()
	if err != nil {
		return nil, err
	}
	return r.ReviewSummaries(ctx, reviewIDs)
}

// CommentOps implements Reader.
func (h *Handle) CommentOps(ctx context.Context, reviewID, commentID string) ([]AuthorOps, error) {
	r, err := h.reader()
	if err != nil {
		return nil, err
	}
	return r.CommentOps(ctx, reviewID, commentID)
}

// ReviewsActivity implements Reader.
func (h *Handle) ReviewsActivity(ctx context.Context, reviewIDs []string) (map[string]OpActivity, error) {
	r, err := h.reader()
	if err != nil {
		return nil, err
	}
	return r.ReviewsActivity(ctx, reviewIDs)
}

// CommentReview implements Reader.
func (h *Handle) CommentReview(ctx context.Context, commentID string) (string, error) {
	r, err := h.reader()
	if err != nil {
		return "", err
	}
	return r.CommentReview(ctx, commentID)
}

// LoadBranchDescription implements Reader.
func (h *Handle) LoadBranchDescription(ctx context.Context, branch string) (*BranchDescription, string, error) {
	r, err := h.reader()
	if err != nil {
		return nil, "", err
	}
	return r.LoadBranchDescription(ctx, branch)
}

// BranchDescriptions implements Reader.
func (h *Handle) BranchDescriptions(ctx context.Context) (map[string]*BranchDescription, error) {
	r, err := h.reader()
	if err != nil {
		return nil, err
	}
	return r.BranchDescriptions(ctx)
}

// ReadyLine implements Reader.
func (h *Handle) ReadyLine(ctx context.Context, branch string) (string, error) {
	r, err := h.reader()
	if err != nil {
		return "", err
	}
	return r.ReadyLine(ctx, branch)
}

// ReadyLineLowered implements Reader.
func (h *Handle) ReadyLineLowered(ctx context.Context, branch string) (string, time.Time, error) {
	r, err := h.reader()
	if err != nil {
		return "", time.Time{}, err
	}
	return r.ReadyLineLowered(ctx, branch)
}

// ReadyLines implements Reader.
func (h *Handle) ReadyLines(ctx context.Context) (map[string]string, error) {
	r, err := h.reader()
	if err != nil {
		return nil, err
	}
	return r.ReadyLines(ctx)
}

// StackReviewers implements Reader.
func (h *Handle) StackReviewers(ctx context.Context, branch string) ([]StackReviewer, error) {
	r, err := h.reader()
	if err != nil {
		return nil, err
	}
	return r.StackReviewers(ctx, branch)
}

// FrequentReviewers implements Reader.
func (h *Handle) FrequentReviewers(ctx context.Context, authorULID string, n int) (FrequentReviewers, error) {
	r, err := h.reader()
	if err != nil {
		return FrequentReviewers{}, err
	}
	return r.FrequentReviewers(ctx, authorULID, n)
}

// LandJournals implements Reader.
func (h *Handle) LandJournals(ctx context.Context) ([]string, error) {
	r, err := h.reader()
	if err != nil {
		return nil, err
	}
	return r.LandJournals(ctx)
}

// LandJournal implements Reader.
func (h *Handle) LandJournal(ctx context.Context, id string) ([]byte, error) {
	r, err := h.reader()
	if err != nil {
		return nil, err
	}
	return r.LandJournal(ctx, id)
}
