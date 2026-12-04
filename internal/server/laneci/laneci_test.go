package laneci_test

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/laneci"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

func seed(t *testing.T) (*laneci.Store, *time.Time, string) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	repoID := repotest.ID("acme", "site")
	if err := db.New(sqlDB).InsertRepo(context.Background(), db.InsertRepoParams{ID: repoID, Namespace: "acme", Name: "site",
		OwnerULID: "01OWNER", CreatedAt: "2026-11-24T00:00:00Z", Visibility: "public", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	return laneci.New(sqlDB).WithClock(func() time.Time { return now }), &now, repoID
}

// An approval is per tip: approving it again keeps the first approver, a
// cancel withdraws it, approving the cancelled tip again records the new
// approver, and Latest follows the newest tip.
func TestApprovePerTip(t *testing.T) {
	ctx := context.Background()
	s, now, repoID := seed(t)
	if ok, err := s.Live(ctx, repoID, "R1", "a1"); ok || err != nil {
		t.Fatalf("Live before any approval = %v, %v", ok, err)
	}
	a, fresh, err := s.Approve(ctx, repoID, "R1", "a1", "01BOB")
	if err != nil || !fresh || a.ApprovedBy != "01BOB" || !a.Live() || !a.ApprovedAt.Equal(*now) {
		t.Fatalf("first approve = %+v %v %v", a, fresh, err)
	}
	*now = now.Add(time.Minute)
	if a, fresh, err := s.Approve(ctx, repoID, "R1", "a1", "01CAROL"); err != nil || fresh || a.ApprovedBy != "01BOB" {
		t.Fatalf("approving a standing tip again = %+v %v %v; want bob's, not fresh", a, fresh, err)
	}

	if ok, err := s.Cancel(ctx, repoID, "R1", "a1", "01CAROL"); !ok || err != nil {
		t.Fatalf("cancel = %v, %v", ok, err)
	}
	if ok, _ := s.Cancel(ctx, repoID, "R1", "a1", "01CAROL"); ok {
		t.Fatal("a second cancel withdrew something")
	}
	got, ok, err := s.Get(ctx, repoID, "R1", "a1")
	if err != nil || !ok || got.Live() || got.CancelledBy != "01CAROL" || !got.CancelledAt.Equal(*now) {
		t.Fatalf("after cancel = %+v %v %v", got, ok, err)
	}
	if ok, _ := s.Cancel(ctx, repoID, "R1", "zz", "01CAROL"); ok {
		t.Fatal("cancelling a tip with no approval withdrew something")
	}

	*now = now.Add(time.Minute)
	if a, fresh, err := s.Approve(ctx, repoID, "R1", "a1", "01CAROL"); err != nil || !fresh || a.ApprovedBy != "01CAROL" || !a.Live() || a.CancelledBy != "" {
		t.Fatalf("approving a cancelled tip = %+v %v %v; want carol's, standing", a, fresh, err)
	}

	*now = now.Add(time.Minute)
	if _, _, err := s.Approve(ctx, repoID, "R1", "b2", "01BOB"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.Live(ctx, repoID, "R1", "b2"); !ok {
		t.Fatal("the new tip's approval does not stand")
	}
	latest, ok, err := s.Latest(ctx, repoID, "R1")
	if err != nil || !ok || latest.TipSHA != "b2" {
		t.Fatalf("Latest = %+v %v %v; want b2", latest, ok, err)
	}
	if _, ok, _ := s.Latest(ctx, repoID, "R2"); ok {
		t.Fatal("R2 has an approval it was never given")
	}
}

// A nil store holds no approval and refuses to record one.
func TestNilStore(t *testing.T) {
	var s *laneci.Store
	if _, _, err := s.Approve(context.Background(), "r", "R1", "a", "u"); err == nil {
		t.Fatal("a nil store recorded an approval")
	}
	if ok, err := s.Live(context.Background(), "r", "R1", "a"); ok || err != nil {
		t.Fatalf("nil Live = %v %v", ok, err)
	}
}
