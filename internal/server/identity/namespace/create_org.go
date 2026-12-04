package namespace

import (
	"context"
	"errors"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// ErrNotInstalled is returned by CreateOrg when the viewer does not hold the
// chosen org's GitHub App installation (and is not a site admin). It mirrors
// the repo-import path's membership gate: a user must have a real GitHub
// relationship with the org before they can materialize its namespace, so a
// user can never create an org they have no GitHub connection to.
var ErrNotInstalled = errors.New("viewer does not hold the org's GitHub App installation")

// CreateOrg materializes the org namespace for a GitHub org the viewer has the
// GitStack App installed on, WITHOUT importing a repo first. It is the
// create-then-link entry point: the caller resolves the chosen org's login and
// installation id (authoritatively, from the viewer's own installations) and
// must have had GitHub confirm the viewer is an active member of that org,
// since holding the installation alone is also true of outside collaborators.
// CreateOrg enforces the installation gate before delegating to EnsureOrg.
//
// The gate mirrors the import handler: only a viewer who holds the
// installation (site admins bypass) may create the org. EnsureOrg then
// validates the handle, rejects a user-handle collision or an orphan-repo
// occupancy, seeds the creator as owner, and is idempotent for an org that
// already exists (returning the existing row so the caller can navigate to
// it). avatarURL and githubID are the GitHub org's, from the same
// installation listing that named it; "" and 0 leave them unset.
func CreateOrg(ctx context.Context, ons registry.OrgNamespaceStore, oms registry.OrgMemberStore, us UserLookup, rps RepoLister, viewer *users.User, login, avatarURL string, githubID, installationID int64) (*registry.OrgNamespace, error) {
	if viewer == nil {
		return nil, ErrNotInstalled
	}
	if !viewer.IsAdmin && !holdsInstallation(viewer.GitHubInstallations, installationID) {
		return nil, ErrNotInstalled
	}
	return EnsureOrg(ctx, ons, oms, us, rps, login, avatarURL, githubID, installationID, viewer.ULID)
}

// holdsInstallation reports whether target is one of the installation ids the
// user connected. A zero target never matches: an unresolved installation must
// not pass the gate.
func holdsInstallation(ids []int64, target int64) bool {
	if target == 0 {
		return false
	}
	for _, id := range ids {
		if id == target {
			return true
		}
	}
	return false
}
