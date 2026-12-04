// Package members answers one question: how many distinct accounts can reach
// a namespace's PRIVATE repos? That count is the ACCESS seam of
// plans.Entitlements.MaxMembers ("10 members" means 10 accounts across the
// namespace, not 10 per repo).
package members

import (
	"context"
	"errors"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Counter computes namespace member sets. The zero value is usable and
// counts nothing; every dependency is optional so partially-wired servers
// and tests degrade to a smaller answer rather than panicking.
//
// A Counter is a value with no state of its own, so building one per call is
// as cheap as passing one around.
//
// THERE IS NO CACHE, DELIBERATELY (#237). One used to sit behind a Count
// method, but the surviving member path is NamespaceMembersWith, which
// bypasses a cache on purpose: it asks what the count WOULD be with a given
// repo record folded in, and a cache keyed on the namespace alone answers
// that wrong in both directions. The gates that remain are collaborator add
// and repo visibility flip, both human-rate; the rollup they share is one
// indexed registry read plus each repo's grant rows.
type Counter struct {
	// Repos supplies the namespace's repo rows. ListByNamespace is used, not
	// List: it is namespace-scoped (one indexed query) and it surfaces read
	// errors, which the fail-open policy below depends on.
	Repos registry.Store
	// Users finds the namespace's own user and filters site admins.
	Users users.Store
	// OrgMembers supplies org-membership-derived access. Personal namespaces
	// have no rows, so this contributes nothing there.
	OrgMembers registry.OrgMemberStore
}

// RepoUsers is the set of accounts with an explicit grant on rec: the owner
// plus every collaborator list.
func RepoUsers(rec *registry.Repo) map[string]struct{} {
	seen := map[string]struct{}{rec.OwnerULID: {}}
	for _, g := range [][]string{rec.OwnerCollabs, rec.WriteCollabs, rec.ReadCollabs} {
		for _, u := range g {
			seen[u] = struct{}{}
		}
	}
	delete(seen, "")
	return seen
}

// NamespaceMembers is the member set for ns:
//
//	{ns owner} ∪ (org members, if ns is an org with >=1 private repo)
//	           ∪ ⋃ over ns's PRIVATE repos: owner + all collab lists
//
// minus site admins. Notes on each part, because each is a decision:
//
//   - READERS CONSUME A SLOT. A reader can read private source, which is the
//     thing being sold; excluding them would make "move everyone to readers"
//     a one-line bypass of the cap.
//   - ORG MEMBERS COUNT WITHOUT ANY COLLAB ENTRY. authz.isOrgMember
//     (identity/authz/policy.go) grants read+write on every org private repo
//     purely from the membership row, so a count that walked only collab
//     lists would miss them entirely.
//   - ORG MEMBERS COUNT ONLY IF THE ORG HAS A PRIVATE REPO. A public-only org
//     sells no private access, and public participation must never consume a
//     member slot on any tier. seatQuotaExceeded still guards the org's own
//     add-member surface.
//   - PUBLIC REPOS NEVER COUNT. Enforced twice, both inside this function so
//     no call site can bypass it: the per-repo loop skips anything that is
//     not private, and the org-member block is gated on hasPrivate.
//   - SITE ADMINS NEVER COUNT. They are staff, not billable members, and
//     they reach every repo through authz's admin bypass rather than through
//     a grant — so they are filtered explicitly instead of being assumed
//     absent from the collab lists.
//
// FAIL OPEN: on error it returns the best-effort set it did build ALONGSIDE
// a joined error, and callers must read a non-nil error as "allow". A failed
// read must never be the reason a namespace loses writes; that matches
// httpapi's NamespaceWritable, which already fails open.
func (c Counter) NamespaceMembers(ctx context.Context, ns string) (map[string]struct{}, error) {
	return c.namespaceMembers(ctx, ns, nil)
}

// NamespaceMembersWith is NamespaceMembers with extra folded in AS IF IT WERE
// PRIVATE — including for the "org has a private repo" test. It exists for
// the go-private gate, where the repo being flipped is still public and would
// otherwise be skipped by the scan it is being checked against.
func (c Counter) NamespaceMembersWith(ctx context.Context, ns string, extra *registry.Repo) (map[string]struct{}, error) {
	return c.namespaceMembers(ctx, ns, extra)
}

func (c Counter) namespaceMembers(ctx context.Context, ns string, extra *registry.Repo) (map[string]struct{}, error) {
	set := make(map[string]struct{})
	var errs []error

	// The namespace owner always counts, exactly once. For a personal
	// namespace that is the handle's user; org handles are disjoint from user
	// handles (namespace.EnsureOrg refuses a collision), so this misses for an
	// org and the org's owner arrives through the membership rows instead.
	if c.Users != nil {
		if u, ok := c.Users.ByHandle(ctx, ns); ok {
			set[u.ULID] = struct{}{}
		}
	}

	var rows []registry.Repo
	if c.Repos != nil {
		var err error
		rows, err = c.Repos.ListByNamespace(ctx, ns)
		if err != nil {
			errs = append(errs, fmt.Errorf("list repos for %q: %w", ns, err))
		}
	}

	hasPrivate := false
	for i := range rows {
		rec := rows[i]
		if rec.Visibility != registry.VisibilityPrivate {
			continue
		}
		if extra != nil && rec.Namespace == extra.Namespace && rec.Name == extra.Name {
			continue // folded in below, from the caller's copy
		}
		hasPrivate = true
		for u := range RepoUsers(&rec) {
			set[u] = struct{}{}
		}
	}
	if extra != nil {
		hasPrivate = true
		for u := range RepoUsers(extra) {
			set[u] = struct{}{}
		}
	}

	if hasPrivate && c.OrgMembers != nil {
		for _, m := range c.OrgMembers.ListByOrg(ctx, ns) {
			if m.UserULID != "" {
				set[m.UserULID] = struct{}{}
			}
		}
	}

	c.dropSiteAdmins(ctx, set)
	return set, errors.Join(errs...)
}

// dropSiteAdmins removes staff accounts from the set. A ULID the users store
// does not know is left in place: an unresolvable member is more likely a
// stale grant than an admin, and dropping it would silently widen the cap.
func (c Counter) dropSiteAdmins(ctx context.Context, set map[string]struct{}) {
	if c.Users == nil {
		return
	}
	for ulid := range set {
		if u, ok := c.Users.ByULID(ctx, ulid); ok && u.IsAdmin {
			delete(set, ulid)
		}
	}
}
