package store

import "time"

// UpdatedAt is when the review last changed in a way its record dates: the
// latest of its creation, its patchsets, its land and its abandon, as the
// RFC 3339 text the record holds. Edits that the record does not date (a
// new title, base or reviewer, a needs-rebase flag) and comments and
// approvals, which are ops kept apart from the record, do not move it. A
// record with no timestamp that parses answers its CreatedAt as is.
func (r *Review) UpdatedAt() string {
	_, text := r.latestEvent()
	return text
}

// ActivityAt is when anything last happened on the review: the latest of
// UpdatedAt's events, its last title, merge kind or reviewer edit
// (EditedAt), and lastOp, the newest op on its op log (OpActivity.LastAt,
// zero for a review with none). It answers RFC 3339 text: the record's own
// when a record event is the latest, lastOp in UTC to the second
// otherwise. It never moves back while ops are only appended and edits
// only restamp EditedAt, except where UpdatedAt itself can (a reopened
// PR-synced review clears its land or close time).
func (r *Review) ActivityAt(lastOp time.Time) string {
	best, text := r.latestEvent()
	if t, err := time.Parse(time.RFC3339Nano, r.EditedAt); err == nil && (best.IsZero() || t.After(best)) {
		best, text = t, r.EditedAt
	}
	if !lastOp.IsZero() && (best.IsZero() || lastOp.After(best)) {
		text = lastOp.UTC().Format(time.RFC3339)
	}
	return text
}

// MarkEdited dates an edit to the record's title, default merge kind or
// reviewers, which ActivityAt (and not UpdatedAt) counts.
func (r *Review) MarkEdited(at time.Time) {
	r.EditedAt = at.UTC().Format(time.RFC3339)
}

// latestEvent is the latest timestamp UpdatedAt counts and its text; the
// zero time and CreatedAt when none parses.
func (r *Review) latestEvent() (time.Time, string) {
	best, text := time.Time{}, r.CreatedAt
	r.eachEvent(func(t time.Time, s string) {
		if best.IsZero() || t.After(best) {
			best, text = t, s
		}
	})
	return best, text
}

// eachEvent calls fn with every timestamp the record holds that parses.
func (r *Review) eachEvent(fn func(time.Time, string)) {
	visit := func(s string) {
		if s == "" {
			return
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			fn(t, s)
		}
	}
	visit(r.CreatedAt)
	for i := range r.Patchsets {
		visit(r.Patchsets[i].CreatedAt)
	}
	visit(r.LandedAt)
	visit(r.AbandonedAt)
}
