//go:build integration

package integration_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// repoCommitJSON is `gs repo commit --json`.
type repoCommitJSON struct {
	Commit        string `json:"commit"`
	Branch        string `json:"branch"`
	Base          string `json:"base"`
	CreatedBranch bool   `json:"created_branch"`
	Review        *struct {
		ReviewID string `json:"review_id"`
		Patchset int    `json:"patchset"`
		Kind     string `json:"kind"`
		Created  bool   `json:"created"`
	} `json:"review"`
}

// TestEditWithoutAClone drives the no-clone editing loop with the real gs
// and server: gs repo get downloads a folder, the files are edited in
// place, and gs repo commit --review opens a review whose content is the
// edit. A second commit from the same folder extends it as patchset 2. A
// commit built on a commit the branch has moved past is refused as
// branch_moved. Then the review lands with gs submit from an ordinary
// clone, as any pushed review does.
func TestEditWithoutAClone(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndCloneWith(t, map[string]string{
		"src/app.go":     "package app\n",
		"src/util/u.go":  "package util\n",
		"docs/readme.md": "docs\n",
	})
	outside := t.TempDir() // gs runs from no clone at all
	work := filepath.Join(t.TempDir(), "work")

	mustGS(t, outside, "repo", "get", repo, "main", "src", "--into", work)
	if got := readFile(t, work, "src/util/u.go"); got != "package util\n" {
		t.Fatalf("src/util/u.go = %q", got)
	}
	if worktreeHas(t, work, "docs/readme.md") {
		t.Fatalf("gs repo get wrote docs/readme.md, which it was not asked for")
	}

	writeFile(t, work, "src/app.go", "package app\n\nfunc A() int { return 1 }\n")
	writeFile(t, work, "src/new.go", "package app\n\nfunc New() {}\n")
	writeFile(t, work, "src/app.go.orig", "an editor's leftover\n") // never sent
	var first repoCommitJSON
	commitJSON(t, outside, &first, "repo", "commit", repo, "--from", work, "--branch", "api-edit",
		"-m", "app: add A", "--review", "-t", "app: A and New", "--add", "src/new.go", "--delete", "src/util/u.go")
	if first.Review == nil || !first.Review.Created || first.Review.Patchset != 1 || !first.CreatedBranch || first.Branch != "api-edit" {
		t.Fatalf("first commit = %+v", first)
	}
	rid := first.Review.ReviewID
	if got := reviewTitle(t, repo, rid); got != "app: A and New" {
		t.Errorf("review title = %q", got)
	}

	// The review's content is the edit, read back through a clone.
	mustGitIn(t, clone, "fetch", "-q", "origin")
	if got := mustGitIn(t, clone, "show", "origin/api-edit:src/app.go"); got != "package app\n\nfunc A() int { return 1 }\n" {
		t.Errorf("api-edit:src/app.go = %q", got)
	}
	files := mustGitIn(t, clone, "diff", "--name-status", "origin/main", "origin/api-edit")
	if want := "M\tsrc/app.go\nA\tsrc/new.go\nD\tsrc/util/u.go\n"; files != want {
		t.Errorf("api-edit changes\n%s; want\n%s", files, want)
	}
	if got := strings.TrimSpace(mustGitIn(t, clone, "log", "-1", "--format=%ae|%s", "origin/api-edit")); got != "alice@users.noreply.127.0.0.1|app: add A" {
		t.Errorf("commit = %q; want it authored as alice", got)
	}

	// The folder now holds the first commit: the next one builds on it,
	// goes to the same branch, and extends the review.
	writeFile(t, work, "src/app.go", "package app\n\nfunc A() int { return 2 }\n")
	var second repoCommitJSON
	commitJSON(t, outside, &second, "repo", "commit", repo, "--from", work, "-m", "app: A returns 2")
	if second.Review == nil || second.Review.ReviewID != rid || second.Review.Patchset != 2 || second.Review.Kind != "fast_forward" ||
		second.Base != first.Commit || second.CreatedBranch {
		t.Fatalf("second commit = %+v", second)
	}
	if ps := serverPatchsets(t, repo, rid); len(ps) != 2 || ps[1].Kind != "fast_forward" {
		t.Fatalf("patchsets = %+v", ps)
	}

	// A folder filled from the first commit is now stale.
	stale := filepath.Join(t.TempDir(), "stale")
	mustGS(t, outside, "repo", "get", repo, first.Commit, "src/app.go", "--into", stale)
	writeFile(t, stale, "src/app.go", "package app\n\nfunc A() int { return 3 }\n")
	out, err := runGS(outside, "repo", "commit", repo, "--from", stale, "--branch", "api-edit", "-m", "stale")
	if err == nil || !strings.Contains(out, "api-edit is at "+second.Commit) || !strings.Contains(out, "Get them again") {
		t.Fatalf("stale commit: err=%v\n%s", err, out)
	}
	status, body := apiCallRaw(t, "POST", aliceToken, repoBase(repo)+"/commits", map[string]any{
		"branch": "api-edit", "base": first.Commit, "message": "stale",
		"files": []map[string]any{{"path": "src/app.go", "content": "x\n"}},
	})
	if status != 409 || !strings.Contains(body, `"branch_moved"`) {
		t.Fatalf("stale commit over the API: %d %s", status, body)
	}
	if ps := serverPatchsets(t, repo, rid); len(ps) != 2 {
		t.Fatalf("a refused commit changed the review: %+v", ps)
	}

	// Land it from an ordinary clone.
	mustGS(t, clone, "checkout", "api-edit")
	mustGS(t, clone, "sync")
	if m := loadManifest(t, clone); len(m.Reviews) != 1 || m.Reviews[0].ReviewID != rid || m.Reviews[0].TipSHA != second.Commit {
		t.Fatalf("clone's manifest after sync = %s", manifestJSON(m))
	}
	mustGS(t, clone, "submit", "--stack")
	if got := reviewStatus(t, repo, rid); got != "landed" {
		t.Fatalf("%s status = %q after submit; want landed", rid, got)
	}
	mustGitIn(t, clone, "fetch", "-q", "origin")
	if got := mustGitIn(t, clone, "show", "origin/main:src/app.go"); got != "package app\n\nfunc A() int { return 2 }\n" {
		t.Errorf("main:src/app.go after land = %q", got)
	}
}

// commitJSON runs gs with --json and decodes its stdout into out.
func commitJSON(t *testing.T, cwd string, out any, args ...string) {
	t.Helper()
	raw := mustGS(t, cwd, append([]string{"--json"}, args...)...)
	start := strings.Index(raw, "{")
	if start < 0 || json.Unmarshal([]byte(raw[start:]), out) != nil {
		t.Fatalf("gs %s --json printed\n%s", strings.Join(args, " "), raw)
	}
}
