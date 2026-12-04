// Package reposizes keeps the latest on-disk size the git side reported for
// each repo (#303). The git side measures a repo after every operation that
// changes its size and publishes a gitserver.RepoSize event; the app records
// it here, and storage quota sums these rows instead of walking every repo
// folder in a namespace on each push (account/storage).
//
// A repo with no row has not been reported yet (a repo that predates this
// table, until the startup backfill reaches it). Readers fall back to
// measuring such a repo on disk, so a missing row never changes a number.
package reposizes

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// Store is the table of reported sizes in the app database (Postgres).
type Store struct {
	q  *db.Queries // reads (read pool)
	qw *db.Queries // writes (write pool)
}

// New binds one handle for reads and writes (tests and single-pool callers).
func New(sqlDB *sql.DB) *Store { return NewRW(sqlDB, sqlDB) }

// NewRW splits reads onto readDB and writes onto writeDB, like the other
// stores production builds over the read pool and the single writer.
func NewRW(readDB, writeDB *sql.DB) *Store {
	return &Store{q: db.New(readDB), qw: db.New(writeDB)}
}

// Record stores bytes as ns/name's size, measured starting at measuredAt.
// The latest report wins: the git side publishes a repo's reports in the
// order it measured them.
func (s *Store) Record(ctx context.Context, ns, name string, bytes int64, measuredAt time.Time) error {
	return s.qw.UpsertRepoSize(ctx, db.UpsertRepoSizeParams{
		Namespace: ns, Name: name, Bytes: bytes, MeasuredAt: measuredAt.UnixNano(),
	})
}

// Forget drops ns/name's row, for a repo the git side deleted.
func (s *Store) Forget(ctx context.Context, ns, name string) error {
	return s.qw.DeleteRepoSize(ctx, db.DeleteRepoSizeParams{Namespace: ns, Name: name})
}

// RepoSize is ns/name's reported size. ok is false when the git side has
// never reported it.
func (s *Store) RepoSize(ctx context.Context, ns, name string) (bytes int64, ok bool, err error) {
	n, err := s.q.GetRepoSize(ctx, db.GetRepoSizeParams{Namespace: ns, Name: name})
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return n, true, nil
}

// NamespaceSizes maps each reported repo in ns to its size. Repos never
// reported are absent.
func (s *Store) NamespaceSizes(ctx context.Context, ns string) (map[string]int64, error) {
	rows, err := s.q.ListRepoSizesByNamespace(ctx, ns)
	if err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(rows))
	for _, r := range rows {
		out[r.Name] = r.Bytes
	}
	return out, nil
}

// Repo names one registered repo.
type Repo struct {
	ID        string
	Namespace string
	Name      string
}

// RepoID names the repo to the git side.
func (r Repo) RepoID() gitserver.RepoID {
	return gitserver.RepoIDFor(r.ID, r.Namespace, r.Name)
}

// Unreported lists the registered repos the git side has never reported,
// for the startup backfill.
func (s *Store) Unreported(ctx context.Context) ([]Repo, error) {
	rows, err := s.q.ListReposWithoutSize(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Repo, len(rows))
	for i, r := range rows {
		out[i] = Repo{ID: r.ID, Namespace: r.Namespace, Name: r.Name}
	}
	return out, nil
}
