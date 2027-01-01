// Package rewritetest makes the uploads a repo owner's tool would, for the
// tests of history rewrites, without the tool. Only tests import it.
package rewritetest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func git(t testing.TB, dir, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Stdin = dir, strings.NewReader(stdin)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("rewritetest: git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// Upload rewrites the history refs reach in repo, by passing it through
// edit as a fast-export stream, and returns the bundle of the result and
// the new id of every commit.
func Upload(t testing.TB, repo string, refs []string, edit func(stream string) string) (bundle string, commits map[string]string) {
	t.Helper()
	dir := t.TempDir()
	marks := func(file string) map[string]string {
		body, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for line := range strings.Lines(string(body)) {
			mark, oid, _ := strings.Cut(strings.TrimSpace(line), " ")
			out[mark] = oid
		}
		return out
	}
	stream := git(t, repo, "", append([]string{"fast-export", "--signed-tags=strip", "--export-marks=" + filepath.Join(dir, "old.marks")}, refs...)...)
	made := filepath.Join(dir, "new.git")
	git(t, "", "", "init", "--quiet", "--bare", made)
	git(t, made, edit(stream+"\n"), "fast-import", "--quiet", "--export-marks="+filepath.Join(dir, "new.marks"))
	bundle = filepath.Join(dir, "new.bundle")
	git(t, made, "", "bundle", "create", "--quiet", bundle, "--all")
	now := marks("new.marks")
	commits = map[string]string{}
	for mark, oid := range marks("old.marks") {
		if git(t, repo, "", "cat-file", "-t", oid) == "commit" {
			commits[oid] = now[mark]
		}
	}
	return bundle, commits
}

// CommitMap is commits as the file git filter-repo writes.
func CommitMap(commits map[string]string) string {
	var b strings.Builder
	b.WriteString("old                                      new\n")
	for old, now := range commits {
		b.WriteString(old + " " + now + "\n")
	}
	return b.String()
}
