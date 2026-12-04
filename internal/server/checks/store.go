package checks

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// Store is the checks table on the app database.
type Store struct {
	q  *db.Queries // reads
	qw *db.Queries // writes
}

var _ Reader = (*Store)(nil)

// NewStore binds one handle for both reads and writes.
func NewStore(sqlDB *sql.DB) *Store { return NewStoreRW(sqlDB, sqlDB) }

// NewStoreRW binds separate read and write pools.
func NewStoreRW(readDB, writeDB *sql.DB) *Store {
	return &Store{q: db.New(readDB), qw: db.New(writeDB)}
}

// Upsert records c, unless the stored report of the same check from the
// same integration is newer (a later UpdatedAt). c.RepoID, CommitSHA,
// Integration, Kind and CheckName are required; an empty UpdatedAt is now.
func (s *Store) Upsert(ctx context.Context, c Check) error {
	if c.RepoID == "" || c.CommitSHA == "" || c.Integration == "" || c.Kind == "" || c.CheckName == "" {
		return fmt.Errorf("checks: upsert needs a repo, commit, integration, kind and name")
	}
	if c.UpdatedAt == "" {
		c.UpdatedAt = Stamp(time.Now())
	}
	return s.qw.UpsertCheck(ctx, db.UpsertCheckParams{
		RepoID: c.RepoID, CommitSHA: c.CommitSHA, Integration: c.Integration, CheckName: c.CheckName,
		Kind: c.Kind, Outcome: string(c.Outcome), URL: c.URL, ExternalID: c.ExternalID,
		StartedAt: c.StartedAt, CompletedAt: c.CompletedAt, UpdatedAt: c.UpdatedAt, Summary: c.Summary,
	})
}

// DeleteIntegration drops every check integration reported.
func (s *Store) DeleteIntegration(ctx context.Context, integration string) error {
	return s.qw.DeleteIntegrationChecks(ctx, integration)
}

// Running is integration's checks still running whose last report is
// older than before, oldest first, at most max of them.
func (s *Store) Running(ctx context.Context, integration string, before time.Time, max int) ([]Check, error) {
	rows, err := s.q.ListRunningChecks(ctx, db.ListRunningChecksParams{
		Integration: integration, Before: Stamp(before), MaxRows: int32(max)})
	if err != nil {
		return nil, err
	}
	out := make([]Check, 0, len(rows))
	for _, r := range rows {
		out = append(out, Check{Namespace: r.Namespace, Name: r.Name, CommitSHA: r.CommitSHA,
			Integration: r.Integration, Kind: r.Kind, CheckName: r.CheckName, Outcome: Outcome(r.Outcome),
			URL: r.URL, ExternalID: r.ExternalID, StartedAt: r.StartedAt, CompletedAt: r.CompletedAt, UpdatedAt: r.UpdatedAt, Summary: r.Summary,
			FromFork: r.FromFork})
	}
	return out, nil
}

// ChecksForCommits implements Reader.
func (s *Store) ChecksForCommits(ctx context.Context, ns, name string, shas []string) (map[string][]Check, error) {
	out := map[string][]Check{}
	if len(shas) == 0 {
		return out, nil
	}
	rows, err := s.q.ListChecksForCommits(ctx, db.ListChecksForCommitsParams{Namespace: ns, Name: name, CommitShas: shas})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		c := Check{Namespace: r.Namespace, Name: r.Name, CommitSHA: r.CommitSHA, Integration: r.Integration,
			Kind: r.Kind, CheckName: r.CheckName, Outcome: Outcome(r.Outcome), URL: r.URL, ExternalID: r.ExternalID,
			StartedAt: r.StartedAt, CompletedAt: r.CompletedAt, UpdatedAt: r.UpdatedAt, Summary: r.Summary, FromFork: r.FromFork}
		out[c.CommitSHA] = append(out[c.CommitSHA], c)
	}
	return out, nil
}

// repoChecksChunk caps the repo and commit pairs one read asks for, so a
// read binds a bounded number of values however many repos the caller
// names.
const repoChecksChunk = 300

// ChecksForRepoCommits implements Reader.
func (s *Store) ChecksForRepoCommits(ctx context.Context, reqs []RepoCommits) ([]map[string][]Check, error) {
	out := make([]map[string][]Check, len(reqs))
	// where maps a repo and commit to the requests that asked for it, each
	// once however often it named the commit.
	type key struct{ ns, name, sha string }
	where := map[key][]int{}
	var keys []key
	for i, r := range reqs {
		out[i] = map[string][]Check{}
		for _, sha := range r.SHAs {
			k := key{r.Namespace, r.Name, sha}
			if len(where[k]) == 0 {
				keys = append(keys, k)
			}
			if !slices.Contains(where[k], i) {
				where[k] = append(where[k], i)
			}
		}
	}
	for len(keys) > 0 {
		chunk := keys[:min(len(keys), repoChecksChunk)]
		keys = keys[len(chunk):]
		inChunk := make(map[key]bool, len(chunk))
		var nss, names, shas []string
		for _, k := range chunk {
			inChunk[k] = true
			if !slices.Contains(nss, k.ns) {
				nss = append(nss, k.ns)
			}
			if !slices.Contains(names, k.name) {
				names = append(names, k.name)
			}
			if !slices.Contains(shas, k.sha) {
				shas = append(shas, k.sha)
			}
		}
		rows, err := s.q.ListChecksForRepoCommits(ctx, db.ListChecksForRepoCommitsParams{
			Namespaces: nss, Names: names, CommitShas: shas})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			// A row of a pair another chunk asks for (the lists cross)
			// is that chunk's to add.
			k := key{r.Namespace, r.Name, r.CommitSHA}
			if !inChunk[k] {
				continue
			}
			c := Check{Namespace: r.Namespace, Name: r.Name, CommitSHA: r.CommitSHA, Integration: r.Integration,
				Kind: r.Kind, CheckName: r.CheckName, Outcome: Outcome(r.Outcome), URL: r.URL, ExternalID: r.ExternalID,
				StartedAt: r.StartedAt, CompletedAt: r.CompletedAt, UpdatedAt: r.UpdatedAt, Summary: r.Summary, FromFork: r.FromFork}
			for _, i := range where[k] {
				out[i][c.CommitSHA] = append(out[i][c.CommitSHA], c)
			}
		}
	}
	return out, nil
}
