package registry

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
)

// OrgMemberSQLiteStore is the SQLite-backed OrgMemberStore.
type OrgMemberSQLiteStore struct {
	q   *db.Queries // reads (read pool)
	qw  *db.Queries // writes (write pool)
	wdb *sql.DB     // write pool, for the writes that pair a removal record with the row change
}

// NewOrgMemberSQLiteStore binds one handle for both reads and writes.
func NewOrgMemberSQLiteStore(sqlDB *sql.DB) *OrgMemberSQLiteStore {
	return NewOrgMemberSQLiteStoreRW(sqlDB, sqlDB)
}

// NewOrgMemberSQLiteStoreRW splits reads onto readDB and writes onto writeDB.
func NewOrgMemberSQLiteStoreRW(readDB, writeDB *sql.DB) *OrgMemberSQLiteStore {
	return &OrgMemberSQLiteStore{q: db.New(readDB), qw: db.New(writeDB), wdb: writeDB}
}

func orgMemberFromRow(r db.OrgMember) OrgMember {
	return OrgMember{
		OrgHandle: r.OrgHandle, UserULID: r.UserULID,
		Role: r.Role, CreatedAt: r.CreatedAt, Source: r.Source,
	}
}

// Upsert runs in a transaction so that, once transactions are serializable
// (Postgres), a sync racing RemoveGuarded either sees the removal record or
// conflicts with it and retries. A plain statement would not see the
// removal's uncommitted record, wait on the deleted row, and insert it back.
func (s *OrgMemberSQLiteStore) Upsert(ctx context.Context, m OrgMember) error {
	return db.Tx(ctx, s.wdb, func(q *db.Queries) error {
		return q.UpsertOrgMember(ctx, db.UpsertOrgMemberParams{
			OrgHandle: strings.ToLower(m.OrgHandle), UserULID: m.UserULID,
			Role: m.Role, CreatedAt: m.CreatedAt,
		})
	})
}

func (s *OrgMemberSQLiteStore) SeedOwner(ctx context.Context, orgHandle, userULID, createdAt string) error {
	return s.qw.SeedOrgOwner(ctx, db.SeedOrgOwnerParams{
		OrgHandle: strings.ToLower(orgHandle), UserULID: userULID, CreatedAt: createdAt,
	})
}

// Insert is the explicit add, so in the same transaction it clears any
// removal on record: an owner or admin re-adding a user is what lifts a
// removal, and automatic sync may maintain the row from then on.
func (s *OrgMemberSQLiteStore) Insert(ctx context.Context, m OrgMember) (bool, error) {
	org := strings.ToLower(m.OrgHandle)
	var inserted bool
	err := db.Tx(ctx, s.wdb, func(q *db.Queries) error {
		// A retried transaction runs this again: start from no answer.
		inserted = false
		n, err := q.InsertOrgMember(ctx, db.InsertOrgMemberParams{
			OrgHandle: org, UserULID: m.UserULID,
			Role: m.Role, CreatedAt: m.CreatedAt,
		})
		if err != nil || n == 0 {
			return err
		}
		inserted = true
		return q.ClearOrgMemberRemoval(ctx, db.ClearOrgMemberRemovalParams{
			OrgHandle: org, UserULID: m.UserULID,
		})
	})
	if err != nil {
		return false, err
	}
	return inserted, nil
}

// boolToInt64 encodes a Go bool for the guarded statements, which take the
// actor-is-owner flag as an integer compared against 1 (sqlite has no BOOLEAN).
func boolToInt64(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// SetRoleGuarded runs its guarded statement in a transaction: the owner
// count in its guard is only safe while no other demotion can commit
// between that count and the write, which a single SQLite writer gives
// today and a serializable transaction gives on Postgres. Two owners
// demoting each other at once must not leave the org with none.
func (s *OrgMemberSQLiteStore) SetRoleGuarded(ctx context.Context, orgHandle, userULID, role string, actorIsOwner bool) (bool, error) {
	var n int64
	err := db.Tx(ctx, s.wdb, func(q *db.Queries) error {
		var err error
		n, err = q.SetOrgMemberRoleGuarded(ctx, db.SetOrgMemberRoleGuardedParams{
			Role: role, OrgHandle: strings.ToLower(orgHandle), UserULID: userULID,
			ActorIsOwner: boolToInt64(actorIsOwner),
		})
		return err
	})
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// RemoveGuarded records the removal in the same transaction as the delete,
// so automatic sync can never observe the row gone without the record that
// keeps it from coming back, and hands the person's org repos on
// (HandOffOrgRepos) so no repo keeps a recorded owner outside the org. The
// guarded delete counts owners like SetRoleGuarded, in the same transaction.
func (s *OrgMemberSQLiteStore) RemoveGuarded(ctx context.Context, orgHandle, userULID string, actorIsOwner bool) (bool, error) {
	org := strings.ToLower(orgHandle)
	var removed bool
	err := db.Tx(ctx, s.wdb, func(q *db.Queries) error {
		// A retried transaction runs this again: start from no answer.
		removed = false
		n, err := q.DeleteOrgMemberGuarded(ctx, db.DeleteOrgMemberGuardedParams{
			OrgHandle: org, UserULID: userULID,
			ActorIsOwner: boolToInt64(actorIsOwner),
		})
		if err != nil || n == 0 {
			return err
		}
		removed = true
		if err := q.RecordOrgMemberRemoval(ctx, db.RecordOrgMemberRemovalParams{
			OrgHandle: org, UserULID: userULID,
			RemovedAt: time.Now().UTC().Format(time.RFC3339),
		}); err != nil {
			return err
		}
		return q.HandOffOrgRepos(ctx, db.HandOffOrgReposParams{
			OrgHandle: org, UserULID: userULID,
		})
	})
	if err != nil {
		return false, err
	}
	return removed, nil
}

// Remove deletes the row and hands the person's org repos on, like
// RemoveGuarded, but records no removal.
func (s *OrgMemberSQLiteStore) Remove(ctx context.Context, orgHandle, userULID string) error {
	org := strings.ToLower(orgHandle)
	return db.Tx(ctx, s.wdb, func(q *db.Queries) error {
		if err := q.DeleteOrgMember(ctx, db.DeleteOrgMemberParams{
			OrgHandle: org, UserULID: userULID,
		}); err != nil {
			return err
		}
		return q.HandOffOrgRepos(ctx, db.HandOffOrgReposParams{
			OrgHandle: org, UserULID: userULID,
		})
	})
}

// RemoveGitHubSourced deletes a GitHub row and hands the person's org repos
// on in one transaction, as Remove does, and records no removal.
func (s *OrgMemberSQLiteStore) RemoveGitHubSourced(ctx context.Context, orgHandle, userULID string) (bool, error) {
	org := strings.ToLower(orgHandle)
	var removed bool
	err := db.Tx(ctx, s.wdb, func(q *db.Queries) error {
		// A retried transaction runs this again: start from no answer.
		removed = false
		n, err := q.DeleteGitHubOrgMember(ctx, db.DeleteGitHubOrgMemberParams{
			OrgHandle: org, UserULID: userULID,
		})
		if err != nil || n == 0 {
			return err
		}
		removed = true
		return q.HandOffOrgRepos(ctx, db.HandOffOrgReposParams{
			OrgHandle: org, UserULID: userULID,
		})
	})
	if err != nil {
		return false, err
	}
	return removed, nil
}

func (s *OrgMemberSQLiteStore) GitHubSourced(ctx context.Context, userULID string) ([]OrgMember, error) {
	rows, err := s.q.ListGitHubOrgMembers(ctx, userULID)
	if err != nil {
		return nil, err
	}
	out := make([]OrgMember, 0, len(rows))
	for _, r := range rows {
		out = append(out, orgMemberFromRow(r))
	}
	return out, nil
}

func (s *OrgMemberSQLiteStore) Get(ctx context.Context, orgHandle, userULID string) (*OrgMember, bool) {
	row, err := s.q.GetOrgMember(ctx, db.GetOrgMemberParams{
		OrgHandle: strings.ToLower(orgHandle), UserULID: userULID,
	})
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Error("orgmember store: get", "err", err)
		}
		return nil, false
	}
	m := orgMemberFromRow(row)
	return &m, true
}

func (s *OrgMemberSQLiteStore) RemovalOnRecord(ctx context.Context, orgHandle, userULID string) (bool, error) {
	return s.q.OrgMemberRemovalExists(ctx, db.OrgMemberRemovalExistsParams{
		OrgHandle: strings.ToLower(orgHandle), UserULID: userULID,
	})
}

func (s *OrgMemberSQLiteStore) ListByOrg(ctx context.Context, orgHandle string) []OrgMember {
	rows, err := s.q.ListOrgMembers(ctx, strings.ToLower(orgHandle))
	if err != nil {
		log.Error("orgmember store: list by org", "err", err)
		return []OrgMember{}
	}
	out := make([]OrgMember, 0, len(rows))
	for _, r := range rows {
		out = append(out, orgMemberFromRow(r))
	}
	return out
}

func (s *OrgMemberSQLiteStore) OrgHandlesFor(ctx context.Context, userULID string) []string {
	handles, err := s.q.ListOrgHandlesForUser(ctx, userULID)
	if err != nil {
		log.Error("orgmember store: org handles for user", "err", err)
		return []string{}
	}
	return handles
}

func (s *OrgMemberSQLiteStore) CountOwners(ctx context.Context, orgHandle string) (int, error) {
	n, err := s.q.CountOrgOwners(ctx, strings.ToLower(orgHandle))
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

func (s *OrgMemberSQLiteStore) MembershipsFor(ctx context.Context, userULID string) map[string]string {
	rows, err := s.q.ListOrgMembershipsForUser(ctx, userULID)
	if err != nil {
		log.Error("orgmember store: memberships for user", "err", err)
		return nil
	}
	if len(rows) == 0 {
		return nil
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.OrgHandle] = r.Role
	}
	return out
}

func (s *OrgMemberSQLiteStore) CountByOrg(ctx context.Context, orgHandle string) (int, error) {
	n, err := s.q.CountOrgMembers(ctx, strings.ToLower(orgHandle))
	if err != nil {
		return 0, err
	}
	return int(n), nil
}
