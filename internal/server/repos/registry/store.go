package registry

import "context"

// Store is the read+write surface for registry. All concrete impls must pass
// the shared contract test in store_contract_test.go.
type Store interface {
	Get(ctx context.Context, ns, name string) (*Repo, bool)
	// ByID reads the repo whose id is id (Repo.ID), with its grants,
	// whatever its name is now.
	ByID(ctx context.Context, id string) (*Repo, bool)
	// ByIDs reads the repos whose ids are in ids, with their grants, in
	// one read that is never cached: ids no repo has are left out, and a
	// failed read is an error, never "no repos". The order is unspecified.
	ByIDs(ctx context.Context, ids []string) ([]Repo, error)
	ByGitHubRepoID(ctx context.Context, repoID int64) (*Repo, bool)
	List(ctx context.Context) []Repo
	// ListChecked is List with the read error surfaced, for callers that
	// must not take a failed read for "no repos".
	ListChecked(ctx context.Context) ([]Repo, error)
	// ListByNamespace returns the repos under ns WITH the read error
	// surfaced. List swallows read failures into an empty slice, which is
	// tolerable for display listings but not for this method's callers:
	// the user-deletion owns_repos gate and EnsureOrg's occupied-namespace
	// guard must fail closed on an uncertain read, not treat it as "no
	// repos". Records carry their grants, as Get's do.
	ListByNamespace(ctx context.Context, ns string) ([]Repo, error)
	Create(ctx context.Context, r Repo) error
	SetVisibility(ctx context.Context, ns, name string, v Visibility) error
	SetGitHubLink(ctx context.Context, ns, name string, link GitHubLink) error
	// SetGitHubMirrorStatus records the repo-level "most recent mirror push
	// attempt" tuple. It is last-write-wins across refs by design; per-ref
	// health lives in the mirror-ref rows below (#151).
	SetGitHubMirrorStatus(ctx context.Context, ns, name, ref, sha, when, errMsg string) error
	// SetGitHubStats records the linked GitHub repository's star count and
	// public flag, as GitHub reported them at when (RFC3339 UTC).
	SetGitHubStats(ctx context.Context, ns, name string, stars int, public bool, when string) error
	// SetGitHubMirrorRefStatus upserts the per-ref mirror push outcome for
	// one branch ref. A success for ref Y never clears a failure recorded
	// for ref X. Unlike SetGitHubMirrorStatus it does NOT translate a
	// missing repo to ErrNotFound — the row is FK-bound to the repo, so a
	// deleted repo surfaces as the store's raw constraint error (the mirror
	// pipeline only logs these, it never branches on them).
	SetGitHubMirrorRefStatus(ctx context.Context, ns, name, ref, sha, when, errMsg string) error
	// DeleteGitHubMirrorRefStatus drops the per-ref row (the branch no
	// longer exists on the mirror).
	DeleteGitHubMirrorRefStatus(ctx context.Context, ns, name, ref string) error
	// ListGitHubMirrorRefStatus returns the per-ref mirror outcomes for a
	// repo, ordered by ref.
	ListGitHubMirrorRefStatus(ctx context.Context, ns, name string) ([]MirrorRefStatus, error)
	Delete(ctx context.Context, ns, name string) error
	// SetGrant and RemoveGrant change who holds a role on the repo beyond
	// its recorded owner (grants.go). Get, ByGitHubRepoID and List return
	// records with their grants filled.
	SetGrant(ctx context.Context, ns, name, userULID string, role Role, by string) error
	RemoveGrant(ctx context.Context, ns, name, userULID string) (bool, error)
	// SetTagline records the repo's tagline, already normalized
	// (NormalizeTagline); "" clears it.
	SetTagline(ctx context.Context, ns, name, tagline string) error
	// SetIcon stores png as the repo's icon and records its version
	// (IconVersion); nil removes the icon. png must be what
	// repoicon.Normalize returned: the store does not check it.
	SetIcon(ctx context.Context, ns, name string, png []byte) error
	// Icon returns the repo's icon PNG, or ErrNotFound when it has none.
	Icon(ctx context.Context, ns, name string) ([]byte, error)

	// Rename gives the repo with id the name newName in its namespace
	// (rename.go): the old name redirects to it, and a redirect that held
	// newName is taken over. ErrAlreadyExists when a repo holds newName.
	Rename(ctx context.Context, id, newName, when string) error
	// SetArchived archives ns/name (at when, by a user ULID) or, with
	// when "", unarchives it.
	SetArchived(ctx context.Context, ns, name, when, by string) error
	// Redirect reads the redirect row for the old name ns/name, or
	// ErrNotFound when there is none.
	Redirect(ctx context.Context, ns, name string) (Redirect, error)
	// TakenOver lists the old names the repo with id took over from a
	// renamed repo, each with where that repo is now.
	TakenOver(ctx context.Context, id string) ([]TakenName, error)
	// ReleaseTakenOver forgets the old names the repo with id took over,
	// which turns its unrelated-history check off. It reports how many
	// it forgot.
	ReleaseTakenOver(ctx context.Context, id string) (int, error)
}
