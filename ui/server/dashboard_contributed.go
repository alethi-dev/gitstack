package server

import (
	"context"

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
