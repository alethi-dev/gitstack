//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// gs keeps per-clone state in .gitstack/, inside the working tree, so a
// repo can commit files at those paths. A committed state file is the
// repo's, not the clone's. Here: a committed push-rejected.json saying the
// pusher is blocked must not make gs sync refuse.
func TestCommittedPushRejectedIsNotGsState(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndCloneWith(t, map[string]string{
		".gitstack/push-rejected.json": `{"reason":"the repo says you are blocked","code":"blocked"}` + "\n",
	})
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "foo.go", "hello-foo\n", "A")
	mustGS(t, clone, "review", "create", "-t", "R1")

	out, err := runGS(clone, "sync")
	if err != nil {
		t.Fatalf("gs sync: %v\n%s", err, out)
	}
	if strings.Contains(out, "you are blocked") {
		t.Errorf("gs sync read the committed push-rejected.json:\n%s", out)
	}
	if !strings.Contains(out, "warning: .gitstack/push-rejected.json is committed to this repo") {
		t.Errorf("gs sync did not warn about the committed state file:\n%s", out)
	}
}

// A committed pending-resolves.json must not resolve the threads it names
// as the person who pushes.
func TestCommittedPendingResolvesAreNotSent(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "foo.go", "hello-foo\n", "A")
	mustGS(t, clone, "review", "create", "-t", "R1")

	r1 := loadManifest(t, clone).Reviews[0].ReviewID
	c1 := submitComment(t, bobToken, repo, r1, "fix foo", map[string]any{
		"kind": "line", "commit_sha": revParse(t, clone, "HEAD"), "file": "foo.go", "start_line": 1, "end_line": 1,
	})

	// A commit that carries pending-resolves.json naming the thread, as a
	// commit from someone else could.
	writeFile(t, clone, ".gitstack/pending-resolves.json", `{"resolves":["`+c1+`"]}`+"\n")
	mustGitIn(t, clone, "add", "-f", ".gitstack/pending-resolves.json")
	mustGS(t, clone, "commit", "-m", "B")
	out, err := runGS(clone, "push")
	if err != nil {
		t.Fatalf("gs push: %v\n%s", err, out)
	}
	if strings.Contains(out, "resolved thread") {
		t.Errorf("push resolved a thread named by a committed file:\n%s", out)
	}
	if c := findComment(listComments(t, repo, r1, 0), c1); c == nil {
		t.Fatalf("comment %s missing on %s", c1, r1)
	} else if threadResolved(c) {
		t.Errorf("thread %s was resolved by the committed pending-resolves.json", c1)
	}
}
