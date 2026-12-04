// Package authz contains the pure-function repo access policy.
package authz

import (
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Perm is a coarse permission level (read < write < admin), plus the
// lane push, which sits beside the ladder rather than on it.
type Perm int

const (
	PermRead  Perm = 1
	PermWrite Perm = 2
	PermAdmin Perm = 3
	// PermLanePush admits a push that may write only lanes: a signed-in
	// user who can read a public repo may push stacks into their own lane
	// (refs/lanes/<their ulid>/*), and a writer anything. It gates
	// receive-pack; pre-receive (gitcallbacks.AuthorizePush) decides which
	// refs a pusher without write may touch.
	PermLanePush Perm = 4
)

func CanRead(u *users.User, r *registry.Repo) bool {
	if r == nil {
		return false
	}
	if r.Visibility == registry.VisibilityPublic {
		return true
	}
	if u == nil {
		return false
	}
	if u.IsAdmin || u.ULID == r.OwnerULID || containsULID(r.OwnerCollabs, u.ULID) {
		return true
	}
	return containsULID(r.WriteCollabs, u.ULID) ||
		containsULID(r.ReadCollabs, u.ULID) ||
		isOrgMember(u, r)
}

func CanWrite(u *users.User, r *registry.Repo) bool {
	if u == nil || r == nil {
		return false
	}
	if u.IsAdmin || u.ULID == r.OwnerULID || containsULID(r.OwnerCollabs, u.ULID) {
		return true
	}
	return containsULID(r.WriteCollabs, u.ULID) || isOrgMember(u, r)
}

func CanAdmin(u *users.User, r *registry.Repo) bool {
	if u == nil || r == nil {
		return false
	}
	return u.IsAdmin || u.ULID == r.OwnerULID || containsULID(r.OwnerCollabs, u.ULID) ||
		isOrgAdmin(u, r)
}

// CanLanePush reports whether u may push into their own lane on r: signed in,
// and r is public. Private repos have no lanes.
func CanLanePush(u *users.User, r *registry.Repo) bool {
	return u != nil && r != nil && r.Visibility == registry.VisibilityPublic
}

// Allows dispatches the appropriate Can* check. PermLanePush admits a
// writer too: receive-pack serves both.
func Allows(p Perm, u *users.User, r *registry.Repo) bool {
	switch p {
	case PermRead:
		return CanRead(u, r)
	case PermWrite:
		return CanWrite(u, r)
	case PermAdmin:
		return CanAdmin(u, r)
	case PermLanePush:
		return CanWrite(u, r) || CanLanePush(u, r)
	}
	return false
}

func containsULID(s []string, target string) bool {
	for _, x := range s {
		if x == target {
			return true
		}
	}
	return false
}

// orgRole is u's role in the org namespace that owns r, or "" when r's
// namespace is not an org the user belongs to. Repo→org association is by
// namespace: OrgMemberships only ever holds org handles, and org and user
// handle spaces cannot collide: namespace.EnsureOrg rejects an org taking a
// user handle, and users.handleTaken rejects a user taking an org handle. So
// a personal namespace can never match.
func orgRole(u *users.User, r *registry.Repo) string {
	if u == nil || r == nil {
		return ""
	}
	return u.OrgMemberships[r.Namespace]
}

// isOrgMember reports whether u holds any role in the org that owns r. Any
// membership grants read+write on the org's repos (the GitHub model).
// Membership is the ONLY org-derived grant: the transitional GitHub App
// installation fallback (sharesOrgInstallation) is gone now that
// installation sync populates org_members.
func isOrgMember(u *users.User, r *registry.Repo) bool {
	return orgRole(u, r) != ""
}

// isOrgAdmin reports whether u's org role also carries admin on the org's
// repos: only the stored owner/admin roles do.
func isOrgAdmin(u *users.User, r *registry.Repo) bool {
	switch orgRole(u, r) {
	case registry.OrgRoleOwner, registry.OrgRoleAdmin:
		return true
	}
	return false
}
