package adminstate

import (
	"context"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// UserRepo is one repo a user can reach, with their effective role on it.
type UserRepo struct {
	Namespace  string `json:"namespace"`
	Name       string `json:"name"`
	Visibility string `json:"visibility"`
	// Role is "owner", "write" or "read".
	Role string `json:"role"`
}

// userRepos lists every repo the user reaches by a name of their own (the
// repos they own, the ones granted to them, and their orgs' repos), sorted
// by namespace and name, once each. The role is the access policy's
// (authz): owner where it gives admin, write where it gives write, else
// read. The site admin flag is left out, so an admin's list shows the
// access the account holds without it.
func userRepos(ctx context.Context, q *db.Queries, userULID string) ([]UserRepo, error) {
	rows, err := q.ListReposReachableByUser(ctx, userULID)
	if err != nil {
		return nil, fmt.Errorf("list reachable repos: %w", err)
	}
	u := &users.User{ULID: userULID, OrgMemberships: map[string]string{}}
	for _, row := range rows {
		if row.OrgRole != "" {
			u.OrgMemberships[row.Namespace] = row.OrgRole
		}
	}
	out := make([]UserRepo, 0, len(rows))
	for _, row := range rows {
		rec := &registry.Repo{
			Namespace: row.Namespace, Name: row.Name, OwnerULID: row.OwnerULID,
			Visibility: registry.Visibility(row.Visibility),
		}
		if userULID != rec.OwnerULID {
			switch registry.Role(row.GrantRole) {
			case registry.RoleOwner:
				rec.OwnerCollabs = []string{userULID}
			case registry.RoleWrite:
				rec.WriteCollabs = []string{userULID}
			case registry.RoleRead:
				rec.ReadCollabs = []string{userULID}
			}
		}
		role := "read"
		switch {
		case authz.CanAdmin(u, rec):
			role = "owner"
		case authz.CanWrite(u, rec):
			role = "write"
		}
		out = append(out, UserRepo{Namespace: row.Namespace, Name: row.Name, Visibility: row.Visibility, Role: role})
	}
	return out, nil
}
