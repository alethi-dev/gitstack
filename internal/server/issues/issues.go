// Package issues is core's side of a repo's issue trackers
// (docs/design/2026-11-24-issue-trackers.md). Every tracker a repo uses is
// an integrations row with job "issues", served by a connect.Tracker of
// its kind; this package never names a kind. It keeps:
//
//   - the repo's prefix map, from prefix ("#", "I", "ENG-") to tracker,
//     built from the rows' settings (prefixes.go);
//   - issue_links, the stacks that name each issue, written when a push's
//     manifest names it under fixes (links.go);
//   - issue_closes, the closes a completed stack owes, and the cluster job
//     that delivers them (closes.go).
//
// The stack's manifest is input only: what an issue page shows and what a
// land closes come from issue_links. A tracker that hears of links
// (connect.LinkDeliverer, the HTTP kind) is owed a Link call for each new
// one, queued with the closes and delivered by the same job.
//
// Outside trackers an owner connects on the settings page are in
// connect.go.
package issues

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Service is a server's issue trackers over the app database.
type Service struct {
	ints     *integrations.Store
	trackers connect.Trackers
	q, qw    *db.Queries
	now      func() time.Time
	// closes is what completion and the close job read (WithCloses).
	closes closeDeps
}

// New binds the trackers the server runs to the app database's read and
// write pools and the integrations store that holds their rows.
func New(readDB, writeDB *sql.DB, ints *integrations.Store, trackers connect.Trackers) *Service {
	return &Service{ints: ints, trackers: trackers, q: db.New(readDB), qw: db.New(writeDB), now: time.Now}
}

// WithClock sets the service's clock, for tests.
func (s *Service) WithClock(now func() time.Time) *Service { s.now = now; return s }

// Source is one tracker of a repo, ready to call.
type Source struct {
	Tracker connect.Tracker
	In      connect.Integration
	// Status is the row's integrations.Status*.
	Status string
}

// Sources is the repo's trackers this server runs, oldest first, leaving
// out any an owner turned off (integrations.StatusOff): its issues, its
// prefixes and its place among the trackers new issues go to are gone
// until it is turned on again.
func (s *Service) Sources(ctx context.Context, rec registry.Repo) ([]Source, error) {
	all, err := s.allSources(ctx, rec)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(src Source) bool { return src.Status == integrations.StatusOff }), nil
}

// allSources is Sources with the trackers turned off, whose links stay:
// what reads a stack's links back (BranchRefs) still spells them.
func (s *Service) allSources(ctx context.Context, rec registry.Repo) ([]Source, error) {
	rows, err := s.trackerRows(ctx, rec.ID)
	if err != nil {
		return nil, err
	}
	out := make([]Source, 0, len(rows))
	for _, in := range rows {
		t, _ := s.trackers.Get(in.Kind)
		out = append(out, Source{Tracker: t, In: connectIntegration(rec, in), Status: in.Status})
	}
	return out, nil
}

// Source is the repo's tracker of kind; false when it has none this
// server runs.
func (s *Service) Source(ctx context.Context, rec registry.Repo, kind string) (Source, bool, error) {
	all, err := s.Sources(ctx, rec)
	if err != nil {
		return Source{}, false, err
	}
	for _, src := range all {
		if src.In.Kind == kind {
			return src, true, nil
		}
	}
	return Source{}, false, nil
}

// trackerRows is the repo's issues integrations whose kind this server
// runs, oldest first.
func (s *Service) trackerRows(ctx context.Context, repoID string) ([]integrations.Integration, error) {
	if s == nil || s.ints == nil {
		return nil, nil
	}
	all, err := s.ints.ForRepo(ctx, repoID)
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, in := range all {
		if _, ok := s.trackers.Get(in.Kind); ok && in.Job == integrations.JobIssues {
			out = append(out, in)
		}
	}
	return out, nil
}

// connectIntegration is in as its tracker takes it.
func connectIntegration(rec registry.Repo, in integrations.Integration) connect.Integration {
	return connect.Integration{ID: in.ID, Kind: in.Kind, Repo: rec, Settings: in.Settings, Secrets: in.Secrets}
}

func (s *Service) stamp() string { return s.now().UTC().Format(time.RFC3339) }

// Resolve is the source ref ("#12") names on rec, and the tracker's key:
// an *UnknownPrefixError when no tracker of rec answers to its prefix, a
// *BadKeyError when its tracker refuses the key.
func (s *Service) Resolve(ctx context.Context, rec registry.Repo, ref string) (Source, string, error) {
	m, err := s.Map(ctx, rec)
	if err != nil {
		return Source{}, "", err
	}
	r, err := m.Resolve(ref)
	if err != nil {
		return Source{}, "", err
	}
	src, _ := m.Source(r.IntegrationID)
	return src, r.Key, nil
}
