package registry

import (
	"context"
	"errors"
)

// ErrHandleTaken is Add's refusal of a handle a user already holds. User
// and org handles share one namespace, which the handles table enforces.
var ErrHandleTaken = errors.New("handle already in use")

// OrgNamespace is a GitHub-organization namespace: a namespace that owns repos
// but has no presence in the users table and no credentials. Handle is the
// lowercased GitHub org login and is a valid namespace per ValidateNamespace.
type OrgNamespace struct {
	Handle         string
	GitHubOwner    string // original-cased org login
	GitHubID       int64
	InstallationID int64
	DisplayName    string
	AvatarURL      string
	CreatedByULID  string
	CreatedAt      string
}

// OrgNamespaceStore is the read+write surface for org namespaces.
type OrgNamespaceStore interface {
	ByHandle(ctx context.Context, handle string) (*OrgNamespace, bool)
	// Add creates the org; ErrHandleTaken when a user holds its handle.
	Add(ctx context.Context, n OrgNamespace) error
	All(ctx context.Context) []OrgNamespace
	// Delete removes the org and its membership rows.
	Delete(ctx context.Context, handle string) error
	// SetGitHubOwner records login as the org's current GitHub login, only
	// while githubID is set and is the org's own GitHub id: GitHub renamed
	// the org. The handle never changes.
	SetGitHubOwner(ctx context.Context, handle, login string, githubID int64) error
}
