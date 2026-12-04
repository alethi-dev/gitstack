package cirequests_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

func seed(t *testing.T) (*cirequests.Store, *time.Time, string) {
	t.Helper()
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	repoID := repotest.ID("acme", "site")
	if err := q.InsertRepo(ctx, db.InsertRepoParams{ID: repoID, Namespace: "acme", Name: "site", OwnerULID: "01OWNER",
		CreatedAt: "2026-11-22T00:00:00Z", Visibility: "private", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertIntegration(ctx, db.InsertIntegrationParams{ID: "01BK", RepoID: repoID, Kind: "buildkite", Job: "ci",
		SettingsJSON: "{}", SecretsSealed: []byte{0}, CreatedAt: "2026-11-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	return cirequests.NewStore(sqlDB, sqlDB).WithClock(func() time.Time { return now }), &now, repoID
}

func TestEnqueueOncePerEvent(t *testing.T) {
	ctx := context.Background()
	s, _, repoID := seed(t)
	r := cirequests.Request{RepoID: repoID, IntegrationID: "01BK", Event: cirequests.EventMain, Ref: "refs/heads/main", SHA: "abc"}
	first, inserted, err := s.Enqueue(ctx, r)
	if err != nil || !inserted || first.ID == "" || first.State != cirequests.StatePending {
		t.Fatalf("first enqueue = %+v %v %v", first, inserted, err)
	}
	again, inserted, err := s.Enqueue(ctx, r)
	if err != nil || inserted || again.ID != first.ID {
		t.Fatalf("second enqueue = %+v %v %v, want the first", again, inserted, err)
	}
	r.Event = cirequests.EventTag
	if _, inserted, _ := s.Enqueue(ctx, r); !inserted {
		t.Fatal("another event on the same commit was not queued")
	}
	if _, _, err := s.Enqueue(ctx, cirequests.Request{RepoID: repoID}); err == nil {
		t.Fatal("an incomplete request was queued")
	}
}

func TestClaimLeasesAndSkipsLocked(t *testing.T) {
	ctx := context.Background()
	s, now, repoID := seed(t)
	for _, sha := range []string{"a", "b", "c"} {
		if _, _, err := s.Enqueue(ctx, cirequests.Request{RepoID: repoID, IntegrationID: "01BK", Event: cirequests.EventPush, Ref: "refs/heads/release/1", SHA: sha}); err != nil {
			t.Fatal(err)
		}
	}
	// Two servers claiming at once never share a request.
	var mu sync.Mutex
	seen := map[string]int{}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := s.Claim(ctx, 2)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			for _, r := range got {
				seen[r.ID]++
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(seen) != 3 {
		t.Fatalf("claimed %d requests, want 3", len(seen))
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("request %s claimed %d times", id, n)
		}
	}
	if got, _ := s.Claim(ctx, 10); len(got) != 0 {
		t.Fatalf("claimed %d leased requests", len(got))
	}
	// A lease that ends leaves the request due again.
	*now = now.Add(cirequests.Lease + time.Second)
	if got, _ := s.Claim(ctx, 10); len(got) != 3 || got[0].Attempt != 2 {
		t.Fatalf("after the lease: %+v", got)
	}
}

func TestRetryBacksOffThenFails(t *testing.T) {
	ctx := context.Background()
	s, now, repoID := seed(t)
	r, _, _ := s.Enqueue(ctx, cirequests.Request{RepoID: repoID, IntegrationID: "01BK", Event: cirequests.EventMain, Ref: "refs/heads/main", SHA: "a"})
	claimed, _ := s.Claim(ctx, 1)
	if err := s.Retry(ctx, claimed[0], errors.New("503"), false); err != nil {
		t.Fatal(err)
	}
	got, _, _ := s.Get(ctx, r.ID)
	if got.State != cirequests.StatePending || got.LastError != "503" || !got.NextAt.Equal(now.Add(30*time.Second)) {
		t.Fatalf("after a retry: %+v", got)
	}
	// Past its lifetime it fails for good.
	*now = now.Add(cirequests.Lifetime)
	claimed, _ = s.Claim(ctx, 1)
	if err := s.Retry(ctx, claimed[0], errors.New("503"), false); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Get(ctx, r.ID); got.State != cirequests.StateFailed {
		t.Fatalf("past its lifetime: %+v", got)
	}
	// A final failure fails at once; a delivered one is done.
	r2, _, _ := s.Enqueue(ctx, cirequests.Request{RepoID: repoID, IntegrationID: "01BK", Event: cirequests.EventMain, Ref: "refs/heads/main", SHA: "b"})
	one, ok, _ := s.ClaimOne(ctx, r2.ID)
	if !ok {
		t.Fatal("ClaimOne missed a pending request")
	}
	if err := s.Retry(ctx, one, errors.New("401"), true); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Get(ctx, r2.ID); got.State != cirequests.StateFailed {
		t.Fatalf("final failure: %+v", got)
	}
	r3, _, _ := s.Enqueue(ctx, cirequests.Request{RepoID: repoID, IntegrationID: "01BK", Event: cirequests.EventMain, Ref: "refs/heads/main", SHA: "c"})
	if err := s.Finish(ctx, r3.ID, "7", "https://buildkite.com/b/7"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.ClaimOne(ctx, r3.ID); ok {
		t.Fatal("a delivered request was claimed again")
	}
	if list, _ := s.ForRepo(ctx, repoID, 10); len(list) != 3 {
		t.Fatalf("ForRepo = %d", len(list))
	}
}

func TestBackoff(t *testing.T) {
	for n, want := range map[int]time.Duration{0: 30 * time.Second, 1: 30 * time.Second, 2: time.Minute, 3: 2 * time.Minute, 20: time.Hour} {
		if got := cirequests.Backoff(n); got != want {
			t.Errorf("Backoff(%d) = %s, want %s", n, got, want)
		}
	}
}
