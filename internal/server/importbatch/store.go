// Package importbatch runs batch GitHub imports from the import page
// (/-/import/github): a batch is a list of repositories to import and the
// GitStack orgs to create for them, stored in the app database
// (import_batches, import_batch_items) so the page and the work survive a
// reload or a restart. A Worker runs the items a couple at a time through an
// Importer, which is the same import gs repo import uses.
package importbatch

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Item kinds.
const (
	KindOrg  = "org"
	KindRepo = "repo"
)

// Item statuses.
const (
	StatusQueued   = "queued"
	StatusRunning  = "running"
	StatusDone     = "done"
	StatusFailed   = "failed"
	StatusCanceled = "canceled"
)

// Backfill states: the issue and pull request sync after a repo imports.
const (
	BackfillNone    = ""
	BackfillQueued  = "queued"
	BackfillRunning = "running"
	BackfillDone    = "done"
	BackfillFailed  = "failed"
)

// ErrNotFound is a batch that does not exist.
var ErrNotFound = errors.New("import batch not found")

// tsFormat is fixed-width UTC, so stored timestamps compare as text.
const tsFormat = "2006-01-02T15:04:05.000Z"

func formatTS(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(tsFormat)
}

func parseTS(s string) time.Time {
	t, _ := time.Parse(tsFormat, s)
	return t
}

// Batch is one "Import N repositories".
type Batch struct {
	ID        string
	OwnerULID string
	CreatedAt time.Time
	Items     []Item
}

// Item is one step of a batch: create an org, or import a repository.
type Item struct {
	ID          string
	BatchID     string
	Kind        string
	Namespace   string
	GitHubOwner string
	GitHubRepo  string
	// OwnerAvatarURL and OwnerGitHubID are the GitHub account's avatar and
	// id: the batch page shows the avatar, and an org item records both.
	OwnerAvatarURL string
	OwnerGitHubID  int64
	InstallationID int64
	SizeBytes      int64
	Status         string
	ErrorCode      string
	ErrorMessage   string
	Attempts       int
	NotBefore      time.Time
	// ResultNamespace and ResultName are the GitStack repo an import made.
	ResultNamespace string
	ResultName      string
	Backfill        string
	CreatedAt       time.Time
	StartedAt       time.Time
	FinishedAt      time.Time
}

// Active reports whether the item still has work ahead of it.
func (it Item) Active() bool {
	return it.Status == StatusQueued || it.Status == StatusRunning
}

func itemFromRow(r db.ImportBatchItem) Item {
	return Item{
		ID: r.ID, BatchID: r.BatchID, Kind: r.Kind, Namespace: r.Namespace,
		GitHubOwner: r.GitHubOwner, GitHubRepo: r.GitHubRepo, OwnerAvatarURL: r.OwnerAvatarURL, OwnerGitHubID: r.OwnerGitHubID,
		InstallationID: r.InstallationID, SizeBytes: r.SizeBytes, Status: r.Status,
		ErrorCode: r.ErrorCode, ErrorMessage: r.ErrorMessage, Attempts: int(r.Attempts),
		NotBefore: parseTS(r.NotBefore), ResultNamespace: r.ResultNamespace, ResultName: r.ResultName,
		Backfill: r.Backfill, CreatedAt: parseTS(r.CreatedAt), StartedAt: parseTS(r.StartedAt),
		FinishedAt: parseTS(r.FinishedAt),
	}
}

// NewItem is one item of a batch being created.
type NewItem struct {
	Kind           string
	Namespace      string
	GitHubOwner    string
	GitHubRepo     string
	OwnerAvatarURL string
	OwnerGitHubID  int64
	InstallationID int64
	SizeBytes      int64
}

// Store is the batches and their items in the app database.
type Store struct {
	r  *db.Queries
	w  *db.Queries
	wd *sql.DB
}

// NewStore reads from readDB and writes to writeDB.
func NewStore(readDB, writeDB *sql.DB) *Store {
	return &Store{r: db.New(readDB), w: db.New(writeDB), wd: writeDB}
}

// Create stores a batch for ownerULID with items, all queued, in one
// transaction. Items run org first, then in the order given.
func (s *Store) Create(ctx context.Context, ownerULID string, items []NewItem, now time.Time) (Batch, error) {
	id, err := ulid.New()
	if err != nil {
		return Batch{}, err
	}
	ts := formatTS(now)
	err = db.Tx(ctx, s.wd, func(q *db.Queries) error {
		if err := q.CreateImportBatch(ctx, db.CreateImportBatchParams{ID: id, OwnerULID: ownerULID, CreatedAt: ts}); err != nil {
			return err
		}
		for _, it := range items {
			itemID, err := ulid.New()
			if err != nil {
				return err
			}
			if err := q.CreateImportBatchItem(ctx, db.CreateImportBatchItemParams{
				ID: itemID, BatchID: id, Kind: it.Kind, Namespace: it.Namespace,
				GitHubOwner: it.GitHubOwner, GitHubRepo: it.GitHubRepo, OwnerAvatarURL: it.OwnerAvatarURL, OwnerGitHubID: it.OwnerGitHubID,
				InstallationID: it.InstallationID, SizeBytes: it.SizeBytes, CreatedAt: ts,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Batch{}, err
	}
	return s.Get(ctx, id)
}

// Get is a batch with its items.
func (s *Store) Get(ctx context.Context, id string) (Batch, error) {
	row, err := s.r.GetImportBatch(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Batch{}, ErrNotFound
	}
	if err != nil {
		return Batch{}, err
	}
	rows, err := s.r.ListImportBatchItems(ctx, id)
	if err != nil {
		return Batch{}, err
	}
	b := Batch{ID: row.ID, OwnerULID: row.OwnerULID, CreatedAt: parseTS(row.CreatedAt), Items: make([]Item, 0, len(rows))}
	for _, r := range rows {
		b.Items = append(b.Items, itemFromRow(r))
	}
	return b, nil
}

// Recent lists ownerULID's newest batches, items included, newest first.
func (s *Store) Recent(ctx context.Context, ownerULID string, limit int) ([]Batch, error) {
	rows, err := s.r.ListImportBatchesForOwner(ctx, db.ListImportBatchesForOwnerParams{OwnerULID: ownerULID, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]Batch, 0, len(rows))
	for _, r := range rows {
		b, err := s.Get(ctx, r.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// claim marks the next runnable item running. ok is false when none is.
//
// The claim runs in a transaction so that, once transactions are
// serializable (Postgres), the two worker slots claiming at once cannot
// both take the same item; the statement also re-checks the item is still
// queued, so a slot that lost the race claims nothing.
func (s *Store) claim(ctx context.Context, now time.Time) (Item, bool, error) {
	var row db.ImportBatchItem
	err := db.Tx(ctx, s.wd, func(q *db.Queries) error {
		var err error
		row, err = q.ClaimImportBatchItem(ctx, formatTS(now))
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Item{}, false, nil
	}
	if err != nil {
		return Item{}, false, err
	}
	return itemFromRow(row), true, nil
}

// finish records a running item's outcome.
func (s *Store) finish(ctx context.Context, id, status, code, msg, ns, name, backfill string, now time.Time) error {
	_, err := s.w.FinishImportBatchItem(ctx, db.FinishImportBatchItemParams{
		ID: id, Status: status, ErrorCode: code, ErrorMessage: msg,
		ResultNamespace: ns, ResultName: name, Backfill: backfill, FinishedAt: formatTS(now),
	})
	return err
}

func (s *Store) requeue(ctx context.Context, id, code, msg string, notBefore time.Time) error {
	_, err := s.w.RequeueImportBatchItem(ctx, db.RequeueImportBatchItemParams{
		ID: id, NotBefore: formatTS(notBefore), ErrorCode: code, ErrorMessage: msg,
	})
	return err
}

// failOrg fails a running org item and the queued repos waiting on it in one
// transaction. Two separate writes would leave a moment where the org is
// failed but its repos are still queued, and the claim query, which holds
// repos back only while their org is queued or running, would hand one to
// the other worker slot.
func (s *Store) failOrg(ctx context.Context, org Item, code, msg, waitingMsg string, now time.Time) error {
	ts := formatTS(now)
	return db.Tx(ctx, s.wd, func(q *db.Queries) error {
		if _, err := q.FinishImportBatchItem(ctx, db.FinishImportBatchItemParams{
			ID: org.ID, Status: StatusFailed, ErrorCode: code, ErrorMessage: msg,
			Backfill: BackfillNone, FinishedAt: ts,
		}); err != nil {
			return err
		}
		_, err := q.FailWaitingImportBatchItems(ctx, db.FailWaitingImportBatchItemsParams{
			BatchID: org.BatchID, Namespace: org.Namespace, ErrorCode: code, ErrorMessage: waitingMsg, FinishedAt: ts,
		})
		return err
	})
}

// resetRunning requeues what a stopped process left running.
func (s *Store) resetRunning(ctx context.Context) (int64, error) {
	n, err := s.w.ResetRunningImportBatchItems(ctx)
	if err != nil {
		return 0, err
	}
	_, err = s.w.ResetRunningImportBackfills(ctx)
	return n, err
}

// CancelQueued cancels one queued item of batchID; false when it was not
// queued.
func (s *Store) CancelQueued(ctx context.Context, batchID, itemID string, now time.Time) (bool, error) {
	n, err := s.w.CancelQueuedImportBatchItem(ctx, db.CancelQueuedImportBatchItemParams{ID: itemID, BatchID: batchID, FinishedAt: formatTS(now)})
	return n > 0, err
}

// CancelAllQueued cancels every queued item of batchID.
func (s *Store) CancelAllQueued(ctx context.Context, batchID string, now time.Time) (int64, error) {
	return s.w.CancelQueuedImportBatchItems(ctx, db.CancelQueuedImportBatchItemsParams{BatchID: batchID, FinishedAt: formatTS(now)})
}

// Retry requeues one failed or canceled item of batchID; false when it was
// neither.
func (s *Store) Retry(ctx context.Context, batchID, itemID string) (bool, error) {
	n, err := s.w.RetryImportBatchItem(ctx, db.RetryImportBatchItemParams{ID: itemID, BatchID: batchID})
	return n > 0, err
}

// RetryFailed requeues every failed item of batchID.
func (s *Store) RetryFailed(ctx context.Context, batchID string) (int64, error) {
	return s.w.RetryFailedImportBatchItems(ctx, batchID)
}

// claimBackfill marks the longest-waiting queued backfill running, in a
// transaction like claim.
func (s *Store) claimBackfill(ctx context.Context) (Item, bool, error) {
	var row db.ImportBatchItem
	err := db.Tx(ctx, s.wd, func(q *db.Queries) error {
		var err error
		row, err = q.ClaimImportBackfill(ctx)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Item{}, false, nil
	}
	if err != nil {
		return Item{}, false, err
	}
	return itemFromRow(row), true, nil
}

func (s *Store) setBackfill(ctx context.Context, id, state string) error {
	return s.w.SetImportBackfill(ctx, db.SetImportBackfillParams{ID: id, Backfill: state})
}
