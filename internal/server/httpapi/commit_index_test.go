package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/activity"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// countingAuthorLog counts the commit index's walks.
type countingAuthorLog struct{ walks int }

func (c *countingAuthorLog) AuthorLog(context.Context, gitserver.AuthorLogRequest, io.Writer) (gitserver.AuthorLogResult, error) {
	c.walks++
	return gitserver.AuthorLogResult{}, nil
}

// A GitHub pull kicks the commit index only when it moved the default
// branch.
func TestPullKicksCommitIndexOnDefaultBranchMoves(t *testing.T) {
	t.Parallel()
	sqlDB := dbtest.Open(t)
	git := &countingAuthorLog{}
	s := &Server{commitIndex: activity.NewCommitIndex(activity.New(sqlDB, sqlDB), git, nil)}
	rec := &registry.Repo{ID: "R1", Namespace: "dev", Name: "repo", DefaultBranch: "trunk"}
	for _, tc := range []struct {
		action gitserver.BranchAction
		walks  int
	}{
		{gitserver.BranchAction{Branch: "trunk", Action: gitserver.PullFastForward}, 1},
		{gitserver.BranchAction{Branch: "trunk", Action: gitserver.PullCreated}, 1},
		{gitserver.BranchAction{Branch: "trunk", Action: gitserver.PullForced}, 1},
		{gitserver.BranchAction{Branch: "trunk", Action: gitserver.PullUpToDate}, 0},
		{gitserver.BranchAction{Branch: "trunk", Action: gitserver.PullDivergent}, 0},
		{gitserver.BranchAction{Branch: "feature", Action: gitserver.PullFastForward}, 0},
	} {
		git.walks = 0
		s.kickCommitIndexAfterPull(rec, []gitserver.BranchAction{tc.action})
		s.commitIndex.Drain(context.Background())
		if git.walks != tc.walks {
			t.Errorf("%+v: %d walks, want %d", tc.action, git.walks, tc.walks)
		}
	}
}

// The admin endpoint indexes every repo, or one, and is idempotent: a
// rerun reads nothing new, and a rebuild recounts to the same rows.
func TestAdminActivityCommits(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "site")
	when := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	gittest.WriteCommits(t, repotest.Path(srv.cfg.RepoRoot, "tester", "site"),
		gittest.Commit{Ref: "refs/heads/main", Message: "one", Ident: "T <tester@example.com>", When: when, Files: map[string]string{"a": "1"}},
		gittest.Commit{Ref: "refs/heads/main", Parent: ":1", Message: "two", Ident: "T <tester@example.com>", When: when.Add(time.Hour), Files: map[string]string{"a": "2"}},
		gittest.Commit{Ref: "refs/heads/main", Parent: ":2", Message: "three", Ident: "S <someone@example.com>", When: when, Files: map[string]string{"a": "3"}},
	)
	actDB := dbtest.Open(t)
	if _, err := actDB.Exec(`INSERT INTO users (ulid, handle, email) VALUES ('T', 'tester', 'tester@example.com')`); err != nil {
		t.Fatal(err)
	}
	rec := activity.New(actDB, actDB)
	side := local.New(srv.cfg.RepoRoot)
	srv.WithCommitIndex(activity.NewCommitIndex(rec, side, side))

	post := func(tok, body string) (int, map[string]any) {
		t.Helper()
		res := doAuthPOST(t, ts, "/api/v1/admin/activity/commits", body, tok)
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return res.StatusCode, out
	}
	commits := func() int64 {
		t.Helper()
		rows, err := rec.Days(context.Background(), "T", 0)
		if err != nil {
			t.Fatal(err)
		}
		var n int64
		for _, r := range rows {
			n += r.Commits
		}
		return n
	}
	for _, tc := range []struct {
		body                     string
		repos, rebuilt, read, ok float64
	}{
		{`{}`, 1, 1, 3, 2},
		{`{}`, 1, 0, 0, 0},
		{`{"repo":"tester/site","rebuild":true}`, 1, 1, 3, 2},
	} {
		status, out := post(adminToken, tc.body)
		if status != http.StatusOK || out["repos"] != tc.repos || out["rebuilt"] != tc.rebuilt || out["commits"] != tc.read || out["matched"] != tc.ok {
			t.Fatalf("%s = %d %v", tc.body, status, out)
		}
		if got := commits(); got != 2 {
			t.Fatalf("after %s tester has %d commits, want 2", tc.body, got)
		}
	}
	if status, _ := post(adminToken, `{"repo":"tester/nope"}`); status != http.StatusNotFound {
		t.Errorf("unknown repo = %d, want 404", status)
	}
	if status, _ := post("test-token", `{}`); status != http.StatusForbidden {
		t.Errorf("non-admin = %d, want 403", status)
	}
}
