package httpapi

import (
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// A lane contributor (no write on a public repo) commits through the
// commit API: one commit opens a review in a lane branch, and a commit
// with no review starts a second lane branch off main. The second is a
// lane push that carries no manifest, which used to panic while the
// server recorded it (a 500); it moves the lane branch and records
// nothing, as the same push over git does.
func TestRepoCommitLaneBranchWithoutReview(t *testing.T) {
	t.Parallel()
	alice, eve := aliceUser(), eveUser()
	rec := registry.Repo{
		ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: alice.ULID,
		CreatedAt: time.Now().UTC().Format(time.RFC3339), Visibility: registry.VisibilityPublic,
	}
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, eve}, []registry.Repo{rec})
	bare := registeredBare(t, srv, "alice", "site")
	if err := os.RemoveAll(bare); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "--quiet", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	ids := gittest.WriteCommits(t, bare, gittest.Commit{
		Ref: "refs/heads/main", Message: "initial", Files: map[string]string{"README.md": "# site\n"},
	})
	f := commitsFixture{srv: srv, ts: ts, bare: bare, main: ids[0]}

	one := refs.LaneStack(eve.ULID, "one")
	status, out := f.post(t, eveToken, map[string]any{
		"branch": one.Key(), "base": f.main, "message": "lane: one", "new_review": true, "title": "lane one",
		"files": []map[string]any{textFile("one.txt", "one\n")},
	})
	if status != 200 {
		t.Fatalf("commit with a review to %s = %d %v; want 200", one.Key(), status, out)
	}

	two := refs.LaneStack(eve.ULID, "two")
	status, out = f.post(t, eveToken, map[string]any{
		"branch": two.Key(), "base": f.main, "message": "lane: two",
		"files": []map[string]any{textFile("two.txt", "two\n")},
	})
	if status != 200 {
		t.Fatalf("commit without a review to %s = %d %v; want 200", two.Key(), status, out)
	}
	commit, _ := out["commit"].(string)
	if got := f.git(t, "rev-parse", two.TipRef()); commit == "" || got != commit {
		t.Errorf("%s = %q; want the new commit %q", two.TipRef(), got, commit)
	}
	if out["review"] != nil {
		t.Errorf("a commit without new_review reported a review: %v", out)
	}
	if w, _ := out["warning"].(string); w != "" {
		t.Errorf("warning = %q; want none", w)
	}
}
