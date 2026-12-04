package registry

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// SQLiteStore is the SQLite-backed Store. Records come back with their
// grants filled (grants.go).
type SQLiteStore struct {
	sqlDB *sql.DB     // write pool (single writer); used by db.Tx
	q     *db.Queries // reads (read pool)
	qw    *db.Queries // writes (write pool)
}

// NewSQLiteStore binds one handle for both reads and writes (tests, CLI, and
// any single-pool caller).
func NewSQLiteStore(sqlDB *sql.DB) *SQLiteStore {
	return NewSQLiteStoreRW(sqlDB, sqlDB)
}

// NewSQLiteStoreRW splits reads onto readDB and writes onto writeDB. Production
// passes a query_only read pool plus the single-writer pool so read traffic does
// not serialize behind writes.
func NewSQLiteStoreRW(readDB, writeDB *sql.DB) *SQLiteStore {
	return &SQLiteStore{sqlDB: writeDB, q: db.New(readDB), qw: db.New(writeDB)}
}

func repoFromRow(r db.Repo) Repo {
	rp := Repo{
		ID: r.ID, Namespace: r.Namespace, Name: r.Name, OwnerULID: r.OwnerULID,
		CreatedAt: r.CreatedAt, Visibility: Visibility(r.Visibility),
		DefaultBranch: r.DefaultBranch, CIIntegrations: int(r.CIIntegrations), ChecksGateKept: r.ChecksGateKept,
		Tagline: r.Tagline, IconVersion: r.IconVersion,
		ArchivedAt: r.ArchivedAt, ArchivedBy: r.ArchivedBy,
		GitHubLink: GitHubLink{
			Owner: r.GHOwner, Repo: r.GHRepo, RepoID: r.GHRepoID,
			InstallationID: r.GHInstallationID, MirrorEnabled: r.GHMirrorEnabled,
			LastMirrorRef: r.GHLastMirrorRef, LastMirrorSHA: r.GHLastMirrorSHA,
			LastMirrorAt: r.GHLastMirrorAt, LastMirrorError: r.GHLastMirrorError,
			AllowMergeCommit: r.AllowMergeCommit, AllowSquashMerge: r.AllowSquashMerge,
			AllowRebaseMerge: r.AllowRebaseMerge,
			Stars:            int(r.GHStars), Public: r.GHPublic, StatsAt: r.GHStatsAt,
		},
	}
	if rp.DefaultBranch == "" {
		rp.DefaultBranch = "main"
	}
	return rp
}

// Get reads the repo and its grants in one query.
func (s *SQLiteStore) Get(ctx context.Context, ns, name string) (*Repo, bool) {
	rows, err := s.q.GetRepoWithGrants(ctx, db.GetRepoWithGrantsParams{Namespace: ns, Name: name})
	if err != nil {
		log.Error("registry store: get repo", "err", err)
		return nil, false
	}
	return repoWithGrants(len(rows), func(i int) (db.Repo, sql.NullString, sql.NullString) {
		return rows[i].Repo, rows[i].GrantUserUlid, rows[i].GrantRole
	}, len(rows) > 0 && rows[0].TookOverName)
}

// ByGitHubRepoID reads the repo and its grants in one query.
func (s *SQLiteStore) ByGitHubRepoID(ctx context.Context, repoID int64) (*Repo, bool) {
	rows, err := s.q.GetRepoByGitHubRepoIDWithGrants(ctx, repoID)
	if err != nil {
		log.Error("registry store: get repo by github id", "err", err)
		return nil, false
	}
	return repoWithGrants(len(rows), func(i int) (db.Repo, sql.NullString, sql.NullString) {
		return rows[i].Repo, rows[i].GrantUserUlid, rows[i].GrantRole
	}, len(rows) > 0 && rows[0].TookOverName)
}

// repoWithGrants is the repo n rows of a repo-with-grants read hold (row
// i through at), one row a grant; false for no rows. A query that matched
// two repos (gh_repo_id is not unique) gives the first, as a :one read
// did. tookOver is the read's took_over_name (Repo.TookOverName).
func repoWithGrants(n int, at func(i int) (db.Repo, sql.NullString, sql.NullString), tookOver bool) (*Repo, bool) {
	if n == 0 {
		return nil, false
	}
	first, _, _ := at(0)
	r := repoFromRow(first)
	r.TookOverName = tookOver
	for i := range n {
		row, user, role := at(i)
		if row.ID != first.ID || !user.Valid {
			continue
		}
		addGrant(&r, user.String, Role(role.String))
	}
	return &r, true
}

func (s *SQLiteStore) List(ctx context.Context) []Repo {
	out, err := s.ListChecked(ctx)
	if err != nil {
		log.Error("registry store: list repos", "err", err)
		return []Repo{}
	}
	return out
}

// ListChecked implements Store.
func (s *SQLiteStore) ListChecked(ctx context.Context) ([]Repo, error) {
	rows, err := s.q.ListRepos(ctx)
	if err != nil {
		return nil, err
	}
	grants := s.allGrants(ctx)
	out := make([]Repo, 0, len(rows))
	for _, row := range rows {
		r := repoFromRow(row)
		for _, g := range grants[r.QualifiedName()] {
			addGrant(&r, g.UserULID, Role(g.Role))
		}
		out = append(out, r)
	}
	return out, nil
}

// ListByNamespace surfaces read errors instead of swallowing them: it backs
// deletion/claim safety gates that must fail closed on an uncertain read.
// Records carry their grants, as Get's do.
func (s *SQLiteStore) ListByNamespace(ctx context.Context, ns string) ([]Repo, error) {
	rows, err := s.q.ListReposByNamespace(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("list repos by namespace %s: %w", ns, err)
	}
	// The namespace's grants in one query, not one a repo.
	grants, err := s.q.ListRepoGrantsByNamespace(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("list repo grants of namespace %s: %w", ns, err)
	}
	byName := map[string][]db.ListRepoGrantsByNamespaceRow{}
	for _, g := range grants {
		byName[g.Name] = append(byName[g.Name], g)
	}
	out := make([]Repo, 0, len(rows))
	for _, row := range rows {
		r := repoFromRow(row)
		for _, g := range byName[r.Name] {
			addGrant(&r, g.UserULID, Role(g.Role))
		}
		out = append(out, r)
	}
	return out, nil
}

// Create registers r. r.ID must be a ULID (NewID): the git side placed
// the repo under it before the row exists. A link to a GitHub repository
// another repo is linked to already is refused with ErrGitHubRepoLinked.
func (s *SQLiteStore) Create(ctx context.Context, r Repo) error {
	if !gsrepo.ValidNamespace(r.Namespace) {
		return ErrInvalidNS
	}
	if !ValidName(r.Name) {
		return ErrInvalidName
	}
	if !ulid.Valid(r.ID) {
		return ErrInvalidID
	}
	if r.DefaultBranch == "" {
		r.DefaultBranch = "main"
	}
	// The new repo takes its name over from a renamed repo that had it, in
	// the insert's transaction: the redirect stops as the repo appears.
	insert := func(q *db.Queries) error {
		if err := q.InsertRepo(ctx, insertRepoParams(r)); err != nil {
			return err
		}
		return takeOverName(ctx, q, r.Namespace, r.Name, r.ID)
	}
	var err error
	if r.GitHubLink.RepoID == 0 {
		err = db.Tx(ctx, s.sqlDB, insert)
	} else {
		err = s.linkOnce(ctx, r.Namespace, r.Name, r.GitHubLink.RepoID, insert)
	}
	if db.IsUniqueViolation(err) {
		return ErrAlreadyExists
	}
	if err != nil {
		return err
	}
	if err := s.ensureGitStackTracker(ctx, r.ID); err != nil {
		return err
	}
	return s.ensureGitHubTracker(ctx, r.ID, r.GitHubLink)
}

// ensureGitStackTracker gives a new repo GitStack's own issue tracker
// (docs/design/2026-11-24-issue-trackers.md): an integrations row with job
// "issues" answering to "I". An owner turns GitStack issues off by
// removing it.
func (s *SQLiteStore) ensureGitStackTracker(ctx context.Context, repoID string) error {
	id, err := ulid.New()
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := s.qw.EnsureRepoGitStackTracker(ctx, db.EnsureRepoGitStackTrackerParams{ID: id, RepoID: repoID, Now: now}); err != nil {
		return fmt.Errorf("add the GitStack issue tracker: %w", err)
	}
	return nil
}

// ensureGitHubTracker gives a repo linked to GitHub its GitHub issue
// tracker (docs/design/2026-11-24-issue-trackers.md): an integrations row
// with job "issues", added on the first link and turned back on by a
// later one. An unlink leaves the row, so the stacks that named its
// issues stay as history.
func (s *SQLiteStore) ensureGitHubTracker(ctx context.Context, repoID string, link GitHubLink) error {
	if !link.Configured() {
		return nil
	}
	id, err := ulid.New()
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := s.qw.EnsureRepoGitHubTracker(ctx, db.EnsureRepoGitHubTrackerParams{ID: id, RepoID: repoID, Now: now}); err != nil {
		return fmt.Errorf("add the GitHub issue tracker: %w", err)
	}
	return nil
}

func (s *SQLiteStore) SetVisibility(ctx context.Context, ns, name string, v Visibility) error {
	if !ValidVisibility(v) {
		return ErrInvalidVisibility
	}
	rows, err := s.qw.SetRepoVisibility(ctx, db.SetRepoVisibilityParams{
		Visibility: string(v), Namespace: ns, Name: name,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

// linkOnce runs write, which links ns/name to the GitHub repository
// repoID, in one transaction with the check that no other repo is linked
// to it, refusing with ErrGitHubRepoLinked. db.Tx is serializable, so two
// links racing to the same id cannot both pass the check: the one that
// loses is retried and then sees the other.
func (s *SQLiteStore) linkOnce(ctx context.Context, ns, name string, repoID int64, write func(q *db.Queries) error) error {
	return db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		taken, err := q.GitHubRepoLinkedElsewhere(ctx, db.GitHubRepoLinkedElsewhereParams{GHRepoID: repoID, Namespace: ns, Name: name})
		if err != nil {
			return err
		}
		if taken {
			return ErrGitHubRepoLinked
		}
		return write(q)
	})
}

// SetGitHubLink replaces ns/name's GitHub link. A link to a GitHub
// repository another repo is linked to already is refused with
// ErrGitHubRepoLinked.
func (s *SQLiteStore) SetGitHubLink(ctx context.Context, ns, name string, link GitHubLink) error {
	params := db.SetRepoGitHubLinkParams{
		GHOwner: link.Owner, GHRepo: link.Repo, GHRepoID: link.RepoID,
		GHInstallationID: link.InstallationID, GHMirrorEnabled: link.MirrorEnabled,
		GHLastMirrorRef: link.LastMirrorRef, GHLastMirrorSHA: link.LastMirrorSHA,
		GHLastMirrorAt: link.LastMirrorAt, GHLastMirrorError: link.LastMirrorError,
		AllowMergeCommit: link.AllowMergeCommit, AllowSquashMerge: link.AllowSquashMerge,
		AllowRebaseMerge: link.AllowRebaseMerge,
		Namespace:        ns, Name: name,
	}
	var rows int64
	var err error
	if link.RepoID == 0 {
		rows, err = s.qw.SetRepoGitHubLink(ctx, params)
	} else {
		err = s.linkOnce(ctx, ns, name, link.RepoID, func(q *db.Queries) error {
			var werr error
			rows, werr = q.SetRepoGitHubLink(ctx, params)
			return werr
		})
	}
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	if !link.Configured() {
		return nil
	}
	row, err := s.qw.GetRepo(ctx, db.GetRepoParams{Namespace: ns, Name: name})
	if err != nil {
		return err
	}
	return s.ensureGitHubTracker(ctx, row.ID, link)
}

func (s *SQLiteStore) SetGitHubMirrorStatus(ctx context.Context, ns, name, ref, sha, when, errMsg string) error {
	rows, err := s.qw.SetRepoMirrorStatus(ctx, db.SetRepoMirrorStatusParams{
		GHLastMirrorRef: ref, GHLastMirrorSHA: sha,
		GHLastMirrorAt: when, GHLastMirrorError: errMsg,
		Namespace: ns, Name: name,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *SQLiteStore) SetGitHubStats(ctx context.Context, ns, name string, stars int, public bool, when string) error {
	rows, err := s.qw.SetRepoGitHubStats(ctx, db.SetRepoGitHubStatsParams{
		GHStars: int64(stars), GHPublic: public, GHStatsAt: when,
		Namespace: ns, Name: name,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *SQLiteStore) SetGitHubMirrorRefStatus(ctx context.Context, ns, name, ref, sha, when, errMsg string) error {
	return s.qw.UpsertRepoMirrorRefStatus(ctx, db.UpsertRepoMirrorRefStatusParams{
		Namespace: ns, Name: name, Ref: ref,
		SHA: sha, At: when, Error: errMsg,
	})
}

func (s *SQLiteStore) DeleteGitHubMirrorRefStatus(ctx context.Context, ns, name, ref string) error {
	return s.qw.DeleteRepoMirrorRefStatus(ctx, db.DeleteRepoMirrorRefStatusParams{
		Namespace: ns, Name: name, Ref: ref,
	})
}

func (s *SQLiteStore) ListGitHubMirrorRefStatus(ctx context.Context, ns, name string) ([]MirrorRefStatus, error) {
	rows, err := s.q.ListRepoMirrorRefStatus(ctx, db.ListRepoMirrorRefStatusParams{
		Namespace: ns, Name: name,
	})
	if err != nil {
		return nil, err
	}
	out := make([]MirrorRefStatus, 0, len(rows))
	for _, r := range rows {
		out = append(out, MirrorRefStatus{Ref: r.Ref, SHA: r.SHA, At: r.At, Error: r.Error})
	}
	return out, nil
}

// Delete removes ns/name. The redirects that point at it go with it (their
// foreign key), and the old names it took over from renamed repos redirect
// to those repos again, in the same transaction: no repo holds the names
// any more.
func (s *SQLiteStore) Delete(ctx context.Context, ns, name string) error {
	return db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		if err := q.ReleaseRepoRedirectsOf(ctx, db.ReleaseRepoRedirectsOfParams{Namespace: ns, Name: name}); err != nil {
			return err
		}
		rows, err := q.DeleteRepo(ctx, db.DeleteRepoParams{Namespace: ns, Name: name})
		if err != nil {
			return err
		}
		if rows == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// SeedForTest inserts r without validation. Test-only seam: simulates
// pre-existing rows that pre-date ValidateNamespace. Never call from
// production code.
func (s *SQLiteStore) SeedForTest(r Repo) {
	if r.DefaultBranch == "" {
		r.DefaultBranch = "main"
	}
	if err := s.qw.InsertRepo(context.Background(), insertRepoParams(r)); err != nil {
		panic(fmt.Sprintf("registry.SeedForTest: %v", err))
	}
}

func insertRepoParams(r Repo) db.InsertRepoParams {
	return db.InsertRepoParams{
		Namespace: r.Namespace, Name: r.Name, ID: r.ID, OwnerULID: r.OwnerULID,
		CreatedAt: r.CreatedAt, Visibility: string(r.Visibility),
		DefaultBranch: r.DefaultBranch,
		GHOwner:       r.GitHubLink.Owner, GHRepo: r.GitHubLink.Repo,
		GHRepoID:          r.GitHubLink.RepoID,
		GHInstallationID:  r.GitHubLink.InstallationID,
		GHMirrorEnabled:   r.GitHubLink.MirrorEnabled,
		GHLastMirrorRef:   r.GitHubLink.LastMirrorRef,
		GHLastMirrorSHA:   r.GitHubLink.LastMirrorSHA,
		GHLastMirrorAt:    r.GitHubLink.LastMirrorAt,
		GHLastMirrorError: r.GitHubLink.LastMirrorError,
		AllowMergeCommit:  r.GitHubLink.AllowMergeCommit,
		AllowSquashMerge:  r.GitHubLink.AllowSquashMerge,
		AllowRebaseMerge:  r.GitHubLink.AllowRebaseMerge,
	}
}
