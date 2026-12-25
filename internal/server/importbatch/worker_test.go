package importbatch

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// fakeImporter answers each item from a script keyed by repo (or org
// owner), records the order items ran in, and can block an import until
// released.
type fakeImporter struct {
	mu        sync.Mutex
	results   map[string][]Result // consumed in order; the last repeats
	order     []string
	owners    []string
	backfills []string
	block     map[string]chan struct{}
	started   chan string
}

func (f *fakeImporter) answer(ctx context.Context, key, owner string) Result {
	f.mu.Lock()
	f.order = append(f.order, key)
	f.owners = append(f.owners, owner)
	gate := f.block[key]
	f.mu.Unlock()
	if f.started != nil {
		f.started <- key
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return Result{Code: "github_import", Message: ctx.Err().Error()}
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	rs := f.results[key]
	if len(rs) == 0 {
		return Result{}
	}
	r := rs[0]
	if len(rs) > 1 {
		f.results[key] = rs[1:]
	}
	return r
}

func (f *fakeImporter) ImportRepo(ctx context.Context, owner string, it Item) Result {
	r := f.answer(ctx, it.GitHubOwner+"/"+it.GitHubRepo, owner)
	if r.Code == "" {
		r.Namespace, r.Name = it.Namespace, it.GitHubRepo
	}
	return r
}

func (f *fakeImporter) EnsureOrg(ctx context.Context, owner string, it Item) Result {
	r := f.answer(ctx, "org:"+it.GitHubOwner, owner)
	if r.Code == "" {
		r.Namespace = it.Namespace
	}
	return r
}

func (f *fakeImporter) Backfill(_ context.Context, ns, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.backfills = append(f.backfills, ns+"/"+name)
	return nil
}

func newStore(t *testing.T) (*Store, *sql.DB, string) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	id, err := ulid.New()
	if err != nil {
		t.Fatal(err)
	}
	if err := users.NewPostgresStore(sqlDB).Add(context.Background(), users.User{ULID: id, Handle: "alice", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	return NewStore(sqlDB, sqlDB), sqlDB, id
}

func repoItem(ns, owner, repo string) NewItem {
	return NewItem{Kind: KindRepo, Namespace: ns, GitHubOwner: owner, GitHubRepo: repo, InstallationID: 1}
}

func statusOf(t *testing.T, b Batch) map[string]Item {
	t.Helper()
	out := map[string]Item{}
	for _, it := range b.Items {
		key := it.GitHubOwner + "/" + it.GitHubRepo
		if it.Kind == KindOrg {
			key = "org:" + it.GitHubOwner
		}
		out[key] = it
	}
	return out
}

// A mixed batch: refused items record their code and message, the rest
// still import, the new org is created before its repos, and the imported
// repos queue their backfill.
func TestWorker_MixedBatch(t *testing.T) {
	store, _, owner := newStore(t)
	ctx := context.Background()
	b, err := store.Create(ctx, owner, []NewItem{
		repoItem("alice", "alice", "dotfiles"),
		repoItem("alice", "alice", "photos"),
		repoItem("northwind", "northwind", "web"),
		{Kind: KindOrg, Namespace: "northwind", GitHubOwner: "northwind", InstallationID: 3},
		repoItem("alice", "alice", "talks"),
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	imp := &fakeImporter{results: map[string][]Result{
		"alice/photos": {{Code: "repo_too_large", Message: "too big"}},
		"alice/talks":  {{Code: "plan_required", Message: "This namespace has reached its fair-use repository limit. Email dev@alethi.dev to raise it."}},
	}}
	w := NewWorker(store, imp)
	w.Concurrency = 1
	w.Drain(ctx)

	got, err := store.Get(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	st := statusOf(t, got)
	for key, want := range map[string]string{
		"org:northwind": StatusDone, "alice/dotfiles": StatusDone, "northwind/web": StatusDone,
		"alice/photos": StatusFailed, "alice/talks": StatusFailed,
	} {
		if st[key].Status != want {
			t.Errorf("%s: status %q; want %q", key, st[key].Status, want)
		}
	}
	if it := st["alice/talks"]; it.ErrorCode != "plan_required" || it.ErrorMessage == "" {
		t.Errorf("refused item kept %q %q; want the refusal", it.ErrorCode, it.ErrorMessage)
	}
	if it := st["alice/dotfiles"]; it.ResultNamespace != "alice" || it.ResultName != "dotfiles" || it.Backfill != BackfillQueued {
		t.Errorf("imported item: %+v", it)
	}
	if st["alice/photos"].Backfill != BackfillNone {
		t.Error("a refused item queued a backfill")
	}
	if imp.order[0] != "org:northwind" {
		t.Errorf("ran %v; the new org must come first", imp.order)
	}
	for _, o := range imp.owners {
		if o != owner {
			t.Errorf("item ran as %q; want the batch owner", o)
		}
	}
}

// When the org can't be created, the repos waiting on it fail with the
// reason instead of running.
func TestWorker_OrgFailureFailsItsRepos(t *testing.T) {
	store, _, owner := newStore(t)
	ctx := context.Background()
	b, err := store.Create(ctx, owner, []NewItem{
		{Kind: KindOrg, Namespace: "settings", GitHubOwner: "settings", InstallationID: 3},
		repoItem("settings", "settings", "x"),
		repoItem("alice", "alice", "dotfiles"),
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	imp := &fakeImporter{results: map[string][]Result{
		"org:settings": {{Code: "invalid_namespace", Message: "reserved"}},
	}}
	NewWorker(store, imp).Drain(ctx)
	got, _ := store.Get(ctx, b.ID)
	st := statusOf(t, got)
	if it := st["settings/x"]; it.Status != StatusFailed || it.ErrorCode != "invalid_namespace" {
		t.Fatalf("repo under a failed org: %+v", it)
	}
	if st["alice/dotfiles"].Status != StatusDone {
		t.Fatal("an unrelated repo did not import")
	}
	for _, k := range imp.order {
		if k == "settings/x" {
			t.Fatal("a repo ran though its org failed")
		}
	}
}

// The admission pool's Retry-After puts the item back to wait instead of
// failing it; once the wait passes, it runs again and imports.
func TestWorker_RetryAfterRequeues(t *testing.T) {
	store, _, owner := newStore(t)
	ctx := context.Background()
	b, _ := store.Create(ctx, owner, []NewItem{repoItem("alice", "alice", "busy")}, time.Now())
	imp := &fakeImporter{results: map[string][]Result{
		"alice/busy": {{Code: "create_import_overloaded", Message: "retry shortly", RetryAfter: 10 * time.Second}, {}},
	}}
	now := time.Now()
	w := NewWorker(store, imp)
	w.Now = func() time.Time { return now }
	w.Drain(ctx)
	got, _ := store.Get(ctx, b.ID)
	it := got.Items[0]
	if it.Status != StatusQueued || it.ErrorCode != "create_import_overloaded" || !it.NotBefore.After(now) {
		t.Fatalf("after an overload: %+v; want queued until the Retry-After", it)
	}
	w.Drain(ctx)
	if len(imp.order) != 1 {
		t.Fatalf("ran %d times before the Retry-After passed; want 1", len(imp.order))
	}
	now = now.Add(11 * time.Second)
	w.Drain(ctx)
	got, _ = store.Get(ctx, b.ID)
	if got.Items[0].Status != StatusDone {
		t.Fatalf("after the wait: %+v; want done", got.Items[0])
	}
}

// A restart mid-import leaves items running; the next process requeues
// them and runs them to the end.
func TestWorker_RestartRecovery(t *testing.T) {
	store, sqlDB, owner := newStore(t)
	ctx := context.Background()
	b, _ := store.Create(ctx, owner, []NewItem{repoItem("alice", "alice", "a"), repoItem("alice", "alice", "b")}, time.Now())

	// The first process claims both and dies mid-import.
	gate := make(chan struct{})
	first := &fakeImporter{block: map[string]chan struct{}{"alice/a": gate, "alice/b": gate}, started: make(chan string, 2)}
	dying, die := context.WithCancel(ctx)
	w1 := NewWorker(store, first)
	finished := make(chan struct{})
	go func() { w1.Drain(dying); close(finished) }()
	<-first.started
	<-first.started
	die()
	<-finished
	got, _ := store.Get(ctx, b.ID)
	for _, it := range got.Items {
		if it.Status != StatusRunning {
			t.Fatalf("after the crash %s is %q; want left running", it.GitHubRepo, it.Status)
		}
	}

	second := &fakeImporter{}
	w2 := NewWorker(NewStore(sqlDB, sqlDB), second)
	if err := w2.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	w2.Drain(ctx)
	got, _ = store.Get(ctx, b.ID)
	for _, it := range got.Items {
		if it.Status != StatusDone {
			t.Fatalf("after recovery %s is %q; want done", it.GitHubRepo, it.Status)
		}
	}
	if len(second.order) != 2 {
		t.Fatalf("the new process ran %v; want both items again", second.order)
	}
}

// Cancel stops a running import through its context and a queued one
// outright; retry puts them back.
func TestWorker_CancelAndRetry(t *testing.T) {
	store, _, owner := newStore(t)
	ctx := context.Background()
	b, _ := store.Create(ctx, owner, []NewItem{repoItem("alice", "alice", "slow"), repoItem("alice", "alice", "next")}, time.Now())
	gate := make(chan struct{})
	imp := &fakeImporter{block: map[string]chan struct{}{"alice/slow": gate}, started: make(chan string, 2)}
	w := NewWorker(store, imp)
	w.Concurrency = 1
	finished := make(chan struct{})
	go func() { w.Drain(ctx); close(finished) }()
	<-imp.started

	got, _ := store.Get(ctx, b.ID)
	st := statusOf(t, got)
	if ok, err := w.Cancel(ctx, b.ID, st["alice/next"].ID); !ok || err != nil {
		t.Fatalf("cancel queued: %v %v", ok, err)
	}
	if ok, err := w.Cancel(ctx, b.ID, st["alice/slow"].ID); !ok || err != nil {
		t.Fatalf("cancel running: %v %v", ok, err)
	}
	<-finished
	got, _ = store.Get(ctx, b.ID)
	st = statusOf(t, got)
	if st["alice/slow"].Status != StatusCanceled || st["alice/next"].Status != StatusCanceled {
		t.Fatalf("after cancel: slow %q, next %q", st["alice/slow"].Status, st["alice/next"].Status)
	}
	if ok, _ := store.Retry(ctx, b.ID, st["alice/slow"].ID); !ok {
		t.Fatal("retry of a canceled item refused")
	}
	if ok, _ := store.Retry(ctx, "other-batch", st["alice/next"].ID); ok {
		t.Fatal("retry through another batch's id went through")
	}
	imp.block = nil
	w.Drain(ctx)
	got, _ = store.Get(ctx, b.ID)
	if statusOf(t, got)["alice/slow"].Status != StatusDone {
		t.Fatal("the retried item did not import")
	}
}

// Backfills run one per call, oldest first, and record their outcome.
func TestWorker_BackfillOneAtATime(t *testing.T) {
	store, _, owner := newStore(t)
	ctx := context.Background()
	b, _ := store.Create(ctx, owner, []NewItem{repoItem("alice", "alice", "a"), repoItem("alice", "alice", "b")}, time.Now())
	imp := &fakeImporter{}
	w := NewWorker(store, imp)
	w.Drain(ctx)
	w.BackfillOne(ctx)
	if len(imp.backfills) != 1 {
		t.Fatalf("one call ran %d backfills; want 1", len(imp.backfills))
	}
	w.BackfillOne(ctx)
	w.BackfillOne(ctx)
	got, _ := store.Get(ctx, b.ID)
	for _, it := range got.Items {
		if it.Backfill != BackfillDone {
			t.Fatalf("%s backfill = %q; want done", it.GitHubRepo, it.Backfill)
		}
	}
	if len(imp.backfills) != 2 {
		t.Fatalf("backfills = %v", imp.backfills)
	}
}
