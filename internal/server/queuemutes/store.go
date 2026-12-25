// Package queuemutes stores the repos each person keeps out of their queue.
// A mute is one person's own: it changes nothing for anyone else and
// nothing about the repo. It names the repo by its stable id, so a rename
// keeps it, and deleting the repo or the user drops it. Whether a person
// may mute a repo is the caller's to decide.
package queuemutes

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// Store is the muted repos in the app database.
type Store struct {
	read  *db.Queries
	write *db.Queries
}

// NewStore wraps one app database handle for reads and writes.
func NewStore(sqlDB *sql.DB) *Store {
	return NewStoreRW(sqlDB, sqlDB)
}

// NewStoreRW splits reads onto readDB and writes onto writeDB.
func NewStoreRW(readDB, writeDB *sql.DB) *Store {
	return &Store{read: db.New(readDB), write: db.New(writeDB)}
}

// List returns the ids of the repos userULID muted; none is an empty list.
func (s *Store) List(ctx context.Context, userULID string) ([]string, error) {
	ids, err := s.read.ListQueueMutedRepos(ctx, userULID)
	if err != nil {
		return nil, fmt.Errorf("queuemutes: list %s: %w", userULID, err)
	}
	return ids, nil
}

// Mute keeps repoID out of userULID's queue. Muting it again does nothing.
func (s *Store) Mute(ctx context.Context, userULID, repoID string) error {
	if err := s.write.AddQueueMutedRepo(ctx, db.AddQueueMutedRepoParams{UserULID: userULID, RepoID: repoID}); err != nil {
		return fmt.Errorf("queuemutes: mute %s for %s: %w", repoID, userULID, err)
	}
	return nil
}

// Unmute lets repoID back into userULID's queue. A repo that is not muted
// is left as it is.
func (s *Store) Unmute(ctx context.Context, userULID, repoID string) error {
	if err := s.write.DeleteQueueMutedRepo(ctx, db.DeleteQueueMutedRepoParams{UserULID: userULID, RepoID: repoID}); err != nil {
		return fmt.Errorf("queuemutes: unmute %s for %s: %w", repoID, userULID, err)
	}
	return nil
}
