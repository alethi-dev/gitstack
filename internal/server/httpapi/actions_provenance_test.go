package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
)

// The webhook's Actions provenance lookup asks the repo's GitHub provider
// about the workflow runs on the commit: a run whose head repository is the
// repo's is its own, another repository's is a fork's, and a suite no run
// names, or a repo with no GitHub link, is a fork's. Only the unnamed
// suite is not known: GitHub may list its run later.
func TestActionsSuiteFromForkWiring(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	registeredBare(t, c.srv, "tester", "demo")
	ctx := context.Background()
	if fork, known := c.srv.actionsSuiteFromFork(ctx, "tester", "demo", "abc123", 100); !fork || !known {
		t.Fatalf("a repo with no GitHub link = fork %v, known %v; want fork, known", fork, known)
	}
	_, actions := installActionsMirror(t, c.srv, "tester", "demo")
	own, fork := githubapp.ActionsRun{ID: 1, CheckSuiteID: 100, HeadSHA: "abc123"}, githubapp.ActionsRun{ID: 2, CheckSuiteID: 200, HeadSHA: "abc123"}
	own.HeadRepository = &struct {
		ID int64 `json:"id"`
	}{ID: 7}
	own.Repository.ID = 7
	fork.HeadRepository = &struct {
		ID int64 `json:"id"`
	}{ID: 8}
	fork.Repository.ID = 7
	writeRuns(t, actions, "abc123", []githubapp.ActionsRun{own, fork})
	for suite, want := range map[int64][2]bool{100: {false, true}, 200: {true, true}, 300: {true, false}} {
		if fork, known := c.srv.actionsSuiteFromFork(ctx, "tester", "demo", "abc123", suite); fork != want[0] || known != want[1] {
			t.Errorf("suite %d = fork %v, known %v; want %v", suite, fork, known, want)
		}
	}
}

// The check history the auto-revert watcher reads keeps a fork's mark, so
// a fork's run never answers for a required check there either.
func TestAutorevertAllChecksKeepsForkMark(t *testing.T) {
	t.Parallel()
	c := newCITestServer(t)
	registeredBare(t, c.srv, "tester", "demo")
	_, actions := installActionsMirror(t, c.srv, "tester", "demo")
	body, err := json.Marshal([]githubapp.GitHubCheck{
		{ID: 1, CommitSHA: "abc123", Kind: "check_run", CheckName: "build", Status: "completed", Conclusion: "success"},
		{ID: 2, CommitSHA: "abc123", Kind: "check_run", CheckName: "test", Status: "completed", Conclusion: "success", FromFork: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(actions, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(actions, "history-abc123.json"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	rec, _ := c.srv.repos.Get(context.Background(), "tester", "demo")
	got, err := autorevertCheckHistory{c.srv}.AllChecks(context.Background(), rec, "abc123")
	if err != nil {
		t.Fatal(err)
	}
	fork := map[string]bool{}
	for _, ck := range got {
		fork[ck.CheckName] = ck.FromFork
	}
	if len(fork) != 2 || fork["build"] || !fork["test"] {
		t.Fatalf("history marks = %v; want test from a fork only", fork)
	}
}
