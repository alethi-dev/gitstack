//go:build integration

package integration_test

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

// TestTagRoundTrip drives tags through a real receive-pack with the gs
// binary: a tag on a stack commit is refused and leaves no local tag, a
// tag on main goes in (lightweight and annotated, --json reporting it),
// an existing tag never moves, tags never ride with a branch, gs push
// points at gs tag, a writer cannot delete a tag, and the owner can.
func TestTagRoundTrip(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)
	landed := revParse(t, clone, "origin/main")

	// A stack commit has not landed.
	out, err := runGS(clone, "tag", "v1")
	if err == nil || !strings.Contains(out, "has not landed") || !strings.Contains(out, "gs tag v1 origin/main") {
		t.Fatalf("tag of a stack commit: err %v\n%s", err, out)
	}
	if refExists(clone, "refs/tags/v1") {
		t.Fatal("the refused tag was left in the clone")
	}

	// main's commit has.
	out = mustGS(t, clone, "--json", "tag", "v1", "origin/main")
	var got struct {
		Name, Object, Commit string
		Annotated            bool
	}
	if err := json.Unmarshal([]byte(lastLine(out)), &got); err != nil {
		t.Fatalf("--json: %v\n%s", err, out)
	}
	if got.Name != "v1" || got.Object != landed || got.Commit != landed || got.Annotated {
		t.Fatalf("--json = %+v; want lightweight v1 at %s", got, landed)
	}
	if remote := tagOnServer(t, clone, "refs/tags/v1"); remote != landed {
		t.Fatalf("server v1 = %q; want %s", remote, landed)
	}
	out = mustGS(t, clone, "tag", "v1.0.0", "origin/main", "-m", "first release")
	if !strings.Contains(out, "pushed annotated tag v1.0.0") {
		t.Errorf("annotated tag output:\n%s", out)
	}
	if obj := tagOnServer(t, clone, "refs/tags/v1.0.0"); obj == "" || obj == landed {
		t.Errorf("server v1.0.0 = %q; want a tag object", obj)
	}
	if list := mustGS(t, clone, "tag"); !strings.Contains(list, "v1\n") || !strings.Contains(list, "v1.0.0") {
		t.Errorf("gs tag list:\n%s", list)
	}

	// A tag never moves, even forced.
	mustGitIn(t, clone, "tag", "-f", "-a", "-m", "moved", "v1", "origin/main")
	if out, err := tryGit(clone, "push", "--force", "origin", "refs/tags/v1"); err == nil || !strings.Contains(out, "tag_exists") {
		t.Fatalf("forced move of v1: err %v\n%s", err, out)
	}
	if remote := tagOnServer(t, clone, "refs/tags/v1"); remote != landed {
		t.Fatalf("server v1 moved to %q", remote)
	}
	mustGitIn(t, clone, "tag", "-f", "v1", "origin/main")

	// Tags never ride with a branch, and gs push says to use gs tag.
	mustGitIn(t, clone, "tag", "v2", "origin/main")
	if out, err := tryGit(clone, "push", "origin", "HEAD:refs/heads/with-a-tag", "refs/tags/v2"); err == nil || !strings.Contains(out, "a tag push carries only tags") {
		t.Fatalf("mixed push: err %v\n%s", err, out)
	}
	for _, args := range [][]string{{"push", "--tags"}, {"push", "origin", "v2"}} {
		if out, err := runGS(clone, args...); err == nil || !strings.Contains(out, "gs tag") {
			t.Errorf("gs %s: err %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	// A tag made with raw git is pushed as it is.
	if out := mustGS(t, clone, "tag", "v2", "origin/main"); !strings.Contains(out, "made earlier in this clone") {
		t.Errorf("existing local tag:\n%s", out)
	}

	// A writer cannot delete a tag; the repo owner can.
	if out, err := runGSAs(t, "bob", clone, "tag", "-d", "v1"); err == nil || !strings.Contains(out, "owner access") {
		t.Fatalf("writer delete: err %v\n%s", err, out)
	}
	if !refExists(clone, "refs/tags/v1") || tagOnServer(t, clone, "refs/tags/v1") == "" {
		t.Fatal("the refused delete removed v1")
	}
	mustGS(t, clone, "tag", "-d", "v1")
	if refExists(clone, "refs/tags/v1") || tagOnServer(t, clone, "refs/tags/v1") != "" {
		t.Fatal("v1 survived the owner's delete")
	}
}

// tryGit runs git in dir as alice, returning its output and error.
func tryGit(dir string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	return string(out), err
}

func tagOnServer(t *testing.T, dir, ref string) string {
	t.Helper()
	for _, line := range strings.Split(mustGitIn(t, dir, "ls-remote", "origin", ref), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == ref {
			return f[0]
		}
	}
	return ""
}
