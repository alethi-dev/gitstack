// Package cla keeps contributors' agreements to a repo's contributor license
// agreement. An agreement names the account, the repo and the blob of the CLA
// file on the base branch the contributor agreed to, so editing the CLA asks
// everyone again. It lives in the app database (cla_agreements) and goes with the repo.
package cla

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// Store reads and writes agreements. A nil Store holds none.
type Store struct {
	q *db.Queries
}

// New returns a Store over the app database.
func New(sqlDB *sql.DB) *Store { return &Store{q: db.New(sqlDB)} }

// Agree records userULID agreeing to blob, the CLA file of ns/name.
// Agreeing twice keeps the first record.
func (s *Store) Agree(ctx context.Context, ns, name, userULID, blob string) error {
	if s == nil {
		return errors.New("cla: no agreement store")
	}
	return s.q.InsertCLAAgreement(ctx, db.InsertCLAAgreementParams{Namespace: ns, Name: name, UserULID: userULID, BlobSha: blob,
		AgreedAt: time.Now().UTC().Format(time.RFC3339)})
}

// Agreed reports whether userULID agreed to blob, the CLA file of ns/name.
func (s *Store) Agreed(ctx context.Context, ns, name, userULID, blob string) (bool, error) {
	if s == nil || userULID == "" || blob == "" {
		return false, nil
	}
	_, err := s.q.GetCLAAgreement(ctx, db.GetCLAAgreementParams{Namespace: ns, Name: name, UserULID: userULID, BlobSha: blob})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// ForgetUser deletes userULID's agreements, with their account.
func (s *Store) ForgetUser(ctx context.Context, userULID string) error {
	if s == nil {
		return nil
	}
	return s.q.DeleteCLAAgreementsForUser(ctx, userULID)
}
