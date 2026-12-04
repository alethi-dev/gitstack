package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The review summaries (docs/design/2026-10-24-storage-performance.md,
// The review data schema): after every op append the stored summary must
// equal the fold of the op log (Fixture.Summarize), whatever the op.

// systemULID is the server's own author, refs.SystemULID: the author of
// the LGTM withdrawals a revising push or an abandon writes.
const systemULID = "00000000000000000000SYSTEM"

// wantSummary fails t unless the stored summary of each of ids equals
// the fold of its op log, and returns the stored ones.
func wantSummary(t *testing.T, f Fixture, r store.Reader, ids ...string) map[string]store.Summary {
	t.Helper()
	ctx := context.Background()
	got, err := r.ReviewSummaries(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	ops, err := r.ReviewsOps(ctx, ids, f.SummaryOps)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		rows, has := ops[id]
		stored, ok := got[id]
		if !has {
			// A review with no ops has no summary at all, unless a
			// non-signal op is all it has.
			continue
		}
		if !ok {
			t.Errorf("%s has ops but no stored summary", id)
			continue
		}
		if want := f.Summarize(ctx, id, rows); !equalJSON(t, stored, want) {
			t.Errorf("%s summary = %+v\nfold of its ops = %+v", id, stored, want)
		}
	}
	return got
}

// authored is ops with their author field set to author where they name
// none, as the server stamps the ops it appends: the LGTM fold names a
// reviewer by it.
func authored(t *testing.T, author string, ops []json.RawMessage) []json.RawMessage {
	t.Helper()
	out := make([]json.RawMessage, len(ops))
	for i, o := range ops {
		var m map[string]any
		if err := json.Unmarshal(o, &m); err != nil {
			t.Fatal(err)
		}
		if _, ok := m["author"]; !ok {
			m["author"] = author
		}
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = b
	}
	return out
}

func testSummaryFollowsOps(t *testing.T, f Fixture) {
	ctx := context.Background()
	save(t, f.Handle, review(t, "R1", store.StatusOpen, "feat"), "")
	at := func(fields map[string]any, when string) json.RawMessage {
		fields["created_at"] = when
		return op(t, fields)
	}
	root, reply, other := newID(t), newID(t), newID(t)
	lastVersion := ""
	step := func(name string, author string, bundle ...json.RawMessage) store.Summary {
		t.Helper()
		appendOps(t, f.Handle, "R1", author, false, authored(t, author, bundle)...)
		got := wantSummary(t, f, f.Handle, "R1", "R2")
		if _, ok := got["R2"]; ok {
			t.Errorf("%s: R2 has a summary with no ops", name)
		}
		v, err := f.Handle.OpVersions(ctx, []string{"R1"})
		if err != nil {
			t.Fatal(err)
		}
		if v["R1"] == "" || v["R1"] == lastVersion {
			t.Errorf("%s: op version %q did not move from %q", name, v["R1"], lastVersion)
		}
		lastVersion = v["R1"]
		return got["R1"]
	}

	s := step("a thread", authorA,
		at(map[string]any{"op": "comment_created", "comment_id": root, "body": "why"}, "2026-10-20T10:00:00Z"),
		at(map[string]any{"op": "comment_created", "comment_id": other, "body": "and"}, "2026-10-20T10:00:01Z"))
	if s.OpenThreads != 2 {
		t.Errorf("two threads: open %d, want 2", s.OpenThreads)
	}
	step("a reply", authorB,
		at(map[string]any{"op": "comment_created", "comment_id": reply, "parent_id": root, "body": "because"}, "2026-10-20T10:01:00Z"))
	s = step("a resolve", authorA,
		at(map[string]any{"op": "thread_resolved", "thread_id": root}, "2026-10-20T10:02:00Z"))
	if s.OpenThreads != 1 {
		t.Errorf("after the resolve: open %d, want 1", s.OpenThreads)
	}
	s = step("a reply after the resolve", authorB,
		at(map[string]any{"op": "comment_created", "comment_id": newID(t), "parent_id": root, "body": "but"}, "2026-10-20T10:03:00Z"))
	if s.OpenThreads != 2 {
		t.Errorf("a reply after the resolve unresolves the thread: open %d, want 2", s.OpenThreads)
	}
	before := s
	s = step("an edit", authorB,
		at(map[string]any{"op": "comment_edited", "comment_id": reply, "body": "because, really"}, "2026-10-20T10:04:00Z"))
	if !equalJSON(t, s, before) {
		t.Errorf("an edit changed the summary: %+v, was %+v", s, before)
	}
	s = step("an LGTM", authorB,
		at(map[string]any{"op": "lgtm_given", "patchset": 1}, "2026-10-20T10:05:00Z"))
	if len(s.LGTMs) != 1 || s.LGTMs[0].Reviewer != authorB || s.LGTMs[0].Withdrawn || s.LGTMs[0].Patchset != 1 {
		t.Errorf("after B's LGTM: %+v", s.LGTMs)
	}
	s = step("a withdrawn LGTM", authorB,
		at(map[string]any{"op": "lgtm_withdrawn"}, "2026-10-20T10:06:00Z"))
	if len(s.LGTMs) != 1 || !s.LGTMs[0].Withdrawn || s.LGTMs[0].Patchset != 1 {
		t.Errorf("after B withdrew: %+v; want B withdrawn, keeping patchset 1", s.LGTMs)
	}
	step("another LGTM", authorA, at(map[string]any{"op": "lgtm_given", "patchset": 1}, "2026-10-20T10:07:00Z"))
	// The reset a revising push writes, and an abandon's: the system
	// withdraws A's LGTM on A's behalf.
	s = step("an LGTM reset by the server", systemULID,
		at(map[string]any{"op": "lgtm_withdrawn", "reviewer": authorA, "client_kind": "system"}, "2026-10-20T10:08:00Z"))
	for _, l := range s.LGTMs {
		if l.Reviewer == authorA && (!l.Withdrawn || l.ClientKind != "system") {
			t.Errorf("after the reset A's LGTM = %+v, want withdrawn by the system", l)
		}
		if l.Reviewer == systemULID {
			t.Errorf("the reset counts as the system's LGTM: %+v", s.LGTMs)
		}
	}
	// A retried /submit bundle, appended again with its op ids.
	retried := []json.RawMessage{
		at(map[string]any{"op": "comment_created", "comment_id": newID(t), "body": "again"}, "2026-10-20T10:09:00Z"),
		at(map[string]any{"op": "lgtm_given", "patchset": 1}, "2026-10-20T10:09:00Z"),
	}
	step("a bundle", authorB, retried...)
	step("the bundle retried", authorB, retried...)
	step("a delete", authorA, at(map[string]any{"op": "comment_deleted", "comment_id": other}, "2026-10-20T10:10:00Z"))
	step("a re-review request", authorA,
		at(map[string]any{"op": "request_re_review", "addressee": authorB}, "2026-10-20T10:11:00Z"))
	step("a resolve of the root again", authorB, at(map[string]any{"op": "thread_resolved", "thread_id": root}, "2026-10-20T10:12:00Z"))
	step("an unresolve", authorA, at(map[string]any{"op": "thread_unresolved", "thread_id": root}, "2026-10-20T10:13:00Z"))
}

// A summary is written with its ops in one unit of work: the unit's
// Writer reads it at once, and a unit that fails leaves neither.
func testSummaryInsideUnit(t *testing.T, f Fixture) {
	ctx := context.Background()
	errBoom := errors.New("boom")
	err := store.Apply(ctx, f.Handle, func(w store.Writer) error {
		if err := w.AppendOps(ctx, store.OpBundle{
			ReviewID: "R1", AuthorULID: authorB, Ops: authored(t, authorB, []json.RawMessage{lgtm(t)}), At: time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC),
		}); err != nil {
			return err
		}
		got := wantSummary(t, f, w, "R1")
		if s := got["R1"]; len(s.LGTMs) != 1 || s.LGTMs[0].Reviewer != authorB {
			t.Errorf("inside the unit R1's summary = %+v, want B's LGTM", s)
		}
		return errBoom
	})
	if !errors.Is(err, errBoom) {
		t.Fatalf("Apply = %v, want the unit's error", err)
	}
	if got, err := f.Handle.ReviewSummaries(ctx, []string{"R1"}); err != nil || len(got) != 0 {
		t.Errorf("a failed unit left a summary: %v, %v", got, err)
	}
}

// DeleteReviewOps takes the summary with the ops; DeleteReview leaves both.
func testSummaryDeleted(t *testing.T, f Fixture) {
	ctx := context.Background()
	save(t, f.Handle, review(t, "R1", store.StatusOpen, "feat"), "")
	appendOps(t, f.Handle, "R1", authorB, false, lgtm(t))
	appendOps(t, f.Handle, "R2", authorB, false, comment(t, newID(t), "x"))
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error { return w.DeleteReview(ctx, "R1") })
	got := wantSummary(t, f, f.Handle, "R1", "R2")
	if len(got) != 2 {
		t.Errorf("after the record's delete summaries = %v, want R1 and R2 (the ops stay)", got)
	}
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error { return w.DeleteReviewOps(ctx, "R1") })
	got, err := f.Handle.ReviewSummaries(ctx, []string{"R1", "R2", "bogus"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got["R1"]; ok || len(got) != 1 {
		t.Errorf("after R1's ops were deleted summaries = %v, want R2 alone", got)
	}
}

// CommentOps reads one comment's ops on one review: its create, edits and
// delete and its thread's resolves, by author, and nothing else.
func testCommentOps(t *testing.T, f Fixture) {
	ctx := context.Background()
	c, other := newID(t), newID(t)
	created, edited := comment(t, c, "first"), op(t, map[string]any{"op": "comment_edited", "comment_id": c, "body": "second"})
	resolved := op(t, map[string]any{"op": "thread_resolved", "thread_id": c})
	appendOps(t, f.Handle, "R1", authorB, false, created, comment(t, other, "elsewhere"), edited)
	appendOps(t, f.Handle, "R1", authorA, false, lgtm(t), resolved)
	appendOps(t, f.Handle, "R2", authorA, false, op(t, map[string]any{"op": "thread_resolved", "thread_id": c}))
	rows, err := f.Handle.CommentOps(ctx, "R1", c)
	if err != nil {
		t.Fatal(err)
	}
	got := canonRows(t, rows)
	if len(got) != 2 || !slices.Equal(got[authorA], canon(t, []json.RawMessage{resolved})) ||
		!slices.Equal(got[authorB], canon(t, []json.RawMessage{created, edited})) {
		t.Errorf("CommentOps(R1, c) = %v; want A's resolve and B's create and edit", got)
	}
	for _, tc := range []struct{ id, comment string }{{"R3", c}, {"R1", newID(t)}, {"R1", ""}, {"bogus", c}} {
		if rows, err := f.Handle.CommentOps(ctx, tc.id, tc.comment); err != nil || len(rows) != 0 {
			t.Errorf("CommentOps(%q, %q) = %v, %v; want none", tc.id, tc.comment, rows, err)
		}
	}
}

// PatchsetTips lists every patchset row's tip by review number, and
// follows a save that drops one; a list can leave the patchsets out.
func testPatchsetTips(t *testing.T, f Fixture) {
	ctx := context.Background()
	r10 := review(t, "R10", store.StatusOpen, "feat")
	p2 := r10.Patchsets[0]
	p2.Num, p2.Kind, p2.TipSHA = 2, store.PatchsetKindFastForward, sha(t)
	r10.Patchsets = append(r10.Patchsets, p2)
	v := save(t, f.Handle, r10, "")
	r2 := review(t, "R2", store.StatusOpen, "feat")
	save(t, f.Handle, r2, "")
	tips := func() []store.PatchsetTip {
		t.Helper()
		got, err := f.Handle.PatchsetTips(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	want := []store.PatchsetTip{
		{ReviewID: "R2", Num: 1, TipSHA: r2.Patchsets[0].TipSHA},
		{ReviewID: "R10", Num: 1, TipSHA: r10.Patchsets[0].TipSHA},
		{ReviewID: "R10", Num: 2, TipSHA: p2.TipSHA},
	}
	if got := tips(); !slices.Equal(got, want) {
		t.Errorf("PatchsetTips = %v, want %v", got, want)
	}
	r10.Patchsets = r10.Patchsets[:1]
	save(t, f.Handle, r10, v)
	if got := tips(); !slices.Equal(got, want[:2]) {
		t.Errorf("after R10 dropped patchset 2 PatchsetTips = %v, want %v", got, want[:2])
	}
	got, _, err := f.Handle.LoadReview(ctx, "R10")
	if err != nil || len(got.Patchsets) != 1 {
		t.Errorf("R10 after the drop = %+v, %v; want its first patchset alone", got, err)
	}
	// A list that reads no patchsets leaves them out, and nothing else.
	bare, err := f.Handle.ListReviewRecords(ctx, store.Filter{NoPatchsets: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(bare) != 2 || bare[0].Review.ReviewID != "R2" || bare[1].Review.ReviewID != "R10" {
		t.Fatalf("ListReviewRecords(no patchsets) = %+v, want R2 and R10", bare)
	}
	for _, rec := range bare {
		if rec.Review.Patchsets != nil || rec.Review.Title == "" || rec.Review.AuthorULID != authorA {
			t.Errorf("%s without patchsets = %+v", rec.Review.ReviewID, rec.Review)
		}
	}
}

// The reviewer filter keeps the reviews whose reviewer list names a user
// by ULID, and follows a save that drops them.
func testRecordReviewerFilter(t *testing.T, f Fixture) {
	ctx := context.Background()
	r1 := review(t, "R1", store.StatusOpen, "feat")
	r1.ReviewerULIDs = []string{authorB, "wren"}
	v1 := save(t, f.Handle, r1, "")
	r2 := review(t, "R2", store.StatusOpen, "feat")
	r2.ReviewerULIDs = []string{"wren"}
	save(t, f.Handle, r2, "")
	got, err := f.Handle.ListReviewRecords(ctx, store.Filter{ReviewerULID: authorB})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Review.ReviewID != "R1" || !slices.Equal(got[0].Review.ReviewerULIDs, r1.ReviewerULIDs) {
		t.Errorf("ListReviewRecords(reviewer B) = %+v, want R1 with its list as written", got)
	}
	r1.ReviewerULIDs = []string{"wren"}
	save(t, f.Handle, r1, v1)
	if got, err := f.Handle.ListReviewRecords(ctx, store.Filter{ReviewerULID: authorB}); err != nil || len(got) != 0 {
		t.Errorf("after B was removed ListReviewRecords(reviewer B) = %+v, %v; want none", got, err)
	}
}
