package importbatch

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// Result is how one item went. Code is empty on success; otherwise Code and
// Message are the import's refusal (its JSON error code and message), and a
// RetryAfter above zero says the refusal clears on its own (an overloaded
// import pool), so the item waits that long and runs again.
type Result struct {
	Namespace  string
	Name       string
	Code       string
	Message    string
	RetryAfter time.Duration
}

// Importer does the work of each item. It must go through the server's one
// import path: every guard (plan, storage, disk, admission, membership)
// lives there, and the batch adds none of its own.
type Importer interface {
	// ImportRepo imports item.GitHubOwner/item.GitHubRepo for ownerULID,
	// leaving the issue and pull request backfill to Backfill.
	ImportRepo(ctx context.Context, ownerULID string, item Item) Result
	// EnsureOrg creates (or joins) the GitStack org for item.GitHubOwner.
	EnsureOrg(ctx context.Context, ownerULID string, item Item) Result
	// Backfill syncs an imported repo's issues and pull requests.
	Backfill(ctx context.Context, ns, name string) error
}

const (
	// DefaultConcurrency is how many items run at once. The create/import
	// admission pool admits two per user, so a third would only wait.
	DefaultConcurrency = 2
	// defaultMaxAttempts bounds how often a self-clearing refusal
	// (Retry-After) puts an item back before it fails for good.
	defaultMaxAttempts = 30
	// defaultBackfillGap spaces the post-import backfills, so a batch of
	// fifty repos syncs their issues and pull requests one at a time rather
	// than all at once against GitHub's rate limit.
	defaultBackfillGap = 10 * time.Second
	// defaultPoll is the backstop for items waiting out a Retry-After.
	defaultPoll = 5 * time.Second
)

// Worker runs batch items: up to Concurrency at a time, org items before
// the repos that land in them, each through the Importer. A refused item
// records its code and message and the rest of the batch carries on.
type Worker struct {
	store *Store
	imp   Importer

	// Concurrency, MaxAttempts, BackfillGap and Poll default when zero.
	Concurrency int
	MaxAttempts int
	BackfillGap time.Duration
	Poll        time.Duration
	// Now is the clock, swapped by tests.
	Now func() time.Time

	wake chan struct{}

	mu       sync.Mutex
	running  map[string]context.CancelFunc
	canceled map[string]bool
}

// NewWorker runs store's items through imp.
func NewWorker(store *Store, imp Importer) *Worker {
	return &Worker{
		store: store, imp: imp, Now: time.Now,
		wake:    make(chan struct{}, 1),
		running: map[string]context.CancelFunc{}, canceled: map[string]bool{},
	}
}

func (w *Worker) now() time.Time { return w.Now() }

func (w *Worker) concurrency() int {
	if w.Concurrency > 0 {
		return w.Concurrency
	}
	return DefaultConcurrency
}

func (w *Worker) maxAttempts() int {
	if w.MaxAttempts > 0 {
		return w.MaxAttempts
	}
	return defaultMaxAttempts
}

// Recover requeues the items (and backfills) a previous process left
// running: a restart lost their in-flight work, and every import cleans up
// after itself, so running them again is safe.
func (w *Worker) Recover(ctx context.Context) error {
	n, err := w.store.resetRunning(ctx)
	if n > 0 {
		log.InfoContext(ctx, "import batches: requeued items a restart interrupted", "items", n)
	}
	return err
}

// Start runs the item and backfill jobs on runner until ctx is done. Run
// Recover first, before the jobs' first run: the server runs it as boot work
// behind its ready gate, which the runner's jobs wait for.
func (w *Worker) Start(ctx context.Context, runner jobs.Runner) {
	if w == nil || runner == nil {
		return
	}
	poll := w.Poll
	if poll <= 0 {
		poll = defaultPoll
	}
	gap := w.BackfillGap
	if gap <= 0 {
		gap = defaultBackfillGap
	}
	runner.Start(ctx, jobs.Job{
		Name: "github-import-batches", Scope: jobs.Cluster,
		Interval: poll, Immediate: true, Wake: w.wake, Run: w.Drain,
	})
	runner.Start(ctx, jobs.Job{
		Name: "github-import-backfill", Scope: jobs.Cluster,
		Interval: gap, Immediate: true, Run: w.BackfillOne,
	})
}

// Kick asks the worker to look for runnable items now.
func (w *Worker) Kick() {
	if w == nil {
		return
	}
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Drain runs runnable items until none is left, Concurrency at a time. An
// item that finishes frees its slot for the next one at once.
func (w *Worker) Drain(ctx context.Context) {
	done := make(chan struct{}, w.concurrency())
	active := 0
	for {
		for active < w.concurrency() && ctx.Err() == nil {
			item, ok, err := w.store.claim(ctx, w.now())
			if err != nil {
				log.ErrorContext(ctx, "import batches: claim", "err", err)
				break
			}
			if !ok {
				break
			}
			active++
			go func() {
				defer func() { done <- struct{}{} }()
				w.run(ctx, item)
			}()
		}
		if active == 0 {
			return
		}
		<-done
		active--
	}
}

// Cancel stops itemID of batchID: a queued item is canceled outright, a
// running one has its import's context canceled (the import removes its
// partial clone) and is recorded canceled when it returns. false means the
// item was neither queued nor running here.
func (w *Worker) Cancel(ctx context.Context, batchID, itemID string) (bool, error) {
	if ok, err := w.store.CancelQueued(ctx, batchID, itemID, w.now()); ok || err != nil {
		return ok, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	cancel, ok := w.running[itemID]
	if !ok {
		return false, nil
	}
	w.canceled[itemID] = true
	cancel()
	return true, nil
}

// CancelBatch cancels every queued and running item of b.
func (w *Worker) CancelBatch(ctx context.Context, b Batch) error {
	if _, err := w.store.CancelAllQueued(ctx, b.ID, w.now()); err != nil {
		return err
	}
	for _, it := range b.Items {
		if it.Status == StatusRunning {
			if _, err := w.Cancel(ctx, b.ID, it.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *Worker) run(ctx context.Context, item Item) {
	// One trace per item, so the import's GitHub calls nest under it.
	target := attribute.String("repo", item.GitHubOwner+"/"+item.GitHubRepo)
	if item.Kind == KindOrg {
		target = attribute.String("org", item.Namespace)
	}
	ctx, end := tracing.Root(ctx, "job.github-import-batches", target)
	defer end()
	ictx, cancel := context.WithCancel(ctx)
	defer cancel()
	w.mu.Lock()
	w.running[item.ID] = cancel
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		delete(w.running, item.ID)
		delete(w.canceled, item.ID)
		w.mu.Unlock()
	}()

	ownerULID, err := w.ownerOf(ctx, item.BatchID)
	var res Result
	switch {
	case err != nil:
		res = Result{Code: "internal", Message: "The import batch could not be read."}
	case item.Kind == KindOrg:
		res = w.imp.EnsureOrg(ictx, ownerULID, item)
	default:
		res = w.imp.ImportRepo(ictx, ownerULID, item)
	}
	if ctx.Err() != nil {
		// Shutdown: leave the item running; the next process requeues it.
		return
	}
	now := w.now()
	w.mu.Lock()
	canceled := w.canceled[item.ID]
	w.mu.Unlock()
	switch {
	case canceled:
		err = w.store.finish(ctx, item.ID, StatusCanceled, "", "", "", "", BackfillNone, now)
	case res.Code == "":
		backfill := BackfillNone
		if item.Kind == KindRepo {
			backfill = BackfillQueued
		}
		err = w.store.finish(ctx, item.ID, StatusDone, "", "", res.Namespace, res.Name, backfill, now)
	case res.RetryAfter > 0 && item.Attempts < w.maxAttempts():
		err = w.store.requeue(ctx, item.ID, res.Code, res.Message, now.Add(res.RetryAfter))
	case item.Kind == KindOrg:
		err = w.store.failOrg(ctx, item, res.Code, res.Message,
			"The "+item.Namespace+" organization could not be created: "+res.Message, now)
	default:
		err = w.store.finish(ctx, item.ID, StatusFailed, res.Code, res.Message, "", "", BackfillNone, now)
	}
	if err != nil {
		log.ErrorContext(ctx, "import batches: record outcome", "item", item.ID, "err", err)
	}
}

func (w *Worker) ownerOf(ctx context.Context, batchID string) (string, error) {
	row, err := w.store.r.GetImportBatch(ctx, batchID)
	if err != nil {
		return "", err
	}
	return row.OwnerULID, nil
}

// BackfillOne runs the longest-waiting queued backfill, if any. The job
// calls it once per BackfillGap, which is what spaces them out.
func (w *Worker) BackfillOne(ctx context.Context) {
	item, ok, err := w.store.claimBackfill(ctx)
	if err != nil {
		log.ErrorContext(ctx, "import batches: claim backfill", "err", err)
		return
	}
	if !ok {
		return
	}
	ctx, end := tracing.Root(ctx, "job.github-import-backfill",
		attribute.String("repo", item.ResultNamespace+"/"+item.ResultName))
	defer end()
	state := BackfillDone
	if err := w.imp.Backfill(ctx, item.ResultNamespace, item.ResultName); err != nil {
		if ctx.Err() != nil {
			return
		}
		log.WarnContext(ctx, "import batches: backfill", "repo", item.ResultNamespace+"/"+item.ResultName, "err", err)
		state = BackfillFailed
	}
	if err := w.store.setBackfill(ctx, item.ID, state); err != nil {
		log.ErrorContext(ctx, "import batches: record backfill", "item", item.ID, "err", err)
	}
}
