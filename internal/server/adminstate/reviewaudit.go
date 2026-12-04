package adminstate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// ReviewAuditReport is one repo's review-record audit: the records the
// review store refuses to load plus any refs outside the forge's own
// namespaces. See store.AuditReviews for what each finding means.
type ReviewAuditReport struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	store.AuditReport
}

// ReviewAuditAllReport is the cross-repo form: every registered repo is
// walked, and only those with findings are listed, since the operator
// question it answers is "which repos are affected".
type ReviewAuditAllReport struct {
	Scanned int                 `json:"scanned"`
	Skipped []string            `json:"skipped"` // registered repos with no bare dir on disk (see reconcile)
	Repos   []ReviewAuditReport `json:"repos"`
}

// Auditor audits one repo's review records. It returns ErrRepoDirMissing
// when the registered repo has no directory to audit.
type Auditor func(ctx context.Context, repo gitserver.RepoID) (*store.AuditReport, error)

// ErrRepoDirMissing: a registered repo with no bare dir on disk.
var ErrRepoDirMissing = errors.New("repo directory missing")

// ReviewAuditWith audits one repo's review records through audit (the git
// side in the server).
// Read-only: it never takes the repo write lock, exactly like the
// ListReviews read RepoDetail does. Returns ErrRepoNotFound when the
// registry has no such repo.
func ReviewAuditWith(ctx context.Context, q *db.Queries, audit Auditor, ns, name string) (*ReviewAuditReport, error) {
	r, err := q.GetRepo(ctx, db.GetRepoParams{Namespace: ns, Name: name})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrRepoNotFound
		}
		return nil, fmt.Errorf("get repo: %w", err)
	}
	return auditOne(ctx, audit, r)
}

func auditOne(ctx context.Context, audit Auditor, r db.Repo) (*ReviewAuditReport, error) {
	rep, err := audit(ctx, RepoID(r))
	if err != nil {
		return nil, fmt.Errorf("audit reviews %s/%s: %w", r.Namespace, r.Name, err)
	}
	return &ReviewAuditReport{Namespace: r.Namespace, Name: r.Name, AuditReport: *rep}, nil
}

// ReviewAuditAllWith audits every registered repo through audit and
// reports the ones with findings. A registered repo whose bare dir is
// missing is listed under Skipped rather than failing the sweep; `gsadmin
// reconcile` is the tool for that mismatch.
func ReviewAuditAllWith(ctx context.Context, q *db.Queries, audit Auditor) (*ReviewAuditAllReport, error) {
	repos, err := q.ListRepos(ctx)
	if err != nil {
		return nil, fmt.Errorf("list repos: %w", err)
	}
	rep := &ReviewAuditAllReport{Skipped: []string{}, Repos: []ReviewAuditReport{}}
	for _, r := range repos {
		one, err := auditOne(ctx, audit, r)
		if errors.Is(err, ErrRepoDirMissing) {
			rep.Skipped = append(rep.Skipped, key(r.Namespace, r.Name))
			continue
		}
		if err != nil {
			return nil, err
		}
		rep.Scanned++
		if one.HasFindings() {
			rep.Repos = append(rep.Repos, *one)
		}
	}
	return rep, nil
}
