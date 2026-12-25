package githubinbound_test

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// A fork's check run is stored, marked from a fork in both tables, so it
// shows on the commit while the land gate leaves it out. It never takes
// the place of the repo's own report of the same check, whichever arrives
// first, so a fork's job named after a required check cannot hide the
// real result either.
func TestUpsertCheckKeepsForkProvenance(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	seedRepo(t, db.New(sqlDB))
	s := githubinbound.NewPostgresStore(sqlDB)
	neutral := checks.NewStore(sqlDB)
	run := func(sha string, id int64, fork bool, conclusion string) githubinbound.Check {
		return githubinbound.Check{Namespace: "acme", Name: "site", CommitSHA: sha, CheckName: "build", GitHubID: id,
			Kind: "check_run", Status: "completed", Conclusion: conclusion, UpdatedAt: "2026-11-30T00:00:00Z", FromFork: fork}
	}
	read := func(sha string) checks.Check {
		t.Helper()
		got, err := neutral.ChecksForCommits(ctx, "acme", "site", []string{sha})
		if err != nil || len(got[sha]) != 1 {
			t.Fatalf("neutral rows of %s = %+v, %v; want one", sha, got[sha], err)
		}
		return got[sha][0]
	}

	// A fork's run alone: kept, marked.
	if err := s.UpsertCheck(ctx, run("fork", 7, true, "success")); err != nil {
		t.Fatal(err)
	}
	if c := read("fork"); !c.FromFork || c.Outcome != checks.OutcomePass {
		t.Fatalf("fork row = %+v; want a pass marked from a fork", c)
	}
	if c, ok, err := s.GetCheck(ctx, "acme", "site", "fork", "build"); err != nil || !ok || !c.FromFork {
		t.Fatalf("gh_checks fork row = %+v %v %v; want it marked from a fork", c, ok, err)
	}

	// The repo's own run first, then a newer fork run of the same check.
	for _, c := range []githubinbound.Check{run("own-first", 10, false, "failure"), run("own-first", 20, true, "success")} {
		if err := s.UpsertCheck(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if c := read("own-first"); c.FromFork || c.Outcome != checks.OutcomeFail || c.ExternalID != "10" {
		t.Fatalf("after a fork's newer run = %+v; want the repo's own run 10 kept", c)
	}

	// A fork run first, then the repo's own (older) run of the same check.
	for _, c := range []githubinbound.Check{run("fork-first", 20, true, "success"), run("fork-first", 10, false, "failure")} {
		if err := s.UpsertCheck(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if c := read("fork-first"); c.FromFork || c.Outcome != checks.OutcomeFail || c.ExternalID != "10" {
		t.Fatalf("after the repo's own run = %+v; want it to replace the fork's", c)
	}

	// One run read as the repo's own, then read again as a fork's (a row
	// from before 00034, or a lookup that failed after an own read): the
	// newest read of the same run wins, fork mark included.
	for _, c := range []githubinbound.Check{run("same-run", 10, false, "success"), run("same-run", 10, true, "success")} {
		if err := s.UpsertCheck(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if c := read("same-run"); !c.FromFork || c.ExternalID != "10" {
		t.Errorf("after a fork read of the same run = %+v; want run 10 marked from a fork", c)
	}

	// An older own read of a run stored as a fork's does not replace it.
	staleOwn := []githubinbound.Check{run("same-run-stale-own", 30, true, "success"), run("same-run-stale-own", 30, false, "success")}
	staleOwn[0].UpdatedAt = "2026-11-30T00:00:02Z"
	staleOwn[1].UpdatedAt = "2026-11-30T00:00:01Z"
	for _, c := range staleOwn {
		if err := s.UpsertCheck(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if c := read("same-run-stale-own"); !c.FromFork || c.ExternalID != "30" {
		t.Errorf("after an older own read of the same run = %+v; want run 30 still marked from a fork", c)
	}
}

// The reconcile keeps what the provider read about where each check run
// came from, so a fork's run it backfills stays marked.
func TestSyncChecksForRefKeepsForkProvenance(t *testing.T) {
	store := &fakeStore{}
	prov := &fakeProvider{checks: []githubapp.GitHubCheck{
		{ID: 1, CommitSHA: "sha1", CheckName: "build", Kind: "check_run", Status: "completed", Conclusion: "success",
			UpdatedAt: "2026-11-30T00:00:00Z", FromFork: true},
		{ID: 2, CommitSHA: "sha1", CheckName: "lint", Kind: "check_run", Status: "completed", Conclusion: "success",
			UpdatedAt: "2026-11-30T00:00:00Z"},
	}}
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site",
		GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}
	if err := githubinbound.NewPoller(prov, store).SyncChecksForRef(context.Background(), rec, "sha1"); err != nil {
		t.Fatal(err)
	}
	fork := map[string]bool{}
	for _, c := range store.checks {
		fork[c.CheckName] = c.FromFork
	}
	if !fork["build"] || fork["lint"] {
		t.Fatalf("stored from-fork marks = %v; want build only", fork)
	}
}
