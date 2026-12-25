package registry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
)

// OrgNamespacePostgresStore is the OrgNamespaceStore in Postgres.
type OrgNamespacePostgresStore struct {
	q   *db.Queries // reads (read pool)
	qw  *db.Queries // writes (write pool)
	wdb *sql.DB
}

// NewOrgNamespacePostgresStore binds one handle for both reads and writes.
func NewOrgNamespacePostgresStore(sqlDB *sql.DB) *OrgNamespacePostgresStore {
	return NewOrgNamespacePostgresStoreRW(sqlDB, sqlDB)
}

// NewOrgNamespacePostgresStoreRW splits reads onto readDB and writes onto writeDB.
func NewOrgNamespacePostgresStoreRW(readDB, writeDB *sql.DB) *OrgNamespacePostgresStore {
	return &OrgNamespacePostgresStore{q: db.New(readDB), qw: db.New(writeDB), wdb: writeDB}
}

func orgNamespaceFromRow(r db.OrgNamespace) OrgNamespace {
	return OrgNamespace{
		Handle: r.Handle, GitHubOwner: r.GitHubOwner, GitHubID: r.GitHubID,
		InstallationID: r.InstallationID, DisplayName: r.DisplayName,
		AvatarURL: r.AvatarURL, CreatedByULID: r.CreatedByULID, CreatedAt: r.CreatedAt,
	}
}

func (s *OrgNamespacePostgresStore) ByHandle(ctx context.Context, handle string) (*OrgNamespace, bool) {
	row, err := s.q.GetOrgNamespaceByHandle(ctx, strings.ToLower(handle))
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Error("orgnamespace store: by handle", "err", err)
		}
		return nil, false
	}
	n := orgNamespaceFromRow(row)
	return &n, true
}

// handleKindOrg is an org's kind in the handles table, which holds user and
// org handles in one namespace (migration 00046).
const handleKindOrg = "org"

// Add inserts the org and claims its handle in one transaction. An org that
// already exists fails the insert as before; a handle a user holds fails
// the claim with ErrHandleTaken, which the database enforces however many
// writers race.
func (s *OrgNamespacePostgresStore) Add(ctx context.Context, n OrgNamespace) error {
	h := strings.ToLower(n.Handle)
	return db.Tx(ctx, s.wdb, func(q *db.Queries) error {
		if err := q.InsertOrgNamespace(ctx, db.InsertOrgNamespaceParams{
			Handle: h, GitHubOwner: n.GitHubOwner, GitHubID: n.GitHubID,
			InstallationID: n.InstallationID, DisplayName: n.DisplayName, AvatarURL: n.AvatarURL,
			CreatedByULID: n.CreatedByULID, CreatedAt: n.CreatedAt,
		}); err != nil {
			return err
		}
		err := q.ClaimHandle(ctx, db.ClaimHandleParams{Handle: h, Kind: handleKindOrg})
		if db.IsUniqueViolation(err) {
			return fmt.Errorf("%w: %q", ErrHandleTaken, h)
		}
		return err
	})
}

// FillGitHubProfile records the org's GitHub avatar and id where they are
// still unset, never overwriting one that is set. It reports whether
// anything changed. Orgs created before GitStack passed them get them the
// next time GitHub shows the org to a member.
func (s *OrgNamespacePostgresStore) FillGitHubProfile(ctx context.Context, handle, avatarURL string, githubID int64) (bool, error) {
	n, err := s.qw.FillOrgNamespaceGitHubProfile(ctx, db.FillOrgNamespaceGitHubProfileParams{
		Handle: strings.ToLower(handle), AvatarURL: avatarURL, GitHubID: githubID,
	})
	return n > 0, err
}

// SetGitHubOwner records the org's renamed GitHub login, guarded in the
// statement by the org's GitHub id (set, and githubID).
func (s *OrgNamespacePostgresStore) SetGitHubOwner(ctx context.Context, handle, login string, githubID int64) error {
	_, err := s.qw.SetOrgNamespaceGitHubOwner(ctx, db.SetOrgNamespaceGitHubOwnerParams{
		GitHubOwner: login, Handle: strings.ToLower(handle), GitHubID: githubID,
	})
	return err
}

func (s *OrgNamespacePostgresStore) All(ctx context.Context) []OrgNamespace {
	rows, err := s.q.ListOrgNamespaces(ctx)
	if err != nil {
		log.Error("orgnamespace store: list", "err", err)
		return []OrgNamespace{}
	}
	out := make([]OrgNamespace, 0, len(rows))
	for _, r := range rows {
		out = append(out, orgNamespaceFromRow(r))
	}
	return out
}

// Delete removes the org row with its membership and removal rows and frees
// its handle, in one transaction. The caller has already removed the org's
// repos and billing.
func (s *OrgNamespacePostgresStore) Delete(ctx context.Context, handle string) error {
	h := strings.ToLower(handle)
	return db.Tx(ctx, s.wdb, func(q *db.Queries) error {
		if err := q.DeleteOrgMemberRemovalsForOrg(ctx, h); err != nil {
			return err
		}
		if err := q.DeleteOrgMembersForOrg(ctx, h); err != nil {
			return err
		}
		if err := q.DeleteOrgNamespace(ctx, h); err != nil {
			return err
		}
		return q.ReleaseHandle(ctx, db.ReleaseHandleParams{Handle: h, Kind: handleKindOrg})
	})
}
