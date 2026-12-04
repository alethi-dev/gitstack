// Package pins stores each namespace's pinned repositories: the repos its
// home shows first, in the order its owner chose. A pin names the repo by
// its stable id, so a rename keeps it, and the table cascades from repos,
// so deleting a repo drops its pins. Which repos a namespace may pin, and
// who may change them, is the caller's to decide; the store only keeps a
// list within Max with no repo twice.
package pins

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// Max is how many repos a namespace may pin.
const Max = 6

var (
	// ErrTooMany reports a list longer than Max.
	ErrTooMany = errors.New("pins: too many repositories")
	// ErrDuplicate reports a repo named twice, or an empty id.
	ErrDuplicate = errors.New("pins: repository listed twice")
)

// Store is the pinned-repo lists in the app database.
type Store struct {
	q       *db.Queries // reads (read pool)
	writeDB *sql.DB     // the write pool, for transactions
}

// NewStore wraps one app database handle for reads and writes.
func NewStore(sqlDB *sql.DB) *Store {
	return NewStoreRW(sqlDB, sqlDB)
}

// NewStoreRW splits reads onto readDB and writes onto writeDB.
func NewStoreRW(readDB, writeDB *sql.DB) *Store {
	return &Store{q: db.New(readDB), writeDB: writeDB}
}

// List returns ns's pinned repo ids in pin order; none is an empty list.
func (s *Store) List(ctx context.Context, ns string) ([]string, error) {
	ids, err := s.q.ListNamespacePins(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("pins: list %s: %w", ns, err)
	}
	return ids, nil
}

// Set replaces ns's pins with repoIDs, in that order. An empty list clears
// them. Every id must name an existing repo; one that does not fails the
// whole write (the foreign key) and leaves the old list in place.
func (s *Store) Set(ctx context.Context, ns string, repoIDs []string, now time.Time) error {
	if len(repoIDs) > Max {
		return ErrTooMany
	}
	seen := make(map[string]bool, len(repoIDs))
	for _, id := range repoIDs {
		if id == "" || seen[id] {
			return ErrDuplicate
		}
		seen[id] = true
	}
	at := now.UTC().Format(time.RFC3339)
	err := db.Tx(ctx, s.writeDB, func(q *db.Queries) error {
		if err := q.DeleteNamespacePins(ctx, ns); err != nil {
			return err
		}
		for i, id := range repoIDs {
			if err := q.InsertNamespacePin(ctx, db.InsertNamespacePinParams{
				Namespace: ns, Position: int64(i), RepoID: id, CreatedAt: at,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("pins: set %s: %w", ns, err)
	}
	return nil
}
