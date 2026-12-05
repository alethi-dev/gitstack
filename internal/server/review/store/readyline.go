package store

import (
	"context"
	"slices"

	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// The ready line (docs/design/2026-12-05-policy-star-checks.md, The ready
// line). Each stack has a line, a prefix of the stack from the bottom: the
// reviews at or below it are ready. Nothing is ready until someone moves
// the line (gs stack ready, or a land request, which raises it to what it
// lands), so a new review always starts above it.
//
// The line is stored as the review id of its top ready review, not as a
// position or a count. "Ready" then means "at or below that review", in
// whatever order the stack has now: a restack, a reorder or a review split
// below it keeps what was ready, and a review changed by a push stays
// ready. When the line's review leaves the stack, the line follows it
// down (readyLineLeaves), so it never names a review that is gone.

// ReadyCount is how many reviews of order (a stack's review ids, bottom
// first) are ready under the line line: the reviews up to and including
// it. 0 when line is "" or names no review of order.
func ReadyCount(order []string, line string) int {
	if line == "" {
		return 0
	}
	return slices.Index(order, line) + 1
}

// ReadyThrough is line resolved against order: line itself when it names
// a review of the stack, "" (nothing ready) when it does not.
func ReadyThrough(order []string, line string) string {
	if ReadyCount(order, line) == 0 {
		return ""
	}
	return line
}

// ReadyReviews reads branch's open stack, in manifest order (OpenStack),
// and how many of its reviews, from the bottom, are ready: stack[:ready].
// It is the read a check planner starts from.
func ReadyReviews(ctx context.Context, rd Reader, bare, repo, branch string) (stack []*Review, ready int, err error) {
	stack, _, err = OpenStack(ctx, rd, bare, repo, branch)
	if err != nil {
		return nil, 0, err
	}
	line, err := rd.ReadyLine(ctx, branch)
	if err != nil {
		return nil, 0, err
	}
	return stack, ReadyCount(ReviewIDs(stack), line), nil
}

// ReviewIDs is the review id of each of revs, in order.
func ReviewIDs(revs []*Review) []string {
	ids := make([]string, len(revs))
	for i, r := range revs {
		ids[i] = r.ReviewID
	}
	return ids
}

// MarkReadyIn puts branch's line at reviewID, so it and every review
// below it in order are ready, through w. It returns the line before the
// move, resolved against order ("" when nothing was ready).
func MarkReadyIn(ctx context.Context, w Writer, branch string, order []string, reviewID, byULID string) (string, error) {
	old, err := w.ReadyLine(ctx, branch)
	if err != nil {
		return "", err
	}
	if err := w.SetReadyLine(ctx, branch, reviewID, byULID); err != nil {
		return "", err
	}
	return ReadyThrough(order, old), nil
}

// MarkDraftIn moves branch's line to just below reviewID in order, so
// reviewID and every review above it are not ready, through w. For the
// bottom review that leaves nothing ready. It returns the line before the
// move, resolved against order, and the line after it.
func MarkDraftIn(ctx context.Context, w Writer, branch string, order []string, reviewID, byULID string) (old, line string, err error) {
	if old, err = w.ReadyLine(ctx, branch); err != nil {
		return "", "", err
	}
	if i := slices.Index(order, reviewID); i > 0 {
		line = order[i-1]
	}
	if err := w.SetReadyLine(ctx, branch, line, byULID); err != nil {
		return "", "", err
	}
	return ReadyThrough(order, old), line, nil
}

// RaiseReadyLineIn moves branch's line up to target when it sits below
// it in order, through w: a land request through target marks it and
// everything under it ready, and never lowers a line above it. raised
// reports whether the line moved.
func RaiseReadyLineIn(ctx context.Context, w Writer, branch string, order []string, target, byULID string) (raised bool, err error) {
	want := ReadyCount(order, target)
	if want == 0 {
		return false, nil
	}
	cur, err := w.ReadyLine(ctx, branch)
	if err != nil {
		return false, err
	}
	if ReadyCount(order, cur) >= want {
		return false, nil
	}
	if err := w.SetReadyLine(ctx, branch, target, byULID); err != nil {
		return false, err
	}
	return true, nil
}

// ClearReadyLine removes branch's line through h, as a unit of work of its
// own: a deleted branch's stack is gone, and a stack pushed later under
// its name starts with nothing ready.
func ClearReadyLine(ctx context.Context, h *Handle, branch string) error {
	return Apply(ctx, h, func(w Writer) error {
		return w.SetReadyLine(ctx, branch, "", "")
	})
}

// readyLineLeaves keeps branch's line on the stack when rec, the review it
// names, stops being open. An abandoned review (abandon, fold) hands the
// line to the nearest open review below it, which was ready already; a
// landed one takes everything below it along, so nothing is left ready.
// It runs in the unit of work that saved rec, after the save, so rec is
// already out of the open reviews it reads.
func readyLineLeaves(ctx context.Context, w Writer, rec *Review) error {
	if rec.BranchName == "" || refs.ValidStackKey(rec.BranchName) != nil {
		// A record no stack key names has no line.
		return nil
	}
	line, err := w.ReadyLine(ctx, rec.BranchName)
	if err != nil || line != rec.ReviewID {
		return err
	}
	below := ""
	if rec.Status == StatusAbandoned {
		open, err := w.ListReviewRecords(ctx, Filter{Branch: rec.BranchName, Status: StatusOpen})
		if err != nil {
			return err
		}
		pos := 0
		for _, o := range open {
			if p := o.Review.PositionInStack; p < rec.PositionInStack && p > pos {
				pos, below = p, o.Review.ReviewID
			}
		}
	}
	return w.SetReadyLine(ctx, rec.BranchName, below, "")
}
