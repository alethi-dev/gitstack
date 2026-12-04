package server

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
)

// TestRepoRecentlyLanded caps the card, names the lander (automerge by its
// handle, a legacy review by nobody), and counts today's lands in UTC.
func TestRepoRecentlyLanded(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)
	var es []landedEntry
	for i, at := range []string{
		"2026-09-26T11:00:00Z", "2026-09-26T10:00:00Z", "2026-09-26T00:10:00Z",
		"2026-09-25T23:50:00Z", "2026-09-25T10:00:00Z", "2026-09-24T10:00:00Z",
	} {
		es = append(es, landed("R"+string(rune('9'-i)), "a", 6-i, at, ""))
	}
	es[0].Rev.LandedByULID = refs.AutomergeULID
	rows, today := repoRecentlyLanded(context.Background(), "dev", "sandbox", es, newHistoryPeople(nil), now)
	if today != 3 {
		t.Errorf("today = %d, want 3", today)
	}
	if len(rows) != repoLandedMax {
		t.Fatalf("rows = %d, want %d", len(rows), repoLandedMax)
	}
	if rows[0].ReviewID != "R9" || rows[0].URL != "/dev/sandbox/reviews/R9" || rows[0].LandedBy.Handle != "automerge" {
		t.Errorf("rows[0] = %+v", rows[0])
	}
	if rows[1].LandedBy.Handle != "" {
		t.Errorf("legacy row lander = %q, want none", rows[1].LandedBy.Handle)
	}
	if rows[0].At != "2026-09-26T11:00:00Z" || rows[0].When == "" {
		t.Errorf("rows[0] time = %q / %q", rows[0].At, rows[0].When)
	}
}

// TestRepoLandedReadsTheCardAndToday pins the repo home's bounded read:
// it gives the card and the day's count the whole history would, with
// more reviews landed today than the card shows, a land's reviews in one
// second, and a review landed onto another branch left out.
func TestRepoLandedReadsTheCardAndToday(t *testing.T) {
	t.Parallel()
	bare, _ := fixtures.RepoLinearHistoryWithLanding(t, 1)
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	for i, l := range []struct{ base, at string }{
		{"main", "2026-11-17T09:00:00Z"}, {"main", "2026-11-17T23:59:59Z"},
		{"main", "2026-11-18T00:30:00Z"}, {"main", "2026-11-18T03:00:00Z"},
		{"main", "2026-11-18T05:00:00Z"}, {"main", "2026-11-18T07:00:00Z"},
		{"main", "2026-11-18T09:00:00Z"}, {"main", "2026-11-18T11:00:00Z"},
		{"main", "2026-11-18T11:00:00Z"}, {"release", "2026-11-18T11:30:00Z"},
	} {
		id := fmt.Sprintf("R%d", i+2)
		if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
			ReviewID: id, Repo: "tester/demo", BranchName: "stack", BaseBranch: l.base, PositionInStack: i + 1,
			Title: "landed " + id, Status: store.StatusLanded, CreatedAt: "2026-11-17T08:00:00Z", LandedAt: l.at,
			LandID: "land-" + l.at, AuthorULID: "01HX0000000000000000000000", DefaultMergeKind: store.MergeKindSquash,
		}, ""); err != nil {
			t.Fatal(err)
		}
	}
	ctx, reviews, people := context.Background(), fixtures.ReviewReads(bare), newHistoryPeople(nil)
	all, err := historyLanded(ctx, reviews, fixtures.Repo(), "main")
	if err != nil {
		t.Fatal(err)
	}
	read, err := repoLanded(ctx, reviews, fixtures.Repo(), "main", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(read) != 7 || len(all) != 10 {
		t.Errorf("read %d of %d landed reviews, want today's 7 of 10", len(read), len(all))
	}
	wantRows, wantToday := repoRecentlyLanded(ctx, "tester", "demo", all, people, now)
	rows, today := repoRecentlyLanded(ctx, "tester", "demo", read, people, now)
	if today != 7 || today != wantToday {
		t.Errorf("today = %d, want 7 (the whole history's %d)", today, wantToday)
	}
	if !reflect.DeepEqual(rows, wantRows) {
		t.Errorf("card = %+v\nwant the whole history's %+v", rows, wantRows)
	}
}
