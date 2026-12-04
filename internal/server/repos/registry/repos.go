// Package registry owns the per-repo authorization model and its storage.
package registry

import (
	"context"
	"errors"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Role is a collaborator's access level on a repo. The owner is not a Role
// because it is encoded in Repo.OwnerULID.
type Role string

const (
	RoleOwner Role = "owner"
	RoleWrite Role = "write"
	RoleRead  Role = "read"
)

// Visibility controls whether a repo is readable by anonymous callers.
// Public repos return true from authz.CanRead even for a nil user; writes
// always require auth.
type Visibility string

const (
	VisibilityPrivate Visibility = "private"
	VisibilityPublic  Visibility = "public"
)

// ValidVisibility reports whether v is a known Visibility value.
func ValidVisibility(v Visibility) bool {
	switch v {
	case VisibilityPrivate, VisibilityPublic:
		return true
	}
	return false
}

// Repo is the canonical authorization record for one repository.
type Repo struct {
	// ID is the repo's stable id (#304): a ULID minted when the repo is
	// created (NewID) and never changed. The git side places the repo on
	// disk by it, so a rename is a row update, and a repo deleted and
	// created again under the same name gets a new one.
	ID            string
	Namespace     string // owning user's handle, or an org namespace handle
	Name          string // repo name within the namespace
	OwnerULID     string // canonical owner; equals users.ByHandle(Namespace).ULID for user namespaces; for org namespaces the creating or importing member, handed to the org's longest-standing owner when they leave
	CreatedAt     string
	Visibility    Visibility
	DefaultBranch string
	GitHubLink    GitHubLink
	// CIIntegrations is how many CI integrations the repo has (Buildkite
	// and the like; the GitHub mirror is not one of them yet), kept by the
	// integration store as it adds and removes them.
	CIIntegrations int
	// ChecksGateKept: the repo's GitHub mirror was removed, and its
	// required-check gate stays on without CI (checkpolicy.HasCI), so
	// checks only GitHub reported fail closed until the policy changes.
	ChecksGateKept bool
	// Tagline is the repo's one-line description as its owners set it
	// (NormalizeTagline); "" for none.
	Tagline string
	// IconVersion names the repo's icon (identity.go): "" for none, else a
	// short hash of its PNG, which the icon's URL carries.
	IconVersion string
	// ArchivedAt is when an owner archived the repo (RFC3339 UTC), "" while
	// it takes writes; ArchivedBy is who did (a user ULID). An archived
	// repo is read-only (Archived).
	ArchivedAt string
	ArchivedBy string
	// TookOverName is true when the repo holds a name a renamed repo had
	// and its owners have not turned the unrelated-history check off
	// (TakenOver). Get, ByID and ByGitHubRepoID fill it; the lists leave
	// it false.
	TookOverName bool
	// The collab lists are the repo's grants (user ULIDs) by role, filled
	// from repo_grants on every read (see grants.go). The recorded owner is
	// never in them.
	OwnerCollabs []string
	WriteCollabs []string
	ReadCollabs  []string
}

// Archived reports whether the repo is archived: it can be read, cloned
// and fetched, and nothing changes its content or discussion until an
// owner unarchives it.
func (r Repo) Archived() bool { return r.ArchivedAt != "" }

// QualifiedName returns "ns/name".
func (r Repo) QualifiedName() string { return r.Namespace + "/" + r.Name }

// RepoID names the repo to the git side: its ID, which places it, and its
// current name.
func (r Repo) RepoID() gitserver.RepoID {
	return gitserver.RepoIDFor(r.ID, r.Namespace, r.Name)
}

// LookupRepoID names the repo registered as ns/name to the git side, for
// a caller that holds only the name. When no repo is registered under it
// (or s is nil) the RepoID carries no id, which the git side answers
// with gitserver.ErrRepoNotFound, as it does for any repo it cannot place.
func LookupRepoID(ctx context.Context, s Store, ns, name string) gitserver.RepoID {
	if s != nil {
		if rec, ok := s.Get(ctx, ns, name); ok && rec != nil {
			return rec.RepoID()
		}
	}
	return gitserver.RepoIDFor("", ns, name)
}

// Resolve finds the repo id names: by its id when it carries one, so a
// RepoID made before a rename still finds the repo, and never the repo
// that took its old name over; by its name otherwise. The name in a
// RepoID is a label. False when s is nil or no repo matches.
func Resolve(ctx context.Context, s Store, id gitserver.RepoID) (*Repo, bool) {
	if s == nil {
		return nil, false
	}
	if id.ID != "" {
		return s.ByID(ctx, id.ID)
	}
	ns, name, ok := id.NamespaceName()
	if !ok {
		return nil, false
	}
	return s.Get(ctx, ns, name)
}

// CurrentName is the name of the repo id names as the registry has it now
// (Resolve). When s is nil or knows no such repo, it is the name id
// carries, so a check that reads the repo by name still finds nothing and
// refuses as it did before renames; ok is false only when id has no name.
func CurrentName(ctx context.Context, s Store, id gitserver.RepoID) (ns, name string, ok bool) {
	if rec, found := Resolve(ctx, s, id); found && rec != nil {
		return rec.Namespace, rec.Name, true
	}
	return id.NamespaceName()
}

// NewID mints the ID of a repo about to be created. The caller hands it to
// the git side to place the repo and then registers the repo with it.
func NewID() (string, error) { return ulid.New() }

// BaseBranch returns the repo's protected/default branch. Missing values are
// treated as main for rows written before GitHub import support.
func (r Repo) BaseBranch() string {
	if r.DefaultBranch != "" {
		return r.DefaultBranch
	}
	return "main"
}

// GitHubLink is the optional one-way mirror/import binding for a repo.
type GitHubLink struct {
	Owner            string
	Repo             string
	RepoID           int64
	InstallationID   int64
	MirrorEnabled    bool
	LastMirrorRef    string
	LastMirrorSHA    string
	LastMirrorAt     string
	LastMirrorError  string
	AllowMergeCommit bool
	AllowSquashMerge bool
	AllowRebaseMerge bool
	// Stars and Public are the GitHub repository's star count and whether
	// GitHub lists it as public, as last reported; StatsAt is when they were
	// recorded (RFC3339 UTC, "" for never). Store.SetGitHubStats writes
	// them; SetGitHubLink leaves them alone.
	Stars   int
	Public  bool
	StatsAt string
}

func (l GitHubLink) Configured() bool {
	return l.Owner != "" && l.Repo != "" && l.InstallationID != 0
}

// PendingMatches reports whether a pending link may finish on the GitHub
// repository with id repoID: only on the repository GitStack created, whose
// id the link recorded. A link with no recorded id (RepoID 0) matches any.
func (l GitHubLink) PendingMatches(repoID int64) bool {
	return l.RepoID == 0 || l.RepoID == repoID
}

// MirrorRefStatus is one branch ref's most recent GitHub mirror push outcome.
// Error == "" means the last push of this ref succeeded.
type MirrorRefStatus struct {
	Ref   string
	SHA   string
	At    string
	Error string
}

// ValidName reports whether name is a repo name (gsrepo.ValidName).
func ValidName(name string) bool { return gsrepo.ValidName(name) }

var (
	ErrNotFound          = errors.New("repo not found")
	ErrInvalidID         = errors.New("invalid repo id")
	ErrAlreadyExists     = errors.New("repo already exists")
	ErrInvalidName       = errors.New("invalid repo name")
	ErrInvalidNS         = errors.New("invalid namespace")
	ErrReservedNamespace = errors.New("reserved namespace")
	ErrInvalidVisibility = errors.New("invalid visibility")
	ErrInvalidRole       = errors.New("invalid repo role")
	ErrOwnerGrant        = errors.New("the repo's owner already holds every role")
	// ErrGitHubRepoLinked refuses linking a GitHub repository to a repo
	// when another repo is linked to it already: GitHub's webhooks name the
	// repository by its id, so it can belong to one GitStack repo only.
	ErrGitHubRepoLinked = errors.New("the GitHub repository is linked to another GitStack repo")
	// ErrSameName refuses a rename to the name the repo has.
	ErrSameName = errors.New("the repo already has that name")
)

// reservedNamespaces is the set of top-level URL segments that the
// HTTP server uses for its own routes (login form, JSON API, static
// assets, health probe, admin panel, settings pages, future internal
// segments). A repo whose namespace matches any of these would shadow
// the route at e.g. /login/<reponame>, so repo creation rejects them.
// A pre-existing repo or account in one is logged at boot and named in
// the admin console, and its web and git URLs answer 404 until it is
// renamed (IsReservedNamespace); the server serves everything else.
//
// Any segment starting with "_" is also reserved (the underscore
// prefix is the future "internal" escape hatch).
var reservedNamespaces = map[string]struct{}{
	"login":     {},
	"logout":    {},
	"api":       {},
	"assets":    {},
	"static":    {},
	"health":    {},
	"admin":     {},
	"dashboard": {},
	"logos":     {},
	"settings":  {},
	"github":    {},
	"invite":    {},
	"signup":    {},
	"buy":       {},
	// The public site's pages: /docs, /blog, /changelog, the legal pages
	// /terms (with /terms/changelog), /privacy, /dmca, and /marketing, the
	// homepage for signed-in viewers too.
	"marketing": {},
	"docs":      {},
	"blog":      {},
	"changelog": {},
	"terms":     {},
	"privacy":   {},
	"dmca":      {},
	// /go/<code>: short links in social posts (marketing/links.txt).
	"go": {},
	// /auth/*, /hooks/<kind>/<id>, /setup and /og/*: sign-in callbacks,
	// CI and connector webhooks, the first-boot wizard and share cards.
	"auth":  {},
	"hooks": {},
	"setup": {},
	"og":    {},
	"_":     {},
}

// reservedHandles are namespaces no new account or org may take, though
// the server keeps one there itself, so lookups and its repos treat them
// as any other namespace: "demo" is the demo seed's account (it adds that
// account past these checks), and the product tour shows its home to
// every visitor.
var reservedHandles = map[string]struct{}{
	"demo": {},
}

// ValidateNewHandle is ValidateNamespace for a handle someone is about to
// take (a signup, a new org, an account an admin creates): it also refuses
// the reservedHandles, as ErrReservedNamespace.
func ValidateNewHandle(h string) error {
	if err := ValidateNamespace(h); err != nil {
		return err
	}
	if _, bad := reservedHandles[h]; bad {
		return ErrReservedNamespace
	}
	return nil
}

// IsReservedNamespace reports whether ns is one of the server's own
// top-level routes (ValidateNamespace's ErrReservedNamespace). A repo or
// account that already holds one, from before it was reserved, keeps its
// rows, but its web pages and git URLs answer 404: some of those paths
// skip the auth or CSRF middleware (/og/* is a public asset,
// /hooks/<kind>/<id> a webhook), so the fixed routes always win.
func IsReservedNamespace(ns string) bool {
	return errors.Is(ValidateNamespace(ns), ErrReservedNamespace)
}

// ValidateNamespace returns nil if ns is a syntactically valid namespace
// (per gsrepo.ValidNamespace) AND is not in the reserved set AND does not
// begin with "_". Otherwise it returns ErrInvalidNS or ErrReservedNamespace
// as appropriate. The "_" prefix check runs first because
// gsrepo.ValidNamespace rejects underscores, so without the early check a "_internal" handle would
// surface as ErrInvalidNS rather than ErrReservedNamespace.
func ValidateNamespace(ns string) error {
	if len(ns) > 0 && ns[0] == '_' {
		return ErrReservedNamespace
	}
	if !gsrepo.ValidNamespace(ns) {
		return ErrInvalidNS
	}
	if _, bad := reservedNamespaces[ns]; bad {
		return ErrReservedNamespace
	}
	return nil
}
