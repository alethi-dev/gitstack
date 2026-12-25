package registry

import (
	"context"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
)

// Repo grants (repo_grants) are who may read, write, or own a repo beyond
// its recorded owner and its org's members. They are part of the record:
// Get, ByGitHubRepoID and List fill OwnerCollabs, WriteCollabs and
// ReadCollabs from them, so every reader sees the same grants with no extra
// step. A grant changes only through SetGrant and RemoveGrant, and takes
// effect on the next read.

// ValidRole reports whether role is a grantable repo role.
func ValidRole(role Role) bool {
	return role == RoleOwner || role == RoleWrite || role == RoleRead
}

// SetGrant gives userULID role on ns/name, replacing any role they held.
// by is the acting user's ULID, kept for the record. The repo's recorded
// owner already holds everything and is refused (ErrOwnerGrant).
func (s *PostgresStore) SetGrant(ctx context.Context, ns, name, userULID string, role Role, by string) error {
	if !ValidRole(role) {
		return ErrInvalidRole
	}
	rec, ok := s.Get(ctx, ns, name)
	if !ok {
		return ErrNotFound
	}
	if userULID == rec.OwnerULID {
		return ErrOwnerGrant
	}
	return s.qw.UpsertRepoGrant(ctx, db.UpsertRepoGrantParams{
		Namespace: ns, Name: name, UserULID: userULID, Role: string(role),
		CreatedAt: time.Now().UTC().Format(time.RFC3339), CreatedBy: by,
	})
}

// RemoveGrant drops userULID's grant on ns/name. false means they held none.
func (s *PostgresStore) RemoveGrant(ctx context.Context, ns, name, userULID string) (bool, error) {
	n, err := s.qw.DeleteRepoGrant(ctx, db.DeleteRepoGrantParams{
		Namespace: ns, Name: name, UserULID: userULID,
	})
	return n > 0, err
}

// allGrants returns every repo's grants keyed "ns/name". A failed read
// returns none and is logged, as withGrants.
func (s *PostgresStore) allGrants(ctx context.Context) map[string][]db.ListAllRepoGrantsRow {
	rows, err := s.q.ListAllRepoGrants(ctx)
	if err != nil {
		log.Error("registry store: list all repo grants", "err", err)
		return nil
	}
	out := map[string][]db.ListAllRepoGrantsRow{}
	for _, g := range rows {
		k := g.Namespace + "/" + g.Name
		out[k] = append(out[k], g)
	}
	return out
}

func addGrant(rec *Repo, userULID string, role Role) {
	if userULID == rec.OwnerULID {
		return
	}
	switch role {
	case RoleOwner:
		rec.OwnerCollabs = append(rec.OwnerCollabs, userULID)
	case RoleWrite:
		rec.WriteCollabs = append(rec.WriteCollabs, userULID)
	case RoleRead:
		rec.ReadCollabs = append(rec.ReadCollabs, userULID)
	}
}

// GrantRole is userULID's granted role on rec, or "" for none. The
// recorded owner holds no grant.
func (r Repo) GrantRole(userULID string) Role {
	for _, g := range []struct {
		ulids []string
		role  Role
	}{{r.OwnerCollabs, RoleOwner}, {r.WriteCollabs, RoleWrite}, {r.ReadCollabs, RoleRead}} {
		for _, u := range g.ulids {
			if u == userULID {
				return g.role
			}
		}
	}
	return ""
}
