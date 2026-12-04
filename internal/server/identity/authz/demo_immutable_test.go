package authz_test

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// TestDemoRepoImmutable proves that the demo/acme-pay demo repository is
// immutable to the public and to ordinary signed-in users.
//
// The repo is PUBLIC and owned by the login-less "demo" system user.  Because
// the owner has no login session, anonymous callers and unrelated signed-in
// users are always denied write access. This test enumerates those cases:
//  1. Anonymous caller (nil user) — gateRepoWrite redirects to /login.
//  2. Authenticated unrelated non-admin user — gateRepoWrite returns 403.
//
// INTENTIONAL EXCEPTION: site admins (IsAdmin=true) retain write access by
// design. authz.CanWrite grants admins unconditional write to any repo so that
// operators can correct seeding issues or inspect state. This is an operator
// capability, not a visitor capability. The demo namespace write-gate guard
// does NOT block admins — coupling the authz policy to the demo namespace
// would be the wrong abstraction.
//
// If either public-path assertion fails here, a write-guard must be added to
// gate.go / gateRepoWrite before the repo can be considered immutable.
func TestDemoRepoImmutable(t *testing.T) {
	// Construct the demo repo record exactly as demoseed.ensureRepo does:
	// PUBLIC, owned by the login-less demo ULID, no write/owner collaborators.
	demoRepo := &registry.Repo{
		ID:           repotest.ID(demoseed.Namespace, demoseed.Name),
		Namespace:    demoseed.Namespace,
		Name:         demoseed.Name,
		OwnerULID:    demoseed.AuthorULID,
		Visibility:   registry.VisibilityPublic,
		WriteCollabs: nil,
		OwnerCollabs: nil,
		ReadCollabs:  nil,
	}

	t.Run("anonymous_caller_cannot_write", func(t *testing.T) {
		if authz.CanWrite(nil, demoRepo) {
			t.Error("CanWrite(nil, demoRepo) = true; anonymous callers must not write the demo repo")
		}
	})

	t.Run("unrelated_authed_user_cannot_write", func(t *testing.T) {
		// Any user whose ULID is not the demo owner and who is not in the
		// write/owner-collaborator lists must be denied.
		unrelated := &users.User{
			ULID:   "01HUNRELATEDUNRELATEDUNR0",
			Handle: "stranger",
		}
		if authz.CanWrite(unrelated, demoRepo) {
			t.Error("CanWrite(unrelated, demoRepo) = true; unrelated users must not write the demo repo")
		}
	})

	// DOCUMENTED EXCEPTION — site admin retains write access by design.
	// This assertion must stay true: admins are operators, not visitors, and
	// the authz policy intentionally grants them unconditional write to every
	// repo. Do not change this to an error assertion.
	t.Run("site_admin_can_write_by_design", func(t *testing.T) {
		admin := &users.User{
			ULID:    "01HADMINADMINADMINADMIN0",
			Handle:  "siteadmin",
			IsAdmin: true,
		}
		if !authz.CanWrite(admin, demoRepo) {
			t.Error("CanWrite(admin, demoRepo) = false; site admins must retain write access as an intentional operator exception")
		}
	})
}
