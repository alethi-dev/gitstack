package gitcallbacks

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/activity"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// An accepted push counts once for its pusher; a stack operation's moves,
// the server's own pusher and an unauthenticated push count for nobody.
func TestPushActivity(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	if _, err := sqlDB.Exec(`INSERT INTO users (ulid, handle) VALUES ('U1', 'alice'), ('server', 'server')`); err != nil {
		t.Fatal(err)
	}
	rec := activity.New(sqlDB, sqlDB)
	c := New(&config.Config{}, Deps{Activity: rec})
	repo := repotest.RepoID("dev", "repo")
	at := time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC)
	publish := func(cause gitserver.Cause, actor string) {
		t.Helper()
		ev := gitserver.BranchesMoved{EventHeader: gitserver.EventHeader{ID: "e", Repo: repo, At: at}, Cause: cause, ActorULID: actor}
		if err := c.Publish(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	publish(gitserver.CausePush, "U1")
	publish(gitserver.CausePush, "U1")
	publish(gitserver.CauseRestack, "U1")
	publish(gitserver.CauseLand, "U1")
	publish(gitserver.CausePush, "server")
	publish(gitserver.CausePush, "")
	rec.Wait()

	for _, user := range []string{"U1", "server"} {
		rows, err := rec.Days(ctx, user, 0)
		if err != nil {
			t.Fatal(err)
		}
		want := 0
		if user == "U1" {
			want = 2
		}
		got := 0
		for _, r := range rows {
			if r.RepoID != repo.ID || r.Day != "2026-10-12" {
				t.Errorf("%s row %+v, want repo %s on 2026-10-12", user, r, repo.ID)
			}
			got += int(r.Pushes)
		}
		if got != want {
			t.Errorf("%s pushes = %d, want %d", user, got, want)
		}
	}
}

// fakeAuthorLog records the branches the commit index walks.
type fakeAuthorLog struct{ walked []string }

func (f *fakeAuthorLog) AuthorLog(_ context.Context, req gitserver.AuthorLogRequest, _ io.Writer) (gitserver.AuthorLogResult, error) {
	f.walked = append(f.walked, req.Repo.Name+":"+req.Branch)
	return gitserver.AuthorLogResult{}, nil
}

// A move of the default branch kicks the commit index, whatever its cause;
// moves of other branches and moves of unknown repos do not.
func TestDefaultBranchMovesKickTheCommitIndex(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	store := registry.NewPostgresStore(sqlDB)
	if err := store.Create(ctx, registry.Repo{
		ID: repotest.ID("dev", "repo"), Namespace: "dev", Name: "repo", OwnerULID: "o", CreatedAt: "t",
		Visibility: registry.VisibilityPrivate, DefaultBranch: "trunk",
	}); err != nil {
		t.Fatal(err)
	}
	git := &fakeAuthorLog{}
	ix := activity.NewCommitIndex(activity.New(sqlDB, sqlDB), git, nil)
	c := New(&config.Config{}, Deps{Repos: store, Commits: ix})
	publish := func(repo gitserver.RepoID, cause gitserver.Cause, branch string) {
		t.Helper()
		ev := gitserver.BranchesMoved{EventHeader: gitserver.EventHeader{ID: "e", Repo: repo}, Cause: cause,
			Moves: []gitserver.BranchMove{{Branch: branch, Old: "a", New: "b"}}}
		if err := c.Publish(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		repo   gitserver.RepoID
		cause  gitserver.Cause
		branch string
		want   []string
	}{
		{repotest.RepoID("dev", "repo"), gitserver.CausePush, "trunk", []string{"repo:trunk"}},
		{repotest.RepoID("dev", "repo"), gitserver.CauseLand, "trunk", []string{"repo:trunk"}},
		{repotest.RepoID("dev", "repo"), gitserver.CausePull, "trunk", []string{"repo:trunk"}},
		{repotest.RepoID("dev", "repo"), gitserver.CausePush, "feature", nil},
		{repotest.RepoID("dev", "other"), gitserver.CausePush, "main", nil},
	} {
		git.walked = nil
		publish(tc.repo, tc.cause, tc.branch)
		ix.Drain(ctx)
		if strings.Join(git.walked, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s %s %s: walked %v, want %v", tc.repo.Name, tc.cause, tc.branch, git.walked, tc.want)
		}
	}
}
