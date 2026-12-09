package server

import (
	"context"
	"sort"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// contributedRepos are the public repos in all where viewer contributes
// through a lane: their lane has an open review there, or one landed
// recently (Options.ContributedRepos, one query on the review data). They
// belong in the viewer's repositories, pins and Reviews though no
// namespace or grant puts them there. A lane with no review yet does not
// count. A lookup that fails lists none (logged).
func (s *Server) contributedRepos(ctx context.Context, all []registry.Repo, viewer *users.User) []registry.Repo {
	if viewer == nil || s.opts.ContributedRepos == nil {
		return nil
	}
	ids, err := s.opts.ContributedRepos(ctx, viewer.ULID)
	if err != nil {
		log.WarnContext(ctx, "dashboard: contributed repos", "user", viewer.ULID, "err", err)
		return nil
	}
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var out []registry.Repo
	for i := range all {
		rec := &all[i]
		if want[rec.ID] && rec.Visibility == registry.VisibilityPublic && rec.OwnerULID != viewer.ULID {
			out = append(out, *rec)
		}
	}
	return out
}

// withContributed is repos plus those of contributed it lacks, in all's
// order.
func withContributed(all, repos, contributed []registry.Repo) []registry.Repo {
	in := map[string]bool{}
	for _, rec := range repos {
		in[rec.QualifiedName()] = true
	}
	for _, rec := range contributed {
		in[rec.QualifiedName()] = true
	}
	out := make([]registry.Repo, 0, len(in))
	for _, rec := range all {
		if in[rec.QualifiedName()] {
			out = append(out, rec)
		}
	}
	return out
}

// dashboardWorkRepos are the repos the dashboard's Repositories table
// lists and whose stacks its Reviews view and queue show: every repo the
// viewer works in (dashboardHomeRepos) plus the public ones they
// contribute to.
func dashboardWorkRepos(all []registry.Repo, viewer *users.User, namespaces []dashboardNamespace, contributed []registry.Repo) []registry.Repo {
	return withContributed(all, dashboardHomeRepos(all, viewer, namespaces), contributed)
}

// dashboardStreamRepos is the viewer's dashboardWorkRepos, read as their
// dashboard reads them: the repos their own event stream follows
// (Options.InstallDashboardRepos), so a row the Reviews view shows can
// follow its checks. They come newest push first (byLastPush), the
// Repositories table's default order, so a viewer past the stream's cap
// still hears the repos at the top of their table.
func (s *Server) dashboardStreamRepos(ctx context.Context, viewer *users.User) []registry.Repo {
	if viewer == nil {
		return nil
	}
	all := s.sortedHydratedRepos(ctx)
	work := dashboardWorkRepos(all, viewer, s.dashboardNamespaces(ctx, viewer), s.contributedRepos(ctx, all, viewer))
	return byLastPush(work, s.loadRepoFactsAll(ctx, work))
}

// byLastPush orders repos newest push first, as the Repositories table
// sorts by default: a repo with no push time (no facts, or no branches)
// goes last, and ties keep the order they came in.
func byLastPush(repos []registry.Repo, facts map[string]*repoFacts) []registry.Repo {
	pushed := func(r *registry.Repo) time.Time {
		if f := facts[r.QualifiedName()]; f != nil {
			return f.LastPush
		}
		return time.Time{}
	}
	sort.SliceStable(repos, func(i, j int) bool {
		return pushed(&repos[i]).After(pushed(&repos[j]))
	})
	return repos
}
