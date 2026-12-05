// Package storetest is the review data store's contract suite: one set of
// tests over the store.Backend interface, run against its Postgres
// implementation from package reviewdb's tests. It pins the behaviors that
// are easy to change by accident: reviews order by number, a retried
// bundle is appended again, ops keep their per-author grouping, CAS
// refusals, version tokens that move when they should and only then, and
// a unit of work that fails leaves none of its writes.
package storetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Fixture is one empty repo served by the implementation under test.
type Fixture struct {
	// Handle serves the repo. The suite closes it in one test; give every
	// call to the fixture function a handle of its own.
	Handle *store.Handle
	// Open returns another handle on the same repo, as a concurrent
	// operation would open its own: a handle belongs to one goroutine
	// while it runs an Apply.
	Open func(t *testing.T) *store.Handle
	// Commit returns the id of a new commit in the repo. A CI request's
	// tip is checked only for its shape.
	Commit func(t *testing.T) string
	// PlantRecord stores body, a JSON object, as reviewID's record as it
	// is, without the checks a save makes: a record written before a check
	// it fails existed, or imported around them.
	PlantRecord func(t *testing.T, reviewID string, body []byte)
	// Summarize is the fold a stored summary must equal
	// (projection.Summarize), over ops read with SummaryOps.
	Summarize  func(ctx context.Context, reviewID string, rows []store.AuthorOps) store.Summary
	SummaryOps store.OpFilter
}

// Run runs the suite, calling newFixture for a fresh repo in each test.
func Run(t *testing.T, newFixture func(t *testing.T) Fixture) {
	tests := []struct {
		name string
		fn   func(t *testing.T, f Fixture)
	}{
		{"RecordRoundTrip", testRecordRoundTrip},
		{"RecordCAS", testRecordCAS},
		{"RecordNotFound", testRecordNotFound},
		{"RecordRejectsInvalid", testRecordRejectsInvalid},
		{"RecordRefusesUnstorableText", testRecordRefusesUnstorableText},
		{"RecordListFilters", testRecordListFilters},
		{"RecordListOrdersByNumber", testRecordListOrder},
		{"RecordReviewerFilter", testRecordReviewerFilter},
		{"PatchsetTips", testPatchsetTips},
		{"RecordDelete", testRecordDelete},
		{"ReviewVersions", testReviewVersions},
		{"RecordsVersion", testRecordsVersion},
		{"RecordScan", testRecordScan},
		{"NextReviewID", testNextReviewID},
		{"OpsPerAuthorGrouping", testOpsPerAuthor},
		{"OpsBundleOrder", testOpsBundleOrder},
		{"OpsDuplicatesKept", testOpsDuplicatesKept},
		{"OpsUnique", testOpsUnique},
		{"OpsRefused", testOpsRefused},
		{"OpsKindFilter", testOpsKindFilter},
		{"OpsWithoutBodies", testOpsWithoutBodies},
		{"OpsRefuseUnstorableText", testOpsRefuseUnstorableText},
		{"OpsLGTMOnAResetPatchset", testOpsLGTMOnResetPatchset},
		{"OpVersions", testOpVersions},
		{"ReviewsActivity", testReviewsActivity},
		{"CommentReview", testCommentReview},
		{"CommentOps", testCommentOps},
		{"SummaryFollowsOps", testSummaryFollowsOps},
		{"SummaryInsideUnit", testSummaryInsideUnit},
		{"SummaryDeleted", testSummaryDeleted},
		{"OpsDeleted", testOpsDeleted},
		{"Descriptions", testDescriptions},
		{"DescriptionsRefuseUnstorableText", testDescriptionsRefuseUnstorableText},
		{"DescriptionsListed", testDescriptionsListed},
		{"DescriptionsSet", testDescriptionsSet},
		{"ReadyLines", testReadyLines},
		{"ReadyLineFollowsLeavingReview", testReadyLineFollowsLeavingReview},
		{"ReadyLineHelpers", testReadyLineHelpers},
		{"Counters", testCounters},
		{"CountersContention", testCountersContention},
		{"LandJournals", testLandJournals},
		{"CIRequests", testCIRequests},
		{"RecordedManifestCAS", testRecordedManifestCAS},
		{"CatchupFailures", testCatchupFailures},
		{"PushRows", testPushRows},
		{"ApplyGroupsWrites", testApplyGroups},
		{"ApplyFailingUnit", testApplyFailing},
		{"ApplyRefusesTheHandle", testApplyRefusesHandle},
		{"ClosedHandle", testClosedHandle},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.fn(t, newFixture(t))
		})
	}
}

// Author and comment ids: valid ULIDs, authorA sorting before authorB.
const (
	authorA = "01HV0000000000000000000AAA"
	authorB = "01HV0000000000000000000BBB"
)

func sha(t *testing.T) string {
	t.Helper()
	var b [20]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b[:])
}

func newID(t *testing.T) string {
	t.Helper()
	// A ULID-shaped id that sorts by creation within the test: a fixed
	// prefix and a counter.
	idMu.Lock()
	defer idMu.Unlock()
	idSeq++
	return fmt.Sprintf("01HW%022d", idSeq)
}

var (
	idMu  sync.Mutex
	idSeq int
)

// review is a valid open record for id on branch.
func review(t *testing.T, id, status, branch string) *store.Review {
	t.Helper()
	return &store.Review{
		ReviewID:         id,
		Repo:             "myapp",
		BranchName:       branch,
		BaseBranch:       "main",
		PositionInStack:  1,
		AuthorULID:       authorA,
		Title:            "demo " + id,
		Status:           status,
		CreatedAt:        "2026-10-20T10:00:00Z",
		DefaultMergeKind: store.MergeKindSquash,
		Patchsets: []store.Patchset{{
			Num: 1, Kind: store.PatchsetKindInitial, TipSHA: sha(t), BaseSHA: sha(t),
			CommitSHAs: []string{sha(t)}, BranchPushID: "P1", CreatedAt: "2026-10-20T10:00:00Z",
			PushedByULID: authorA,
		}},
	}
}

func save(t *testing.T, h *store.Handle, r *store.Review, old string) string {
	t.Helper()
	v, err := saveErr(h, r, old)
	if err != nil {
		t.Fatalf("save %s: %v", r.ReviewID, err)
	}
	return v
}

func saveErr(h *store.Handle, r *store.Review, old string) (string, error) {
	ctx := context.Background()
	var v string
	err := store.Apply(ctx, h, func(w store.Writer) error {
		var err error
		v, err = w.SaveReview(ctx, r, old)
		return err
	})
	return v, err
}

func apply(t *testing.T, h *store.Handle, fn func(ctx context.Context, w store.Writer) error) {
	t.Helper()
	ctx := context.Background()
	if err := store.Apply(ctx, h, func(w store.Writer) error { return fn(ctx, w) }); err != nil {
		t.Fatal(err)
	}
}

func testRecordRoundTrip(t *testing.T, f Fixture) {
	ctx := context.Background()
	r := review(t, "R1", store.StatusOpen, "add-auth")
	r.ReviewerULIDs = []string{authorB}
	v := save(t, f.Handle, r, "")
	if v == "" {
		t.Fatal("save returned no version")
	}
	got, gotV, err := f.Handle.LoadReview(ctx, "R1")
	if err != nil {
		t.Fatal(err)
	}
	if gotV != v {
		t.Errorf("load version = %q, save returned %q", gotV, v)
	}
	if !equalJSON(t, got, r) {
		t.Errorf("load = %+v\nwant %+v", got, r)
	}

	// A rebase land records the base its commits sit on next to its top.
	landed := review(t, "R2", store.StatusLanded, "add-auth")
	landed.LandedMergeKind = store.MergeKindRebase
	landed.LandedCommitSHA, landed.LandedBaseSHA = sha(t), sha(t)
	save(t, f.Handle, landed, "")
	got, _, err = f.Handle.LoadReview(ctx, "R2")
	if err != nil {
		t.Fatal(err)
	}
	if got.LandedBaseSHA != landed.LandedBaseSHA || !equalJSON(t, got, landed) {
		t.Errorf("landed load = %+v\nwant %+v", got, landed)
	}
}

func testRecordCAS(t *testing.T, f Fixture) {
	ctx := context.Background()
	r := review(t, "R1", store.StatusOpen, "b")
	v1 := save(t, f.Handle, r, "")
	if _, err := saveErr(f.Handle, r, ""); !errors.Is(err, store.ErrContention) {
		t.Fatalf("create over an existing record: err = %v, want ErrContention", err)
	}
	r.Title = "second"
	v2 := save(t, f.Handle, r, v1)
	if v2 == v1 {
		t.Fatalf("version did not move: %q", v2)
	}
	r.Title = "stale"
	if _, err := saveErr(f.Handle, r, v1); !errors.Is(err, store.ErrContention) {
		t.Fatalf("save at a stale version: err = %v, want ErrContention", err)
	}
	if _, err := saveErr(f.Handle, r, "not-a-version"); err == nil {
		t.Fatal("saved at a version never handed out")
	}
	if _, err := saveErr(f.Handle, review(t, "R2", store.StatusOpen, "b"), v2); !errors.Is(err, store.ErrContention) {
		t.Fatalf("update of an absent record: err = %v, want ErrContention", err)
	}
	got, v, err := f.Handle.LoadReview(ctx, "R1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "second" || v != v2 {
		t.Errorf("after refused saves: title %q version %q, want second %q", got.Title, v, v2)
	}
}

func testRecordNotFound(t *testing.T, f Fixture) {
	ctx := context.Background()
	for _, id := range []string{"R1", "R99", "X1", "", "R-1", "refs/x"} {
		if _, _, err := f.Handle.LoadReview(ctx, id); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("LoadReview(%q): err = %v, want ErrNotFound", id, err)
		}
	}
}

func testRecordRejectsInvalid(t *testing.T, f Fixture) {
	bad := review(t, "R1", "pending", "b")
	if _, err := saveErr(f.Handle, bad, ""); err == nil {
		t.Error("saved a record with an unknown status")
	}
	bad = review(t, "R1", store.StatusOpen, "b")
	bad.Patchsets[0].TipSHA = "HEAD"
	if _, err := saveErr(f.Handle, bad, ""); err == nil {
		t.Error("saved a record whose tip is not an object id")
	}
	bad = review(t, "R1", store.StatusLanded, "b")
	bad.LandedCommitSHA, bad.LandedBaseSHA = sha(t), "main"
	if _, err := saveErr(f.Handle, bad, ""); err == nil {
		t.Error("saved a record whose landed base is not an object id")
	}
	bad = review(t, "X1", store.StatusOpen, "b")
	if _, err := saveErr(f.Handle, bad, ""); err == nil {
		t.Error("saved a record with a malformed id")
	}
	if _, _, err := f.Handle.LoadReview(context.Background(), "R1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a refused save left a record: %v", err)
	}
}

// A record's people-written text that Postgres cannot store is refused on
// both sides (ops.ErrInvalidText): the title, the abandon reason, a
// reviewer entry.
func testRecordRefusesUnstorableText(t *testing.T, f Fixture) {
	for _, tc := range []struct {
		name string
		set  func(r *store.Review)
	}{
		{"title", func(r *store.Review) { r.Title = "a\x00b" }},
		{"title, invalid UTF-8", func(r *store.Review) { r.Title = "a\xffb" }},
		{"abandon reason", func(r *store.Review) {
			r.Status, r.AbandonedReason = store.StatusAbandoned, "gone\x00"
		}},
		{"reviewer", func(r *store.Review) { r.ReviewerULIDs = []string{"wren\x00"} }},
	} {
		r := review(t, "R1", store.StatusOpen, "feat")
		tc.set(r)
		if _, err := saveErr(f.Handle, r, ""); !errors.Is(err, ops.ErrInvalidText) {
			t.Errorf("%s: err = %v, want ErrInvalidText", tc.name, err)
		}
	}
	if _, _, err := f.Handle.LoadReview(context.Background(), "R1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a refused record was stored: %v", err)
	}
}

func testRecordListFilters(t *testing.T, f Fixture) {
	ctx := context.Background()
	recs := []*store.Review{
		review(t, "R1", store.StatusOpen, "one"),
		review(t, "R2", store.StatusLanded, "one"),
		review(t, "R3", store.StatusOpen, "two"),
		review(t, "R4", store.StatusAbandoned, "two"),
	}
	recs[2].AuthorULID = authorB
	recs[3].Repo = "other"
	landed := strings.Repeat("ab", 20)
	recs[1].LandedCommitSHA = landed
	versions := map[string]string{}
	for _, r := range recs {
		versions[r.ReviewID] = save(t, f.Handle, r, "")
	}
	for _, tc := range []struct {
		f    store.Filter
		want []string
	}{
		{store.Filter{}, []string{"R1", "R2", "R3", "R4"}},
		{store.Filter{Status: store.StatusOpen}, []string{"R1", "R3"}},
		{store.Filter{Branch: "one"}, []string{"R1", "R2"}},
		{store.Filter{Branch: "two", Status: store.StatusOpen}, []string{"R3"}},
		{store.Filter{AuthorULID: authorB}, []string{"R3"}},
		{store.Filter{Repo: "other"}, []string{"R4"}},
		{store.Filter{Branch: "three"}, nil},
		{store.Filter{Branches: []string{"one", "two"}}, []string{"R1", "R2", "R3", "R4"}},
		{store.Filter{Branches: []string{"two"}, Status: store.StatusOpen}, []string{"R3"}},
		{store.Filter{Branches: []string{"three"}}, nil},
		{store.Filter{LandedCommitSHA: landed}, []string{"R2"}},
		{store.Filter{LandedCommitSHA: landed, Status: store.StatusLanded}, []string{"R2"}},
		{store.Filter{LandedCommitSHA: landed, Branch: "two"}, nil},
		{store.Filter{LandedCommitSHA: strings.Repeat("cd", 20)}, nil},
	} {
		got, err := f.Handle.ListReviewRecords(ctx, tc.f)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, r := range got {
			ids = append(ids, r.Review.ReviewID)
			if r.Version != versions[r.Review.ReviewID] {
				t.Errorf("%+v: %s version %q, LoadReview's is %q", tc.f, r.Review.ReviewID, r.Version, versions[r.Review.ReviewID])
			}
		}
		if !slices.Equal(ids, tc.want) {
			t.Errorf("ListReviewRecords(%+v) = %v, want %v", tc.f, ids, tc.want)
		}
	}
}

func testRecordListOrder(t *testing.T, f Fixture) {
	ctx := context.Background()
	for _, id := range []string{"R2", "R10", "R1", "R21", "R3"} {
		save(t, f.Handle, review(t, id, store.StatusOpen, "b"), "")
	}
	want := []string{"R1", "R2", "R3", "R10", "R21"}
	recs, err := f.Handle.ListReviewRecords(ctx, store.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range recs {
		got = append(got, r.Review.ReviewID)
	}
	if !slices.Equal(got, want) {
		t.Errorf("ListReviewRecords order = %v, want %v (by number)", got, want)
	}
	ids, err := f.Handle.ListReviewIDs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids, want) {
		t.Errorf("ListReviewIDs = %v, want %v", ids, want)
	}
}

func testRecordDelete(t *testing.T, f Fixture) {
	ctx := context.Background()
	save(t, f.Handle, review(t, "R1", store.StatusOpen, "b"), "")
	save(t, f.Handle, review(t, "R2", store.StatusOpen, "b"), "")
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		if err := w.DeleteReview(ctx, "R1"); err != nil {
			return err
		}
		return w.DeleteReview(ctx, "R7") // absent: not an error
	})
	if _, _, err := f.Handle.LoadReview(ctx, "R1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("deleted record loads: %v", err)
	}
	ids, err := f.Handle.ListReviewIDs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids, []string{"R2"}) {
		t.Errorf("ListReviewIDs after delete = %v", ids)
	}
	// A re-created record starts over from a create.
	save(t, f.Handle, review(t, "R1", store.StatusOpen, "b"), "")
}

func testReviewVersions(t *testing.T, f Fixture) {
	ctx := context.Background()
	r1 := review(t, "R1", store.StatusOpen, "b")
	v1 := save(t, f.Handle, r1, "")
	v2 := save(t, f.Handle, review(t, "R2", store.StatusOpen, "b"), "")
	got, err := f.Handle.ReviewVersions(ctx, []string{"R1", "R2", "R3", "bogus"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["R1"] != v1 || got["R2"] != v2 {
		t.Fatalf("ReviewVersions = %v, want R1=%s R2=%s", got, v1, v2)
	}
	// An op on R1 is not a record write.
	appendOps(t, f.Handle, "R1", authorA, false, comment(t, newID(t), "hi"))
	r1.Title = "changed"
	v1b := save(t, f.Handle, r1, v1)
	got, err = f.Handle.ReviewVersions(ctx, []string{"R1", "R2"})
	if err != nil {
		t.Fatal(err)
	}
	if got["R1"] != v1b || got["R1"] == v1 {
		t.Errorf("R1 version after save = %q, want %q (was %q)", got["R1"], v1b, v1)
	}
	if got["R2"] != v2 {
		t.Errorf("R2 version moved on R1's save: %q, was %q", got["R2"], v2)
	}
}

func testRecordsVersion(t *testing.T, f Fixture) {
	ctx := context.Background()
	version := func() string {
		t.Helper()
		v, err := f.Handle.RecordsVersion(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	moved := func(what string, before string) string {
		t.Helper()
		after := version()
		if after == before {
			t.Errorf("RecordsVersion did not move on %s: %q", what, after)
		}
		return after
	}
	v := version()
	if again := version(); again != v {
		t.Fatalf("RecordsVersion moved on a read: %q then %q", v, again)
	}
	r1 := review(t, "R1", store.StatusOpen, "b")
	rv := save(t, f.Handle, r1, "")
	v = moved("a record create", v)
	r1.Title = "changed"
	save(t, f.Handle, r1, rv)
	v = moved("a record save", v)
	appendOps(t, f.Handle, "R1", authorA, false, comment(t, newID(t), "hi"))
	if got := version(); got != v {
		t.Errorf("RecordsVersion moved on an op append: %q, was %q", got, v)
	}
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		_, err := w.SaveBranchDescription(ctx, &store.BranchDescription{Branch: "b", Description: "why", UpdatedAt: "2026-10-20T10:00:00Z"}, "")
		return err
	})
	v = moved("a description save", v)
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		return w.DeleteBranchDescription(ctx, "b")
	})
	v = moved("a description delete", v)
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		return w.DeleteReview(ctx, "R1")
	})
	moved("a record delete", v)
}

// A scan reads every record, a bad one included: it hands the ones that
// load to its function and reports the others by kind, where a list fails
// closed on them.
func testRecordScan(t *testing.T, f Fixture) {
	ctx := context.Background()
	scan := func(r store.Reader) (store.RecordScan, map[string]string) {
		t.Helper()
		got := map[string]string{}
		s, err := r.ScanReviewRecords(ctx, func(rec store.Record) { got[rec.Review.ReviewID] = rec.Version })
		if err != nil {
			t.Fatal(err)
		}
		return s, got
	}
	if s, got := scan(f.Handle); s.Walked != 0 || len(s.Unloadable) != 0 || len(got) != 0 {
		t.Fatalf("empty repo scan = %+v, %v", s, got)
	}

	v1 := save(t, f.Handle, review(t, "R1", store.StatusOpen, "b"), "")
	bad := review(t, "R2", store.StatusOpen, "b")
	bad.Patchsets[0].BaseSHA = "--exec=true"
	body, err := json.Marshal(bad)
	if err != nil {
		t.Fatal(err)
	}
	f.PlantRecord(t, "R2", body)
	f.PlantRecord(t, "R3", []byte(`{"review_id":"R3","status":"open","patchsets":"none"}`))

	s, got := scan(f.Handle)
	if s.Walked != 3 || len(got) != 1 || got["R1"] != v1 {
		t.Errorf("scan walked %d and loaded %v; want 3 walked, R1 at %s", s.Walked, got, v1)
	}
	versions, err := f.Handle.ReviewVersions(ctx, []string{"R2", "R3"})
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, u := range s.Unloadable {
		kinds[u.ReviewID] = u.Kind
		if u.BlobSHA != versions[u.ReviewID] || u.Error == "" {
			t.Errorf("unloadable %s = %+v; want its version %s and an error", u.ReviewID, u, versions[u.ReviewID])
		}
	}
	if len(kinds) != 2 || kinds["R2"] != store.AuditKindValidation || kinds["R3"] != store.AuditKindDecode {
		t.Errorf("unloadable kinds = %v; want R2 validation, R3 decode", kinds)
	}
	// Every other read fails closed on them.
	if _, err := f.Handle.ListReviewRecords(ctx, store.Filter{}); err == nil {
		t.Error("ListReviewRecords listed past a record that does not load")
	}
	for _, id := range []string{"R2", "R3"} {
		if _, _, err := f.Handle.LoadReview(ctx, id); !errors.Is(err, store.ErrInvalidRecord) {
			t.Errorf("LoadReview(%s): err = %v, want ErrInvalidRecord", id, err)
		}
	}
	// A unit of work scans through its Writer.
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		if s, got := scan(w); s.Walked != 3 || len(got) != 1 {
			t.Errorf("scan through the Writer = %+v, %v", s, got)
		}
		return nil
	})
}

// NextReviewID is the number the next allocation hands out, and reading it
// hands out nothing.
func testNextReviewID(t *testing.T, f Fixture) {
	ctx := context.Background()
	next := func() int {
		t.Helper()
		n, err := f.Handle.NextReviewID(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := next(); n != 1 {
		t.Fatalf("NextReviewID on an empty repo = %d, want 1", n)
	}
	if n := next(); n != 1 {
		t.Fatalf("NextReviewID moved on a read: %d", n)
	}
	for range 2 {
		want := next()
		got, err := store.AllocateReviewID(ctx, f.Handle)
		if err != nil || got != want {
			t.Fatalf("AllocateReviewID = %d, %v; NextReviewID said %d", got, err, want)
		}
	}
	// A record saved past the counter: whatever each side's allocator does
	// with it, NextReviewID says the same.
	save(t, f.Handle, review(t, "R9", store.StatusOpen, "b"), "")
	want := next()
	if got, err := store.AllocateReviewID(ctx, f.Handle); err != nil || got != want {
		t.Errorf("after a record past the counter AllocateReviewID = %d, %v; NextReviewID said %d", got, err, want)
	}
}

// DeleteReviewOps removes a review's ops by every author, and nothing on
// another review.
func testOpsDeleted(t *testing.T, f Fixture) {
	ctx := context.Background()
	appendOps(t, f.Handle, "R1", authorA, false, comment(t, newID(t), "a"))
	appendOps(t, f.Handle, "R1", authorB, false, lgtm(t))
	appendOps(t, f.Handle, "R2", authorA, false, comment(t, newID(t), "b"))
	for _, id := range []string{"R1", "R1", "R404", "bogus"} {
		apply(t, f.Handle, func(ctx context.Context, w store.Writer) error { return w.DeleteReviewOps(ctx, id) })
	}
	if rows, err := f.Handle.ReviewOps(ctx, "R1"); err != nil || len(rows) != 0 {
		t.Errorf("R1 ops after the delete = %v, %v; want none", rows, err)
	}
	if rows, err := f.Handle.ReviewOps(ctx, "R2"); err != nil || len(rows) != 1 || len(rows[0].Ops) != 1 {
		t.Errorf("R2 ops after R1's delete = %v, %v; want A's comment", rows, err)
	}
	if v, err := f.Handle.OpVersions(ctx, []string{"R1"}); err != nil || len(v) != 0 {
		t.Errorf("R1 op versions after the delete = %v, %v; want none", v, err)
	}
}

// Ops.

func comment(t *testing.T, commentID, body string) json.RawMessage {
	t.Helper()
	return op(t, map[string]any{"op": "comment_created", "comment_id": commentID, "body": body})
}

func lgtm(t *testing.T) json.RawMessage {
	t.Helper()
	return op(t, map[string]any{"op": "lgtm_given", "patchset": 1})
}

// op is an op with a fresh op_id, unless fields name one.
func op(t *testing.T, fields map[string]any) json.RawMessage {
	t.Helper()
	m := map[string]any{"op_id": newID(t), "created_at": "2026-10-20T10:00:00Z"}
	for k, v := range fields {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func appendOps(t *testing.T, h *store.Handle, reviewID, author string, unique bool, bundle ...json.RawMessage) {
	t.Helper()
	if err := appendOpsErr(h, reviewID, author, unique, bundle...); err != nil {
		t.Fatalf("append to %s by %s: %v", reviewID, author, err)
	}
}

func appendOpsErr(h *store.Handle, reviewID, author string, unique bool, bundle ...json.RawMessage) error {
	ctx := context.Background()
	return store.Apply(ctx, h, func(w store.Writer) error {
		return w.AppendOps(ctx, store.OpBundle{
			ReviewID: reviewID, AuthorULID: author, Ops: bundle,
			At: time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC), Message: "test", Unique: unique,
		})
	})
}

// canon renders ops as normalized JSON (keys sorted, no spacing), so the
// two implementations compare equal: Postgres keeps neither key order nor
// spacing (jsonb), git keeps the bytes as written.
func canon(t *testing.T, ops []json.RawMessage) []string {
	t.Helper()
	out := make([]string, len(ops))
	for i, o := range ops {
		var v any
		if err := json.Unmarshal(o, &v); err != nil {
			t.Fatalf("op %d: %v", i, err)
		}
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = string(b)
	}
	return out
}

func canonRows(t *testing.T, rows []store.AuthorOps) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	var order []string
	for _, r := range rows {
		order = append(order, r.AuthorULID)
		out[r.AuthorULID] = canon(t, r.Ops)
	}
	if !sort.StringsAreSorted(order) {
		t.Errorf("authors out of order: %v", order)
	}
	if len(out) != len(rows) {
		t.Errorf("an author appears twice: %v", order)
	}
	return out
}

func testOpsPerAuthor(t *testing.T, f Fixture) {
	ctx := context.Background()
	a1, b1, a2, b2 := comment(t, newID(t), "a1"), comment(t, newID(t), "b1"), lgtm(t), comment(t, newID(t), "b2")
	// Interleaved appends: B first, so author order is not append order.
	appendOps(t, f.Handle, "R1", authorB, false, b1)
	appendOps(t, f.Handle, "R1", authorA, false, a1)
	appendOps(t, f.Handle, "R1", authorB, false, b2)
	appendOps(t, f.Handle, "R1", authorA, false, a2)
	appendOps(t, f.Handle, "R2", authorA, false, comment(t, newID(t), "elsewhere"))

	rows, err := f.Handle.ReviewOps(ctx, "R1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].AuthorULID != authorA || rows[1].AuthorULID != authorB {
		t.Fatalf("ReviewOps authors = %v, want [A B]", rows)
	}
	got := canonRows(t, rows)
	if want := canon(t, []json.RawMessage{a1, a2}); !slices.Equal(got[authorA], want) {
		t.Errorf("A's ops = %v, want %v", got[authorA], want)
	}
	if want := canon(t, []json.RawMessage{b1, b2}); !slices.Equal(got[authorB], want) {
		t.Errorf("B's ops = %v, want %v", got[authorB], want)
	}
	user, err := f.Handle.UserOps(ctx, "R1", authorB)
	if err != nil {
		t.Fatal(err)
	}
	if want := canon(t, []json.RawMessage{b1, b2}); !slices.Equal(canon(t, user), want) {
		t.Errorf("UserOps(R1, B) = %v, want %v", canon(t, user), want)
	}
	for _, tc := range []struct{ id, author string }{
		{"R3", authorA},           // no ops on the review
		{"R2", authorB},           // no ops by that author
		{"R1", "not-a-ulid"},      // no op log anyone can write
		{"bogus", authorA},        // no review id
		{"R01", authorA},          // no review has a zero-padded id
		{"R1", "01HV00000000000"}, // too short to be a ULID
	} {
		ops, err := f.Handle.UserOps(ctx, tc.id, tc.author)
		if err != nil || len(ops) != 0 {
			t.Errorf("UserOps(%s, %s) = %v, %v; want none", tc.id, tc.author, ops, err)
		}
	}
	if rows, err := f.Handle.ReviewOps(ctx, "R3"); err != nil || len(rows) != 0 {
		t.Errorf("ReviewOps(R3) = %v, %v; want none", rows, err)
	}
}

func testOpsBundleOrder(t *testing.T, f Fixture) {
	ctx := context.Background()
	// More than 100 ops: git names them op-001.json ... op-150.json, whose
	// ls-tree order is the bundle order; Postgres orders them by seq.
	var bundle []json.RawMessage
	for i := range 150 {
		bundle = append(bundle, comment(t, newID(t), fmt.Sprintf("op %d", i)))
	}
	appendOps(t, f.Handle, "R1", authorA, false, bundle...)
	tail := comment(t, newID(t), "next bundle")
	appendOps(t, f.Handle, "R1", authorA, false, tail)
	got, err := f.Handle.UserOps(ctx, "R1", authorA)
	if err != nil {
		t.Fatal(err)
	}
	if want := canon(t, append(slices.Clone(bundle), tail)); !slices.Equal(canon(t, got), want) {
		t.Errorf("ops out of bundle order:\n got %v\nwant %v", canon(t, got), want)
	}
}

func testOpsDuplicatesKept(t *testing.T, f Fixture) {
	ctx := context.Background()
	// A retried /submit bundle (Unique off) is appended again, op ids and
	// all; the folds see both copies, as they always have.
	bundle := []json.RawMessage{comment(t, newID(t), "once"), lgtm(t)}
	appendOps(t, f.Handle, "R1", authorA, false, bundle...)
	appendOps(t, f.Handle, "R1", authorA, false, bundle...)
	got, err := f.Handle.UserOps(ctx, "R1", authorA)
	if err != nil {
		t.Fatal(err)
	}
	want := canon(t, append(slices.Clone(bundle), bundle...))
	if !slices.Equal(canon(t, got), want) {
		t.Errorf("retried bundle: got %v, want %v", canon(t, got), want)
	}
}

func testOpsUnique(t *testing.T, f Fixture) {
	ctx := context.Background()
	first := comment(t, newID(t), "first")
	appendOps(t, f.Handle, "R1", authorA, true, first)
	// The same op again, alone or in a bundle: refused.
	if err := appendOpsErr(f.Handle, "R1", authorA, true, first); !errors.Is(err, ops.ErrOpIDCollision) {
		t.Errorf("repeat of an existing op id: err = %v, want ErrOpIDCollision", err)
	}
	if err := appendOpsErr(f.Handle, "R1", authorA, true, comment(t, newID(t), "new"), first); !errors.Is(err, ops.ErrOpIDCollision) {
		t.Errorf("bundle carrying an existing op id: err = %v, want ErrOpIDCollision", err)
	}
	dup := comment(t, newID(t), "twice")
	if err := appendOpsErr(f.Handle, "R1", authorA, true, dup, dup); !errors.Is(err, ops.ErrOpIDCollision) {
		t.Errorf("op id twice in one bundle: err = %v, want ErrOpIDCollision", err)
	}
	// Uniqueness is per author and per review.
	appendOps(t, f.Handle, "R1", authorB, true, first)
	appendOps(t, f.Handle, "R2", authorA, true, first)
	got, err := f.Handle.UserOps(ctx, "R1", authorA)
	if err != nil {
		t.Fatal(err)
	}
	if want := canon(t, []json.RawMessage{first}); !slices.Equal(canon(t, got), want) {
		t.Errorf("refused bundles left ops: %v", canon(t, got))
	}
}

func testOpsRefused(t *testing.T, f Fixture) {
	if err := appendOpsErr(f.Handle, "R1", authorA, false); err == nil {
		t.Error("appended an empty bundle")
	}
	if err := appendOpsErr(f.Handle, "R1", "not-a-ulid", false, lgtm(t)); err == nil {
		t.Error("appended ops for an author that is not a ULID")
	}
	if err := appendOpsErr(f.Handle, "bogus", authorA, false, lgtm(t)); err == nil {
		t.Error("appended ops to a malformed review id")
	}
}

// unstorable is text both implementations refuse (ops.ErrInvalidText):
// what Postgres cannot store, git refuses too, so the two sides take the
// same input. A NUL is \u0000 in JSON; a lone surrogate escape has no
// UTF-8 encoding; raw invalid bytes are not UTF-8.
var unstorable = []struct{ name, body string }{
	{"NUL", "a\x00b"},
	{"invalid UTF-8", "a\xffb"},
}

func testOpsRefuseUnstorableText(t *testing.T, f Fixture) {
	ctx := context.Background()
	good := comment(t, newID(t), "fine")
	for _, raw := range []json.RawMessage{
		comment(t, newID(t), "a\x00b"),
		json.RawMessage(`{"op":"comment_created","op_id":"` + newID(t) + `","body":"\udc00"}`),
		json.RawMessage("{\"op\":\"comment_created\",\"op_id\":\"" + newID(t) + "\",\"body\":\"a\xffb\"}"),
		op(t, map[string]any{"op": "comment_created", "comment_id": newID(t), "body": "ok", "anchor": map[string]any{"path": "x\x00"}}),
	} {
		// The bad op refuses its whole bundle, the good op beside it
		// included.
		if err := appendOpsErr(f.Handle, "R1", authorA, false, good, raw); !errors.Is(err, ops.ErrInvalidText) {
			t.Errorf("append %q: err = %v, want ErrInvalidText", raw, err)
		}
	}
	if got, err := f.Handle.UserOps(ctx, "R1", authorA); err != nil || len(got) != 0 {
		t.Errorf("refused bundles left ops: %v, %v", got, err)
	}
	// Text that only looks close is stored: an escaped backslash before
	// u0000, a paired surrogate escape, a replacement character.
	fine := json.RawMessage(`{"op":"comment_created","op_id":"` + newID(t) + `","body":"C:\\u0000 \ud83d\ude00 \ufffd"}`)
	appendOps(t, f.Handle, "R1", authorA, false, fine)
	got, err := f.Handle.UserOps(ctx, "R1", authorA)
	if err != nil || !slices.Equal(canon(t, got), canon(t, []json.RawMessage{fine})) {
		t.Errorf("ops = %v, %v; want the stored op alone", canon(t, got), err)
	}
}

func testOpsLGTMOnResetPatchset(t *testing.T, f Fixture) {
	ctx := context.Background()
	r := review(t, "R1", store.StatusOpen, "feat")
	ps := func(num int, kind string) store.Patchset {
		p := r.Patchsets[0]
		p.Num, p.Kind, p.TipSHA = num, kind, sha(t)
		return p
	}
	// Patchset 2 only rebased patchset 1; 3 force-pushed new code; 4
	// rebased 3.
	r.Patchsets = append(r.Patchsets, ps(2, store.PatchsetKindRebase), ps(3, store.PatchsetKindForcePush), ps(4, store.PatchsetKindRebase))
	save(t, f.Handle, r, "")
	lgtmOn := func(n int) json.RawMessage {
		return op(t, map[string]any{"op": "lgtm_given", "patchset": n})
	}
	// On patchsets no reset followed: appended on both sides.
	for _, n := range []int{3, 4} {
		appendOps(t, f.Handle, "R1", authorB, false, lgtmOn(n))
	}
	// On patchset 1 or 2, which patchset 3 replaced: refused, in the
	// transaction a push's reset also locks.
	for _, n := range []int{1, 2} {
		err := appendOpsErr(f.Handle, "R1", authorA, false, comment(t, newID(t), "with it"), lgtmOn(n))
		if !errors.Is(err, store.ErrLGTMOutdated) {
			t.Errorf("LGTM on patchset %d: err = %v, want ErrLGTMOutdated", n, err)
		}
	}
	got, err := f.Handle.UserOps(ctx, "R1", authorA)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("A's ops = %d, want 0", len(got))
	}
	// A review with no record has no patchsets to check.
	appendOps(t, f.Handle, "R2", authorA, false, lgtmOn(1))
	// An LGTM naming no patchset cannot skip the check: refused, on a
	// review with a record or without.
	for _, id := range []string{"R1", "R2"} {
		err := appendOpsErr(f.Handle, id, authorB, false, lgtmOn(0))
		if !errors.Is(err, ops.ErrInvalidLGTMOp) {
			t.Errorf("LGTM on patchset 0 of %s: err = %v, want ErrInvalidLGTMOp", id, err)
		}
	}
}

func testOpsKindFilter(t *testing.T, f Fixture) {
	ctx := context.Background()
	c1, l1, c2, l2 := comment(t, newID(t), "c1"), lgtm(t), comment(t, newID(t), "c2"), lgtm(t)
	appendOps(t, f.Handle, "R1", authorA, false, c1, l1)
	appendOps(t, f.Handle, "R1", authorB, false, c2)
	appendOps(t, f.Handle, "R2", authorB, false, l2)
	appendOps(t, f.Handle, "R3", authorA, false, comment(t, newID(t), "only a comment"))
	appendOps(t, f.Handle, "R9", authorA, false, lgtm(t)) // not asked for

	all, err := f.Handle.ReviewsOps(ctx, []string{"R1", "R2", "R3", "R4"}, store.OpFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Errorf("ReviewsOps(all kinds) reviews = %v, want R1 R2 R3 (R4 has no ops, R9 was not asked)", keys(all))
	}
	r1 := canonRows(t, all["R1"])
	if !slices.Equal(r1[authorA], canon(t, []json.RawMessage{c1, l1})) || !slices.Equal(r1[authorB], canon(t, []json.RawMessage{c2})) {
		t.Errorf("ReviewsOps R1 = %v", r1)
	}

	// Kept: only the asked kinds. An author or a review left with no ops of
	// those kinds is left out.
	lgtms, err := f.Handle.ReviewsOps(ctx, []string{"R1", "R2", "R3", "R4"}, store.OpFilter{Kinds: []string{"lgtm_given", "lgtm_withdrawn"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(lgtms); !slices.Equal(got, []string{"R1", "R2"}) {
		t.Errorf("ReviewsOps(lgtm) reviews = %v, want [R1 R2]", got)
	}
	r1 = canonRows(t, lgtms["R1"])
	if len(r1) != 1 || !slices.Equal(r1[authorA], canon(t, []json.RawMessage{l1})) {
		t.Errorf("ReviewsOps(lgtm) R1 = %v, want A's LGTM alone", r1)
	}
	r2 := canonRows(t, lgtms["R2"])
	if len(r2) != 1 || !slices.Equal(r2[authorB], canon(t, []json.RawMessage{l2})) {
		t.Errorf("ReviewsOps(lgtm) R2 = %v", r2)
	}
	none, err := f.Handle.ReviewsOps(ctx, nil, store.OpFilter{})
	if err != nil || len(none) != 0 {
		t.Errorf("ReviewsOps(no reviews) = %v, %v", none, err)
	}
}

// A read without bodies drops each op's "body" and keeps every other
// field, kind filter or not.
func testOpsWithoutBodies(t *testing.T, f Fixture) {
	ctx := context.Background()
	id := newID(t)
	c1, l1 := comment(t, id, "a long comment"), lgtm(t)
	appendOps(t, f.Handle, "R1", authorA, false, c1, l1)
	strip := func(o json.RawMessage) json.RawMessage {
		var m map[string]any
		if err := json.Unmarshal(o, &m); err != nil {
			t.Fatal(err)
		}
		delete(m, "body")
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, kinds := range [][]string{nil, {"comment_created", "lgtm_given"}} {
		got, err := f.Handle.ReviewsOps(ctx, []string{"R1"}, store.OpFilter{Kinds: kinds, NoBodies: true})
		if err != nil {
			t.Fatal(err)
		}
		r1 := canonRows(t, got["R1"])
		if want := canon(t, []json.RawMessage{strip(c1), l1}); len(r1) != 1 || !slices.Equal(r1[authorA], want) {
			t.Errorf("ReviewsOps(kinds %v, no bodies) R1 = %v, want %v", kinds, r1, want)
		}
	}
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func testOpVersions(t *testing.T, f Fixture) {
	ctx := context.Background()
	appendOps(t, f.Handle, "R1", authorA, false, lgtm(t))
	appendOps(t, f.Handle, "R2", authorA, false, lgtm(t))
	before, err := f.Handle.OpVersions(ctx, []string{"R1", "R2", "R3"})
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(before); !slices.Equal(got, []string{"R1", "R2"}) {
		t.Fatalf("OpVersions reviews = %v, want [R1 R2] (R3 has no ops)", got)
	}
	// A record save moves no op version.
	save(t, f.Handle, review(t, "R1", store.StatusOpen, "b"), "")
	same, err := f.Handle.OpVersions(ctx, []string{"R1", "R2"})
	if err != nil {
		t.Fatal(err)
	}
	if same["R1"] != before["R1"] || same["R2"] != before["R2"] {
		t.Errorf("a record save moved op versions: %v -> %v", before, same)
	}
	// Another author's op on R1 moves R1's alone.
	appendOps(t, f.Handle, "R1", authorB, false, comment(t, newID(t), "x"))
	after, err := f.Handle.OpVersions(ctx, []string{"R1", "R2"})
	if err != nil {
		t.Fatal(err)
	}
	if after["R1"] == before["R1"] {
		t.Errorf("R1's op version did not move on an append: %q", after["R1"])
	}
	if after["R2"] != before["R2"] {
		t.Errorf("R2's op version moved on R1's append: %q -> %q", before["R2"], after["R2"])
	}
	// A refused bundle moves nothing.
	if err := appendOpsErr(f.Handle, "R2", authorA, false); err == nil {
		t.Fatal("empty bundle appended")
	}
	again, err := f.Handle.OpVersions(ctx, []string{"R2"})
	if err != nil {
		t.Fatal(err)
	}
	if again["R2"] != before["R2"] {
		t.Errorf("a refused bundle moved R2's op version")
	}
}

// ReviewsActivity dates a review by its newest op of any kind, read in
// the one form the server stamps, and names who commented or approved.
func testReviewsActivity(t *testing.T, f Fixture) {
	ctx := context.Background()
	const authorC = "01HV0000000000000000000CCC"
	at := func(fields map[string]any, when string) json.RawMessage {
		fields["created_at"] = when
		return op(t, fields)
	}
	root := newID(t)
	appendOps(t, f.Handle, "R1", authorA, false,
		at(map[string]any{"op": "comment_created", "comment_id": root, "body": "a"}, "2026-10-20T10:00:00Z"))
	appendOps(t, f.Handle, "R1", authorB, false,
		at(map[string]any{"op": "lgtm_given", "patchset": 1}, "2026-10-20T11:00:00Z"))
	// C only resolves: the newest op, but C did not comment or approve.
	// Its later op in another spelling is no time at all.
	appendOps(t, f.Handle, "R1", authorC, false,
		at(map[string]any{"op": "thread_resolved", "thread_id": root}, "2026-10-20T12:00:00Z"),
		at(map[string]any{"op": "thread_unresolved", "thread_id": root}, "2026-10-20T13:00:00.5Z"),
		at(map[string]any{"op": "thread_resolved", "thread_id": root}, "2026-10-20T15:00:00+01:00"))
	// R2: a reply alone makes its author a participant.
	appendOps(t, f.Handle, "R2", authorB, false,
		at(map[string]any{"op": "comment_created", "comment_id": newID(t), "parent_id": root, "body": "re"}, "2026-10-20T09:00:00Z"))
	// R4: ops, none of them dated or by a participant.
	appendOps(t, f.Handle, "R4", authorA, false,
		at(map[string]any{"op": "request_re_review", "addressee": authorB}, "yesterday"))

	got, err := f.Handle.ReviewsActivity(ctx, []string{"R1", "R2", "R3", "R4"})
	if err != nil {
		t.Fatal(err)
	}
	if ids := keys(got); !slices.Equal(ids, []string{"R1", "R2", "R4"}) {
		t.Fatalf("ReviewsActivity reviews = %v, want [R1 R2 R4] (R3 has no ops)", ids)
	}
	want := map[string]store.OpActivity{
		"R1": {LastAt: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC), Participants: []string{authorA, authorB}},
		"R2": {LastAt: time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC), Participants: []string{authorB}},
		"R4": {},
	}
	for id, w := range want {
		g := got[id]
		if !g.LastAt.Equal(w.LastAt) || !slices.Equal(g.Participants, w.Participants) {
			t.Errorf("ReviewsActivity %s = %+v, want %+v", id, g, w)
		}
	}

	// An op stamped earlier than the newest does not move it back; a
	// later one moves it on.
	appendOps(t, f.Handle, "R1", authorA, false,
		at(map[string]any{"op": "comment_edited", "comment_id": root, "body": "b"}, "2026-10-20T08:00:00Z"))
	again, err := f.Handle.ReviewsActivity(ctx, []string{"R1"})
	if err != nil {
		t.Fatal(err)
	}
	if !again["R1"].LastAt.Equal(want["R1"].LastAt) {
		t.Errorf("an older op moved R1's activity to %v", again["R1"].LastAt)
	}
	appendOps(t, f.Handle, "R1", authorC, false,
		at(map[string]any{"op": "lgtm_given", "patchset": 1}, "2026-10-21T00:00:00Z"))
	later, err := f.Handle.ReviewsActivity(ctx, []string{"R1"})
	if err != nil {
		t.Fatal(err)
	}
	if w := time.Date(2026, 10, 21, 0, 0, 0, 0, time.UTC); !later["R1"].LastAt.Equal(w) ||
		!slices.Equal(later["R1"].Participants, []string{authorA, authorB, authorC}) {
		t.Errorf("after C's LGTM, R1 = %+v, want %v with A, B and C", later["R1"], w)
	}
	if none, err := f.Handle.ReviewsActivity(ctx, nil); err != nil || len(none) != 0 {
		t.Errorf("ReviewsActivity(nil) = %v, %v; want nothing", none, err)
	}
}

func testCommentReview(t *testing.T, f Fixture) {
	ctx := context.Background()
	c1, c3 := newID(t), newID(t)
	appendOps(t, f.Handle, "R1", authorA, false, comment(t, c1, "on R1"))
	appendOps(t, f.Handle, "R3", authorB, false, lgtm(t), comment(t, c3, "on R3"))
	// A resolve names the thread by thread_id on another review; it is not
	// the comment's home.
	stray := newID(t)
	appendOps(t, f.Handle, "R2", authorA, false, op(t, map[string]any{"op": "thread_resolved", "thread_id": stray}))
	// A deleted comment still names its review.
	appendOps(t, f.Handle, "R1", authorA, false, op(t, map[string]any{"op": "comment_deleted", "comment_id": c1}))

	for id, want := range map[string]string{c1: "R1", c3: "R3"} {
		got, err := f.Handle.CommentReview(ctx, id)
		if err != nil || got != want {
			t.Errorf("CommentReview(%s) = %q, %v; want %s", id, got, err, want)
		}
	}
	for _, id := range []string{stray, newID(t), ""} {
		if got, err := f.Handle.CommentReview(ctx, id); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("CommentReview(%q) = %q, %v; want ErrNotFound", id, got, err)
		}
	}
}

// Descriptions, counters, journals, CI requests.

func testDescriptions(t *testing.T, f Fixture) {
	ctx := context.Background()
	if _, _, err := f.Handle.LoadBranchDescription(ctx, "feat"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("absent description: err = %v, want ErrNotFound", err)
	}
	d := &store.BranchDescription{Branch: "feat", Description: "why", UpdatedAt: "2026-10-20T10:00:00Z", UpdatedBy: authorA}
	var v1 string
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		var err error
		v1, err = w.SaveBranchDescription(ctx, d, "")
		return err
	})
	got, gv, err := f.Handle.LoadBranchDescription(ctx, "feat")
	if err != nil {
		t.Fatal(err)
	}
	if *got != *d || gv != v1 {
		t.Errorf("load = %+v %q, want %+v %q", got, gv, d, v1)
	}
	saveDesc := func(d *store.BranchDescription, old string) (string, error) {
		var v string
		err := store.Apply(ctx, f.Handle, func(w store.Writer) error {
			var err error
			v, err = w.SaveBranchDescription(ctx, d, old)
			return err
		})
		return v, err
	}
	if _, err := saveDesc(d, ""); !errors.Is(err, store.ErrContention) {
		t.Errorf("create over an existing description: err = %v, want ErrContention", err)
	}
	d2 := &store.BranchDescription{Branch: "feat", Description: "why, again", UpdatedAt: "2026-10-20T11:00:00Z"}
	v2, err := saveDesc(d2, v1)
	if err != nil {
		t.Fatal(err)
	}
	if v2 == v1 {
		t.Error("description version did not move")
	}
	if _, err := saveDesc(d, v1); !errors.Is(err, store.ErrContention) {
		t.Errorf("save at a stale version: err = %v, want ErrContention", err)
	}
	if _, err := saveDesc(&store.BranchDescription{Branch: "feat", UpdatedAt: "2026-10-20T11:00:00Z"}, v2); err == nil {
		t.Error("saved an empty description")
	}
	if _, _, err := f.Handle.LoadBranchDescription(ctx, "bad..branch"); err == nil {
		t.Error("loaded a description for an invalid branch name")
	}
	got, _, err = f.Handle.LoadBranchDescription(ctx, "feat")
	if err != nil {
		t.Fatal(err)
	}
	if *got != *d2 {
		t.Errorf("after refused saves: %+v, want %+v", got, d2)
	}
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		if err := w.DeleteBranchDescription(ctx, "feat"); err != nil {
			return err
		}
		return w.DeleteBranchDescription(ctx, "never-set")
	})
	if _, _, err := f.Handle.LoadBranchDescription(ctx, "feat"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("deleted description loads: %v", err)
	}
}

func testDescriptionsRefuseUnstorableText(t *testing.T, f Fixture) {
	ctx := context.Background()
	for _, tc := range unstorable {
		err := store.Apply(ctx, f.Handle, func(w store.Writer) error {
			_, err := w.SaveBranchDescription(ctx, &store.BranchDescription{
				Branch: "feat", Description: tc.body, UpdatedAt: "2026-10-20T10:00:00Z",
			}, "")
			return err
		})
		if !errors.Is(err, ops.ErrInvalidText) {
			t.Errorf("%s: err = %v, want ErrInvalidText", tc.name, err)
		}
	}
	if _, _, err := f.Handle.LoadBranchDescription(ctx, "feat"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a refused description was stored: %v", err)
	}
}

func testDescriptionsListed(t *testing.T, f Fixture) {
	ctx := context.Background()
	all, err := f.Handle.BranchDescriptions(ctx)
	if err != nil || len(all) != 0 {
		t.Fatalf("BranchDescriptions of an empty repo = %v, %v", all, err)
	}
	feat := &store.BranchDescription{Branch: "feat", Description: "why", UpdatedAt: "2026-10-20T10:00:00Z", UpdatedBy: authorA}
	nested := &store.BranchDescription{Branch: "team/fix", Description: "how", UpdatedAt: "2026-10-20T11:00:00Z"}
	gone := &store.BranchDescription{Branch: "gone", Description: "soon", UpdatedAt: "2026-10-20T12:00:00Z"}
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		for _, d := range []*store.BranchDescription{feat, nested, gone} {
			if _, err := w.SaveBranchDescription(ctx, d, ""); err != nil {
				return err
			}
		}
		// The read inside the unit sees the unit's own writes.
		in, err := w.BranchDescriptions(ctx)
		if err != nil {
			return err
		}
		if len(in) != 3 {
			t.Errorf("BranchDescriptions inside the unit = %d descriptions, want 3", len(in))
		}
		return w.DeleteBranchDescription(ctx, "gone")
	})
	all, err = f.Handle.BranchDescriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || all["feat"] == nil || *all["feat"] != *feat || all["team/fix"] == nil || *all["team/fix"] != *nested {
		t.Errorf("BranchDescriptions = %v, want feat and team/fix as saved", all)
	}
	// Each matches what LoadBranchDescription reads.
	for branch, d := range all {
		one, _, err := f.Handle.LoadBranchDescription(ctx, branch)
		if err != nil || *one != *d {
			t.Errorf("LoadBranchDescription(%s) = %+v, %v; listed %+v", branch, one, err, d)
		}
	}
}

// testDescriptionsSet covers the store's description functions over the
// backend: the trim, the clear, the cap and the create form's if-unset.
func testDescriptionsSet(t *testing.T, f Fixture) {
	ctx := context.Background()
	load := func(branch string) *store.BranchDescription {
		t.Helper()
		d, _, err := f.Handle.LoadBranchDescription(ctx, branch)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if err := store.SetBranchDescription(ctx, f.Handle, "feat", "  padded \n", authorA); err != nil {
		t.Fatal(err)
	}
	d := load("feat")
	if d == nil || d.Description != "padded" || d.UpdatedBy != authorA || d.UpdatedAt == "" {
		t.Fatalf("after set: %+v", d)
	}
	if _, err := time.Parse(time.RFC3339, d.UpdatedAt); err != nil {
		t.Errorf("updated_at %q: %v", d.UpdatedAt, err)
	}
	// If unset: a stack that has one keeps it; one that has none gets it.
	if err := store.SetBranchDescriptionIfUnset(ctx, f.Handle, "feat", "other", authorB); err != nil {
		t.Fatal(err)
	}
	if d := load("feat"); d == nil || d.Description != "padded" {
		t.Errorf("if-unset replaced a description: %+v", d)
	}
	if err := store.SetBranchDescriptionIfUnset(ctx, f.Handle, "fresh", "first", authorB); err != nil {
		t.Fatal(err)
	}
	if d := load("fresh"); d == nil || d.Description != "first" || d.UpdatedBy != authorB {
		t.Errorf("if-unset on a stack with none: %+v", d)
	}
	// Whitespace clears; clearing what is gone is no error.
	for range 2 {
		if err := store.SetBranchDescription(ctx, f.Handle, "feat", " \t\n", ""); err != nil {
			t.Fatal(err)
		}
	}
	if d := load("feat"); d != nil {
		t.Errorf("whitespace did not clear: %+v", d)
	}
	if err := store.SetBranchDescription(ctx, f.Handle, "feat", strings.Repeat("a", store.MaxDescriptionBytes+1), ""); !errors.Is(err, store.ErrDescriptionTooLong) {
		t.Errorf("over the cap: err = %v, want ErrDescriptionTooLong", err)
	}
	if err := store.DeleteBranchDescription(ctx, f.Handle, "fresh"); err != nil {
		t.Fatal(err)
	}
	if d := load("fresh"); d != nil {
		t.Errorf("deleted description loads: %+v", d)
	}
}

func testCounters(t *testing.T, f Fixture) {
	ctx := context.Background()
	for want := 1; want <= 3; want++ {
		n, err := store.AllocateReviewID(ctx, f.Handle)
		if err != nil || n != want {
			t.Fatalf("AllocateReviewID = %d, %v; want %d", n, err, want)
		}
	}
	// The push counter is its own.
	for want := 1; want <= 2; want++ {
		n, err := store.AllocatePushID(ctx, f.Handle)
		if err != nil || n != want {
			t.Fatalf("AllocatePushID = %d, %v; want %d", n, err, want)
		}
	}
	// Two in one unit of work are consecutive.
	var a, b int
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		var err error
		if a, err = w.AllocateReviewID(ctx); err != nil {
			return err
		}
		b, err = w.AllocateReviewID(ctx)
		return err
	})
	if a != 4 || b != 5 {
		t.Errorf("allocations in one unit = %d, %d; want 4, 5", a, b)
	}
}

func testCountersContention(t *testing.T, f Fixture) {
	ctx := context.Background()
	const workers, each = 8, 5
	var (
		mu     sync.Mutex
		got    []int
		failed []error
		wg     sync.WaitGroup
	)
	for range workers {
		h := f.Open(t)
		wg.Go(func() {
			for range each {
				n, err := store.AllocateReviewID(ctx, h)
				mu.Lock()
				if err != nil {
					failed = append(failed, err)
				} else {
					got = append(got, n)
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	for _, err := range failed {
		// Writers wait for the repo's row and never lose.
		t.Errorf("allocation failed: %v", err)
	}
	sort.Ints(got)
	for i := 1; i < len(got); i++ {
		if got[i] == got[i-1] {
			t.Fatalf("number %d handed out twice", got[i])
		}
	}
	if len(got) > 0 && (got[0] < 1 || got[len(got)-1] > workers*each) {
		t.Errorf("numbers outside 1..%d: %v", workers*each, got)
	}
	if len(got) != workers*each {
		t.Errorf("%d of %d allocations succeeded", len(got), workers*each)
	}
	// Monotonic: the next one is past every number handed out.
	n, err := store.AllocateReviewID(ctx, f.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > 0 && n <= got[len(got)-1] {
		t.Errorf("next allocation %d is not past %d", n, got[len(got)-1])
	}
}

func testLandJournals(t *testing.T, f Fixture) {
	ctx := context.Background()
	ids, err := f.Handle.LandJournals(ctx)
	if err != nil || len(ids) != 0 {
		t.Fatalf("LandJournals on a fresh repo = %v, %v", ids, err)
	}
	j1, j2 := newID(t), newID(t)
	body := []byte(`{"land_id":"` + j1 + `","reviews":["R1","R2"]}`)
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		if err := w.WriteLandJournal(ctx, j2, []byte(`{"land_id":"`+j2+`"}`)); err != nil {
			return err
		}
		return w.WriteLandJournal(ctx, j1, body)
	})
	ids, err = f.Handle.LandJournals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids, []string{j1, j2}) {
		t.Errorf("LandJournals = %v, want [%s %s] (land journals only, in id order)", ids, j1, j2)
	}
	got, err := f.Handle.LandJournal(ctx, j1)
	if err != nil {
		t.Fatal(err)
	}
	if !equalJSONBytes(t, got, body) {
		t.Errorf("LandJournal = %s, want %s", got, body)
	}
	err = store.Apply(ctx, f.Handle, func(w store.Writer) error {
		return w.WriteLandJournal(ctx, j1, body)
	})
	if err == nil {
		t.Error("wrote a land journal over an existing one")
	}
	if _, err := f.Handle.LandJournal(ctx, newID(t)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("read an absent land journal: err = %v, want ErrNotFound", err)
	}
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		if err := w.DeleteLandJournal(ctx, j1); err != nil {
			return err
		}
		return w.DeleteLandJournal(ctx, j1) // already gone: not an error
	})
	ids, err = f.Handle.LandJournals(ctx)
	if err != nil || !slices.Equal(ids, []string{j2}) {
		t.Errorf("LandJournals after delete = %v, %v; want [%s]", ids, err, j2)
	}
}

func testCIRequests(t *testing.T, f Fixture) {
	ctx := context.Background()
	tip1, tip2, tip3 := f.Commit(t), f.Commit(t), f.Commit(t)
	set := func(id, tip, prev string) error {
		return store.Apply(ctx, f.Handle, func(w store.Writer) error { return w.SetCIRequest(ctx, id, tip, prev) })
	}
	drop := func(id, tip string) error {
		return store.Apply(ctx, f.Handle, func(w store.Writer) error { return w.DropCIRequest(ctx, id, tip) })
	}
	if tip, err := f.Handle.CIRequest(ctx, "R1"); err != nil || tip != "" {
		t.Fatalf("CIRequest before any = %q, %v", tip, err)
	}
	if err := set("R1", tip1, ""); err != nil {
		t.Fatal(err)
	}
	if err := set("R2", tip3, ""); err != nil {
		t.Fatal(err)
	}
	// prevTip is a compare and swap.
	if err := set("R1", tip2, ""); !errors.Is(err, store.ErrContention) {
		t.Errorf("create over an existing request: err = %v, want ErrContention", err)
	}
	if err := set("R1", tip2, tip3); !errors.Is(err, store.ErrContention) {
		t.Errorf("move from the wrong tip: err = %v, want ErrContention", err)
	}
	if err := set("R1", tip2, tip1); err != nil {
		t.Fatal(err)
	}
	if tip, err := f.Handle.CIRequest(ctx, "R1"); err != nil || tip != tip2 {
		t.Errorf("CIRequest(R1) = %q, %v; want %s", tip, err, tip2)
	}
	all, err := f.Handle.CIRequests(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || all["R1"] != tip2 || all["R2"] != tip3 {
		t.Errorf("CIRequests = %v", all)
	}
	// DropCIRequest is a compare and delete by tip: a request for a newer
	// tip stays.
	if err := drop("R1", tip1); !errors.Is(err, store.ErrContention) {
		t.Errorf("drop R1's request by an older tip: err = %v, want ErrContention", err)
	}
	if tip, _ := f.Handle.CIRequest(ctx, "R1"); tip != tip2 {
		t.Errorf("a refused drop changed R1's request to %q", tip)
	}
	if err := drop("R1", tip2); err != nil {
		t.Fatal(err)
	}
	if tip, err := f.Handle.CIRequest(ctx, "R1"); err != nil || tip != "" {
		t.Errorf("CIRequest(R1) after drop = %q, %v", tip, err)
	}
	if err := drop("R1", tip2); !errors.Is(err, store.ErrContention) {
		t.Errorf("drop a request that is gone: err = %v, want ErrContention", err)
	}
	if _, err := f.Handle.CIRequest(ctx, "bogus"); err == nil {
		t.Error("read a CI request for a malformed review id")
	}
}

// Units of work.

func testApplyGroups(t *testing.T, f Fixture) {
	ctx := context.Background()
	// One unit: allocate, create, read back inside the unit, update, and
	// write the review's description and first op.
	var id string
	apply(t, f.Handle, func(ctx context.Context, w store.Writer) error {
		n, err := w.AllocateReviewID(ctx)
		if err != nil {
			return err
		}
		id = fmt.Sprintf("R%d", n)
		r := review(t, id, store.StatusOpen, "feat")
		v, err := w.SaveReview(ctx, r, "")
		if err != nil {
			return err
		}
		got, gv, err := w.LoadReview(ctx, id)
		if err != nil {
			return fmt.Errorf("the unit's own write is not visible to it: %w", err)
		}
		if gv != v {
			return fmt.Errorf("version inside the unit = %q, save returned %q", gv, v)
		}
		got.Title = "edited in the unit"
		if _, err := w.SaveReview(ctx, got, v); err != nil {
			return err
		}
		if _, err := w.SaveBranchDescription(ctx, &store.BranchDescription{
			Branch: "feat", Description: "d", UpdatedAt: "2026-10-20T10:00:00Z",
		}, ""); err != nil {
			return err
		}
		return w.AppendOps(ctx, store.OpBundle{ReviewID: id, AuthorULID: authorA, Ops: []json.RawMessage{lgtm(t)}, At: time.Now()})
	})
	got, _, err := f.Handle.LoadReview(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "edited in the unit" {
		t.Errorf("title = %q", got.Title)
	}
	if _, _, err := f.Handle.LoadBranchDescription(ctx, "feat"); err != nil {
		t.Errorf("description: %v", err)
	}
	if ops, err := f.Handle.UserOps(ctx, id, authorA); err != nil || len(ops) != 1 {
		t.Errorf("ops: %v, %v", ops, err)
	}
}

func testApplyFailing(t *testing.T, f Fixture) {
	ctx := context.Background()
	boom := errors.New("boom")
	err := store.Apply(ctx, f.Handle, func(w store.Writer) error {
		if _, err := w.SaveReview(ctx, review(t, "R1", store.StatusOpen, "b"), ""); err != nil {
			return err
		}
		if err := w.AppendOps(ctx, store.OpBundle{ReviewID: "R1", AuthorULID: authorA, Ops: []json.RawMessage{lgtm(t)}, At: time.Now()}); err != nil {
			return err
		}
		if _, err := w.AllocateReviewID(ctx); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Apply = %v, want the unit's error", err)
	}
	_, _, loadErr := f.Handle.LoadReview(ctx, "R1")
	ops, opsErr := f.Handle.UserOps(ctx, "R1", authorA)
	if opsErr != nil {
		t.Fatal(opsErr)
	}
	next, allocErr := store.AllocateReviewID(ctx, f.Handle)
	if allocErr != nil {
		t.Fatal(allocErr)
	}
	// The unit is one transaction, so its failure rolls back the record,
	// the op and the allocation.
	if !errors.Is(loadErr, store.ErrNotFound) {
		t.Errorf("record survived a failed unit: %v", loadErr)
	}
	if len(ops) != 0 {
		t.Errorf("ops survived a failed unit: %d", len(ops))
	}
	if next != 1 {
		t.Errorf("allocation survived a failed unit: next is %d, want 1", next)
	}
}

// testApplyRefusesHandle pins the rule that a unit of work reads through
// its Writer: while Apply runs, reads through the handle and a nested Apply
// fail with ErrInsideApply, on both sides, and the handle serves again once
// the unit returns, whether it succeeded, failed or panicked.
func testApplyRefusesHandle(t *testing.T, f Fixture) {
	ctx := context.Background()
	h := f.Handle
	save(t, h, review(t, "R1", store.StatusOpen, "b"), "")
	inside := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, store.ErrInsideApply) {
			t.Errorf("%s through the handle inside Apply: err = %v, want ErrInsideApply", name, err)
		}
	}
	boom := errors.New("boom")
	err := store.Apply(ctx, h, func(w store.Writer) error {
		_, _, err := h.LoadReview(ctx, "R1")
		inside("LoadReview", err)
		_, err = h.ListReviewRecords(ctx, store.Filter{})
		inside("ListReviewRecords", err)
		_, err = h.UserOps(ctx, "R1", authorA)
		inside("UserOps", err)
		_, err = h.CIRequests(ctx)
		inside("CIRequests", err)
		_, err = h.BranchDescriptions(ctx)
		inside("BranchDescriptions", err)
		inside("nested Apply", store.Apply(ctx, h, func(store.Writer) error { return nil }))
		_, err = store.AllocateReviewID(ctx, h)
		inside("AllocateReviewID", err)
		// The Writer still reads.
		if _, _, err := w.LoadReview(ctx, "R1"); err != nil {
			t.Errorf("the Writer's read inside Apply: %v", err)
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Apply = %v, want the unit's error", err)
	}
	if _, _, err := h.LoadReview(ctx, "R1"); err != nil {
		t.Errorf("read through the handle after a failed unit: %v", err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the unit's panic did not reach Apply's caller")
			}
		}()
		_ = store.Apply(ctx, h, func(store.Writer) error { panic("unit panics") })
	}()
	if _, _, err := h.LoadReview(ctx, "R1"); err != nil {
		t.Errorf("read through the handle after a panicking unit: %v", err)
	}
	apply(t, h, func(context.Context, store.Writer) error { return nil })
}

func testClosedHandle(t *testing.T, f Fixture) {
	ctx := context.Background()
	h := f.Handle
	save(t, h, review(t, "R1", store.StatusOpen, "b"), "")
	h.Close()
	h.Close() // twice is fine
	closed := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, store.ErrHandleClosed) {
			t.Errorf("%s on a closed handle: err = %v, want ErrHandleClosed", name, err)
		}
	}
	closed("Apply", store.Apply(ctx, h, func(store.Writer) error { return nil }))
	_, _, err := h.LoadReview(ctx, "R1")
	closed("LoadReview", err)
	_, err = h.ListReviewRecords(ctx, store.Filter{})
	closed("ListReviewRecords", err)
	_, err = h.ListReviewIDs(ctx)
	closed("ListReviewIDs", err)
	_, err = h.ReviewVersions(ctx, []string{"R1"})
	closed("ReviewVersions", err)
	_, err = h.RecordsVersion(ctx)
	closed("RecordsVersion", err)
	_, err = h.ReviewOps(ctx, "R1")
	closed("ReviewOps", err)
	_, err = h.UserOps(ctx, "R1", authorA)
	closed("UserOps", err)
	_, err = h.ReviewsOps(ctx, []string{"R1"}, store.OpFilter{})
	closed("ReviewsOps", err)
	_, err = h.OpVersions(ctx, []string{"R1"})
	closed("OpVersions", err)
	_, err = h.CommentReview(ctx, authorA)
	closed("CommentReview", err)
	_, _, err = h.LoadBranchDescription(ctx, "b")
	closed("LoadBranchDescription", err)
	_, err = h.BranchDescriptions(ctx)
	closed("BranchDescriptions", err)
	_, err = h.LandJournals(ctx)
	closed("LandJournals", err)
	_, err = h.LandJournal(ctx, "x")
	closed("LandJournal", err)
	_, err = h.CIRequest(ctx, "R1")
	closed("CIRequest", err)
	_, err = h.CIRequests(ctx)
	closed("CIRequests", err)
	_, err = store.AllocateReviewID(ctx, h)
	closed("AllocateReviewID", err)
}

func equalJSON(t *testing.T, a, b any) bool {
	t.Helper()
	ja, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	jb, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return string(ja) == string(jb)
}

func equalJSONBytes(t *testing.T, a, b []byte) bool {
	t.Helper()
	return slices.Equal(canon(t, []json.RawMessage{a}), canon(t, []json.RawMessage{b}))
}
