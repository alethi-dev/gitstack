package httpapi

import (
	"context"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// A linked repo's star count and visibility arrive on nearly every webhook
// delivery, so a repo with any GitHub activity keeps them current at no API
// cost. The reconcile poll fetches them only for a repo whose reading has
// gone stale, which is a quiet repo or one linked since its last delivery.
var (
	// githubStatsRewriteAfter is how old a stored reading must be before a
	// delivery reporting the same numbers rewrites it, refreshing StatsAt
	// so the reconcile poll leaves the repo alone. A var for tests.
	githubStatsRewriteAfter = time.Hour

	// githubStatsPollAfter is how old a stored reading must be before the
	// reconcile poll fetches it from GitHub. A var for tests.
	githubStatsPollAfter = 6 * time.Hour
)

// recordGitHubStats stores stats for ns/name when they differ from the
// stored reading or that reading is older than githubStatsRewriteAfter.
func (s *Server) recordGitHubStats(ctx context.Context, ns, name string, stats githubapp.RepoStats) {
	rec, ok := s.repos.Get(ctx, ns, name)
	if !ok {
		return
	}
	now := reconcileNow().UTC()
	link := rec.GitHubLink
	if link.Stars == stats.Stars && link.Public == stats.Public && !githubStatsOlderThan(link, now, githubStatsRewriteAfter) {
		return
	}
	if err := s.repos.SetGitHubStats(ctx, ns, name, stats.Stars, stats.Public, now.Format(time.RFC3339)); err != nil {
		log.WarnContext(ctx, "record github stats", "repo", ns+"/"+name, "err", err)
	}
}

// refreshGitHubStats fetches rec's star count and visibility from GitHub and
// records them.
func (s *Server) refreshGitHubStats(ctx context.Context, rec registry.Repo) {
	if s.ghAppProvider == nil || !rec.GitHubLink.Configured() {
		return
	}
	stats, err := s.ghAppProvider.RepoStats(ctx, rec.GitHubLink)
	if err != nil {
		log.WarnContext(ctx, "refresh github stats", "repo", rec.QualifiedName(), "err", err)
		return
	}
	s.recordGitHubStats(ctx, rec.Namespace, rec.Name, stats)
	if stats.Owner != "" && stats.Name != "" {
		if err := s.followGitHubRepoName(ctx, rec.Namespace, rec.Name, stats.Owner, stats.Name); err != nil {
			log.WarnContext(ctx, "follow github repository name", "repo", rec.QualifiedName(), "err", err)
		}
	}
}

// followGitHubRepoName records owner/name, the linked GitHub repository's
// name as GitHub has it now, on ns/name's link: GitHub renamed or
// transferred it. GitStack's GitHub calls and the mirror's pushes name the
// repository by owner and name, and GitHub's redirect from the old name
// ends once someone creates a repository there, so the link follows
// GitHub's id rather than wait for that (docs/design/2026-12-01-repo-rename.md,
// decision 3). It never renames anything on GitHub. A link already naming
// it is left alone.
func (s *Server) followGitHubRepoName(ctx context.Context, ns, name, owner, repo string) error {
	rec, ok := s.repos.Get(ctx, ns, name)
	if !ok || !rec.GitHubLink.Configured() {
		return nil
	}
	link := rec.GitHubLink
	if link.Owner == owner && link.Repo == repo {
		return nil
	}
	if githubapp.ValidateRepoRef(owner, repo) != nil {
		return nil
	}
	from := link.Owner + "/" + link.Repo
	link.Owner, link.Repo = owner, repo
	if err := s.repos.SetGitHubLink(ctx, ns, name, link); err != nil {
		return err
	}
	log.InfoContext(ctx, "github repository renamed; the link follows it", "repo", rec.QualifiedName(), "from", from, "to", owner+"/"+repo)
	return nil
}

// reconcileGitHubStats is the reconcile poll's backstop: it refreshes rec's
// reading only when it is older than githubStatsPollAfter.
func (s *Server) reconcileGitHubStats(ctx context.Context, rec registry.Repo) {
	if !githubStatsOlderThan(rec.GitHubLink, reconcileNow(), githubStatsPollAfter) {
		return
	}
	s.refreshGitHubStats(ctx, rec)
}

// githubStatsOlderThan reports whether link's stats reading is older than
// age at now. A link with no reading, or one whose time does not parse, is
// always older.
func githubStatsOlderThan(link registry.GitHubLink, now time.Time, age time.Duration) bool {
	at, err := time.Parse(time.RFC3339, link.StatsAt)
	if err != nil {
		return true
	}
	return now.Sub(at) >= age
}
