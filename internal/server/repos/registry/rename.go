package registry

import (
	"context"
	"database/sql"
	"errors"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
)

// Renames and archives (docs/design/2026-12-01-repo-rename.md). A repo is
// renamed within its namespace by its id: the tables keyed by name follow
// the row through their cascades, and the old name redirects to the repo
// until a repo is created at it or renamed to it. That repo takes the name
// over: the redirect stops, and the row stays as the record that the name
// once meant another repo, which the unrelated-history push check reads.

// Redirect is one old name's row: the repo it points at, by id, and the
// repo that took the name over ("" while it redirects).
type Redirect struct {
	Namespace string
	Name      string
	RepoID    string
	CreatedAt string
	TakenBy   string
}

// Redirects reports whether the row still redirects: no repo took its
// name over.
func (d Redirect) Redirects() bool { return d.TakenBy == "" }

// TakenName is an old name a repo took over: the name, and where the repo
// that had it is now.
type TakenName struct {
	Namespace string
	Name      string
	// RepoID, RepoNamespace and RepoName are the renamed repo's id and
	// current name.
	RepoID        string
	RepoNamespace string
	RepoName      string
	CreatedAt     string
}

// MovedTo is the repo the old name ns/name redirects to: a repo renamed
// away from it, while no repo has taken the name over. false when the name
// redirects nowhere, or s is nil. The caller checks that the viewer may
// read the repo before it says where it went.
func MovedTo(ctx context.Context, s Store, ns, name string) (*Repo, bool) {
	if s == nil {
		return nil, false
	}
	d, err := s.Redirect(ctx, ns, name)
	if err != nil || !d.Redirects() {
		return nil, false
	}
	return s.ByID(ctx, d.RepoID)
}

// ByID implements Store.
func (s *PostgresStore) ByID(ctx context.Context, id string) (*Repo, bool) {
	r, ok, err := s.byIDChecked(ctx, id)
	if err != nil {
		return nil, false
	}
	return r, ok
}

// byIDChecked is ByID with a failed read reported apart from a miss.
func (s *PostgresStore) byIDChecked(ctx context.Context, id string) (*Repo, bool, error) {
	if id == "" {
		return nil, false, nil
	}
	rows, err := s.q.GetRepoByIDWithGrants(ctx, id)
	if err != nil {
		log.ErrorContext(ctx, "registry store: get repo by id", "err", err)
		return nil, false, err
	}
	r, ok := repoWithGrants(len(rows), func(i int) (db.Repo, sql.NullString, sql.NullString) {
		return rows[i].Repo, rows[i].GrantUserUlid, rows[i].GrantRole
	}, len(rows) > 0 && rows[0].TookOverName)
	return r, ok, nil
}

// ByIDs implements Store: one query for every id.
func (s *PostgresStore) ByIDs(ctx context.Context, ids []string) ([]Repo, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.q.ListReposWithGrantsByIDs(ctx, db.TextList(ids))
	if err != nil {
		return nil, err
	}
	var out []Repo
	for start := 0; start < len(rows); {
		end := start + 1
		for end < len(rows) && rows[end].Repo.ID == rows[start].Repo.ID {
			end++
		}
		group := rows[start:end]
		r, _ := repoWithGrants(len(group), func(i int) (db.Repo, sql.NullString, sql.NullString) {
			return group[i].Repo, group[i].GrantUserUlid, group[i].GrantRole
		}, false)
		out = append(out, *r)
		start = end
	}
	return out, nil
}

// Rename implements Store, in one transaction: the row's new name, the
// old name's redirect, and the take-over of any redirect newName held.
func (s *PostgresStore) Rename(ctx context.Context, id, newName, when string) error {
	if !ValidName(newName) {
		return ErrInvalidName
	}
	err := db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		rows, err := q.GetRepoByIDWithGrants(ctx, id)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return ErrNotFound
		}
		ns, old := rows[0].Repo.Namespace, rows[0].Repo.Name
		if old == newName {
			return ErrSameName
		}
		n, err := q.RenameRepo(ctx, db.RenameRepoParams{NewName: newName, ID: id})
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		if err := q.UpsertRepoRedirect(ctx, db.UpsertRepoRedirectParams{Namespace: ns, Name: old, RepoID: id, CreatedAt: when}); err != nil {
			return err
		}
		return takeOverName(ctx, q, ns, newName, id)
	})
	if db.IsUniqueViolation(err) {
		return ErrAlreadyExists
	}
	return err
}

// takeOverName ends the redirect of ns/name now that the repo with id
// holds it: a row pointing at the repo itself (renamed back to a name it
// had) goes, and a row pointing at another repo records the take-over.
func takeOverName(ctx context.Context, q *db.Queries, ns, name, id string) error {
	if err := q.DeleteOwnRepoRedirect(ctx, db.DeleteOwnRepoRedirectParams{Namespace: ns, Name: name, RepoID: id}); err != nil {
		return err
	}
	return q.TakeOverRepoRedirect(ctx, db.TakeOverRepoRedirectParams{Taker: id, Namespace: ns, Name: name})
}

// SetArchived implements Store.
func (s *PostgresStore) SetArchived(ctx context.Context, ns, name, when, by string) error {
	if when == "" {
		by = ""
	}
	rows, err := s.qw.SetRepoArchived(ctx, db.SetRepoArchivedParams{ArchivedAt: when, ArchivedBy: by, Namespace: ns, Name: name})
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

// Redirect implements Store.
func (s *PostgresStore) Redirect(ctx context.Context, ns, name string) (Redirect, error) {
	row, err := s.q.GetRepoRedirect(ctx, db.GetRepoRedirectParams{Namespace: ns, Name: name})
	if errors.Is(err, sql.ErrNoRows) {
		return Redirect{}, ErrNotFound
	}
	if err != nil {
		return Redirect{}, err
	}
	return Redirect{Namespace: row.Namespace, Name: row.Name, RepoID: row.RepoID, CreatedAt: row.CreatedAt, TakenBy: row.TakenBy}, nil
}

// TakenOver implements Store.
func (s *PostgresStore) TakenOver(ctx context.Context, id string) ([]TakenName, error) {
	if id == "" {
		return nil, nil
	}
	rows, err := s.q.ListRepoRedirectsTakenBy(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]TakenName, 0, len(rows))
	for _, r := range rows {
		out = append(out, TakenName{
			Namespace: r.Namespace, Name: r.Name, RepoID: r.RepoID,
			RepoNamespace: r.RepoNamespace, RepoName: r.RepoName, CreatedAt: r.CreatedAt,
		})
	}
	return out, nil
}

// ReleaseTakenOver implements Store. The rows go rather than redirect
// again: the name stays the repo's for good.
func (s *PostgresStore) ReleaseTakenOver(ctx context.Context, id string) (int, error) {
	if id == "" {
		return 0, nil
	}
	n, err := s.qw.DeleteRepoRedirectsTakenBy(ctx, id)
	return int(n), err
}
