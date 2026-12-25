package githubinbound

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func TestIsBackfillPredicate(t *testing.T) {
	terminalRun := Check{Kind: "check_run", Status: "completed", Conclusion: "success"}
	pendingRun := Check{Kind: "check_run", Status: "in_progress"}
	terminalStatus := Check{Kind: "status", Conclusion: "success"}
	pendingStatus := Check{Kind: "status", Conclusion: "pending"}

	cases := []struct {
		name     string
		incoming Check
		prev     Check
		found    bool
		want     bool
	}{
		{"terminal run over absent", terminalRun, Check{}, false, true},
		{"terminal run over pending local", terminalRun, pendingRun, true, true},
		{"terminal run over terminal local", terminalRun, terminalRun, true, false},
		{"pending run over absent", pendingRun, Check{}, false, false},
		{"pending run over terminal local", pendingRun, terminalRun, true, false},
		{"terminal status over pending status local", terminalStatus, pendingStatus, true, true},
		{"terminal status over absent", terminalStatus, Check{}, false, true},
		{"pending status over absent", pendingStatus, Check{}, false, false},
	}
	for _, tc := range cases {
		if got := isBackfill(tc.incoming, tc.prev, tc.found); got != tc.want {
			t.Errorf("%s: isBackfill = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCheckTerminal(t *testing.T) {
	terminal := []Check{
		{Kind: "check_run", Status: "completed", Conclusion: "success"},
		{Kind: "check_run", Status: "completed", Conclusion: "failure"},
		{Kind: "status", Conclusion: "success"},
		{Kind: "status", Conclusion: "failure"},
	}
	pending := []Check{
		{Kind: "check_run", Status: "in_progress"},
		{Kind: "check_run", Status: "queued"},
		{Kind: "status", Conclusion: "pending"},
		{Kind: "status", Conclusion: ""},
	}
	for _, c := range terminal {
		if !checkTerminal(c) {
			t.Errorf("checkTerminal(%+v) = false; want true", c)
		}
	}
	for _, c := range pending {
		if checkTerminal(c) {
			t.Errorf("checkTerminal(%+v) = true; want false", c)
		}
	}
}

func TestBackfillCounterNilSafe(t *testing.T) {
	var nilCounter *BackfillCounter
	nilCounter.Incr() // must not panic
	if got := nilCounter.Load(); got != 0 {
		t.Errorf("nil counter Load = %d; want 0", got)
	}

	c := NewBackfillCounter()
	c.Incr()
	c.Incr()
	if got := c.Load(); got != 2 {
		t.Errorf("Load = %d; want 2", got)
	}
}

// TestUpsertChecksCountsBackfill drives the reconcile write path against a real
// store: a terminal result over a still-pending local row, and a terminal result
// with no local row at all, are each counted; re-pulling the same terminal state
// is not.
func TestUpsertChecksCountsBackfill(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	if err := q.InsertRepo(ctx, db.InsertRepoParams{
		ID:        repotest.ID("acme", "site"),
		Namespace: "acme", Name: "site", OwnerULID: "01OWNER",
		CreatedAt: "2026-06-13T00:00:00Z", Visibility: "private", DefaultBranch: "main", GHRepoID: 1,
	}); err != nil {
		t.Fatalf("seed repo: %v", err)
	}
	store := NewPostgresStore(sqlDB)
	// A stale pending row, as a dropped completing delivery would leave it.
	if err := store.UpsertCheck(ctx, Check{
		Namespace: "acme", Name: "site", CommitSHA: "c1", CheckName: "build",
		Kind: "check_run", Status: "in_progress", UpdatedAt: "2026-06-13T01:00:00Z",
	}); err != nil {
		t.Fatalf("seed check: %v", err)
	}

	counter := NewBackfillCounter()
	p := NewPoller(nil, store).WithBackfillCounter(counter)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site"}

	incoming := []githubapp.GitHubCheck{
		// build: terminal now, over the stale pending local row -> backfill.
		{ID: 1, CommitSHA: "c1", CheckName: "build", Kind: "check_run", Status: "completed", Conclusion: "success", UpdatedAt: "2026-06-13T02:00:00Z"},
		// test: terminal, no local row at all -> backfill.
		{ID: 2, CommitSHA: "c1", CheckName: "test", Kind: "check_run", Status: "completed", Conclusion: "success", UpdatedAt: "2026-06-13T02:00:00Z"},
	}
	if err := p.upsertChecks(ctx, rec, incoming, nil); err != nil {
		t.Fatalf("upsertChecks: %v", err)
	}
	if got := counter.Load(); got != 2 {
		t.Fatalf("backfill count = %d; want 2", got)
	}

	// A second identical poll re-pulls already-terminal rows: not a backfill.
	if err := p.upsertChecks(ctx, rec, incoming, nil); err != nil {
		t.Fatalf("upsertChecks (repoll): %v", err)
	}
	if got := counter.Load(); got != 2 {
		t.Fatalf("re-pull bumped backfill count to %d; want 2", got)
	}
}

// TestUpsertChecksPendingNotCounted confirms an incoming still-running check is
// never a backfill even against an absent local row.
func TestUpsertChecksPendingNotCounted(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	if err := q.InsertRepo(ctx, db.InsertRepoParams{
		ID:        repotest.ID("acme", "site"),
		Namespace: "acme", Name: "site", OwnerULID: "01OWNER",
		CreatedAt: "2026-06-13T00:00:00Z", Visibility: "private", DefaultBranch: "main", GHRepoID: 1,
	}); err != nil {
		t.Fatalf("seed repo: %v", err)
	}
	store := NewPostgresStore(sqlDB)
	counter := NewBackfillCounter()
	p := NewPoller(nil, store).WithBackfillCounter(counter)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site"}

	if err := p.upsertChecks(ctx, rec, []githubapp.GitHubCheck{
		{ID: 1, CommitSHA: "c1", CheckName: "build", Kind: "check_run", Status: "in_progress", UpdatedAt: "2026-06-13T01:00:00Z"},
	}, nil); err != nil {
		t.Fatalf("upsertChecks: %v", err)
	}
	if got := counter.Load(); got != 0 {
		t.Errorf("pending incoming counted %d backfills; want 0", got)
	}
}
