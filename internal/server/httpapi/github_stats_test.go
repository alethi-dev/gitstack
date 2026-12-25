package httpapi

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// statsProvider answers RepoStats with stats (or err) and counts the calls.
// Every other Provider method panics (nil embedded interface).
type statsProvider struct {
	githubapp.Provider
	stats githubapp.RepoStats
	err   error
	calls int
}

func (p *statsProvider) RepoStats(context.Context, registry.GitHubLink) (githubapp.RepoStats, error) {
	p.calls++
	return p.stats, p.err
}

// statsServer is a Server over a real registry holding one linked repo,
// acme/site, with the clock pinned to now.
func statsServer(t *testing.T, prov githubapp.Provider) (*Server, registry.Store, time.Time) {
	t.Helper()
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	oldNow := reconcileNow
	reconcileNow = func() time.Time { return now }
	t.Cleanup(func() { reconcileNow = oldNow })

	repos := registry.NewPostgresStore(dbtest.Open(t))
	if err := repos.Create(context.Background(), registry.Repo{
		ID:        repotest.ID("acme", "site"),
		Namespace: "acme", Name: "site", Visibility: registry.VisibilityPublic,
		GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9},
	}); err != nil {
		t.Fatal(err)
	}
	return &Server{repos: repos, ghAppProvider: prov}, repos, now
}

func storedLink(t *testing.T, repos registry.Store) registry.GitHubLink {
	t.Helper()
	rec, ok := repos.Get(context.Background(), "acme", "site")
	if !ok {
		t.Fatal("acme/site missing")
	}
	return rec.GitHubLink
}

func TestRecordGitHubStats(t *testing.T) {
	s, repos, now := statsServer(t, nil)
	ctx := context.Background()

	s.recordGitHubStats(ctx, "acme", "site", githubapp.RepoStats{Stars: 7, Public: true})
	link := storedLink(t, repos)
	if link.Stars != 7 || !link.Public || link.StatsAt != now.Format(time.RFC3339) {
		t.Fatalf("after first report: %+v; want 7 stars, public, at %s", link, now.Format(time.RFC3339))
	}

	// The same numbers inside the rewrite window leave the row alone.
	reconcileNow = func() time.Time { return now.Add(10 * time.Minute) }
	s.recordGitHubStats(ctx, "acme", "site", githubapp.RepoStats{Stars: 7, Public: true})
	if got := storedLink(t, repos).StatsAt; got != now.Format(time.RFC3339) {
		t.Fatalf("unchanged report rewrote StatsAt to %s", got)
	}

	// A changed count is written at once.
	s.recordGitHubStats(ctx, "acme", "site", githubapp.RepoStats{Stars: 8, Public: true})
	if got := storedLink(t, repos); got.Stars != 8 || got.StatsAt != now.Add(10*time.Minute).Format(time.RFC3339) {
		t.Fatalf("changed report: %+v; want 8 stars at +10m", got)
	}

	// The same numbers after the rewrite window refresh StatsAt.
	later := now.Add(10*time.Minute + githubStatsRewriteAfter)
	reconcileNow = func() time.Time { return later }
	s.recordGitHubStats(ctx, "acme", "site", githubapp.RepoStats{Stars: 8, Public: true})
	if got := storedLink(t, repos).StatsAt; got != later.Format(time.RFC3339) {
		t.Fatalf("stale unchanged report: StatsAt %s; want %s", got, later.Format(time.RFC3339))
	}

	// A repo GitHub made private is recorded as such.
	s.recordGitHubStats(ctx, "acme", "site", githubapp.RepoStats{Stars: 8, Public: false})
	if storedLink(t, repos).Public {
		t.Fatal("visibility change to private not recorded")
	}

	// An unknown repo is ignored.
	s.recordGitHubStats(ctx, "acme", "nope", githubapp.RepoStats{Stars: 1, Public: true})
}

func TestReconcileGitHubStatsFetchesOnlyStaleReadings(t *testing.T) {
	prov := &statsProvider{stats: githubapp.RepoStats{Stars: 42, Public: true}}
	s, repos, now := statsServer(t, prov)
	ctx := context.Background()
	get := func() registry.Repo {
		rec, _ := repos.Get(ctx, "acme", "site")
		return *rec
	}

	// No reading yet: fetched.
	s.reconcileGitHubStats(ctx, get())
	if prov.calls != 1 || storedLink(t, repos).Stars != 42 {
		t.Fatalf("first reconcile: calls=%d stars=%d; want 1 call, 42 stars", prov.calls, storedLink(t, repos).Stars)
	}

	// A fresh reading: left alone.
	reconcileNow = func() time.Time { return now.Add(githubStatsPollAfter - time.Minute) }
	s.reconcileGitHubStats(ctx, get())
	if prov.calls != 1 {
		t.Fatalf("fresh reading fetched again (calls=%d)", prov.calls)
	}

	// A stale reading: fetched.
	prov.stats.Stars = 43
	reconcileNow = func() time.Time { return now.Add(githubStatsPollAfter) }
	s.reconcileGitHubStats(ctx, get())
	if prov.calls != 2 || storedLink(t, repos).Stars != 43 {
		t.Fatalf("stale reconcile: calls=%d stars=%d; want 2 calls, 43 stars", prov.calls, storedLink(t, repos).Stars)
	}

	// A failed fetch keeps the stored reading.
	prov.err = errors.New("github down")
	reconcileNow = func() time.Time { return now.Add(2 * githubStatsPollAfter) }
	s.reconcileGitHubStats(ctx, get())
	if prov.calls != 3 || storedLink(t, repos).Stars != 43 {
		t.Fatalf("failed fetch: calls=%d stars=%d; want 3 calls, 43 kept", prov.calls, storedLink(t, repos).Stars)
	}
}

// The stats poll reads the linked repository by its id; when GitHub has
// renamed or transferred it, the link takes its new owner and name.
func TestRefreshGitHubStatsFollowsARename(t *testing.T) {
	prov := &statsProvider{stats: githubapp.RepoStats{Stars: 3, Public: true, Owner: "acme-co", Name: "site-v2"}}
	s, repos, _ := statsServer(t, prov)
	rec, _ := repos.Get(context.Background(), "acme", "site")
	s.refreshGitHubStats(context.Background(), *rec)
	if link := storedLink(t, repos); link.Owner != "acme-co" || link.Repo != "site-v2" || link.RepoID != 4242 {
		t.Fatalf("link after GitHub's rename = %+v; want acme-co/site-v2, id kept", link)
	}
	// A reading that names no repository (a webhook payload's stats) leaves
	// the name alone.
	if err := s.followGitHubRepoName(context.Background(), "acme", "site", "", ""); err != nil {
		t.Fatal(err)
	}
	if link := storedLink(t, repos); link.Repo != "site-v2" {
		t.Fatalf("link = %+v", link)
	}
}
