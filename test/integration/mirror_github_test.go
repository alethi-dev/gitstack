//go:build integration

package integration_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRepoMirrorGitHub drives gs repo mirror-github from a clone of an
// existing repo with no GitHub link, on a server in local GitHub App mode:
// it creates the GitHub repository under the namespace, pushes every
// branch, prints each one, and then refuses a second mirror. A name GitHub
// already has is refused without touching that repository.
func TestRepoMirrorGitHub(t *testing.T) {
	const handle = "prsync" // bootPRSyncServer mints this user
	srv := bootPRSyncServer(t, "mirror-github-secret")

	newRepo := func(name string) string {
		t.Helper()
		apiPostTo(t, srv, srv.token, "/repos", map[string]any{"namespace": handle, "name": name}, nil)
		clone := t.TempDir()
		mustRunHome(t, srv.home, "", "git", "clone", "-q", srv.url+"/"+handle+"/"+name+".git", clone)
		mustRun(t, clone, "git", "config", "user.email", handle+"@gitstack.test")
		mustRun(t, clone, "git", "config", "user.name", handle)
		writeFile(t, clone, "README.md", "# "+name+"\n")
		mustRun(t, clone, "git", "add", "README.md")
		mustRun(t, clone, "git", "commit", "-q", "-m", "base commit")
		pushBaseBranch(t, srv, clone)
		return clone
	}
	gs := func(dir string, args ...string) (string, error) {
		t.Helper()
		return runGSHome(srv.home, dir, args...)
	}

	clone := newRepo("existing")
	mustRun(t, clone, "git", "checkout", "-q", "-b", "feat")
	writeFile(t, clone, "f.txt", "f\n")
	mustRun(t, clone, "git", "add", "f.txt")
	mustRun(t, clone, "git", "commit", "-q", "-m", "feat")
	mustRunHome(t, srv.home, clone, "git", "push", "-q", "origin", "feat")
	mainTip := strings.TrimSpace(mustRun(t, clone, "git", "rev-parse", "main"))
	featTip := strings.TrimSpace(mustRun(t, clone, "git", "rev-parse", "feat"))

	out, err := gs(clone, "repo", "mirror-github")
	if err != nil {
		t.Fatalf("gs repo mirror-github: %v\n%s", err, out)
	}
	for _, want := range []string{
		"created github.com/" + handle + "/existing (private) and linked it to " + handle + "/existing",
		"https://github.com/" + handle + "/existing",
		"main  pushed " + mainTip[:7],
		"feat  pushed " + featTip[:7],
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	ghBare := filepath.Join(srv.ghRoot, handle, "existing.git")
	for ref, want := range map[string]string{"refs/heads/main": mainTip, "refs/heads/feat": featTip} {
		if got := strings.TrimSpace(mustRun(t, "", "git", "--git-dir", ghBare, "rev-parse", ref)); got != want {
			t.Errorf("GitHub %s = %s; want %s", ref, got, want)
		}
	}
	if out, err := gs(clone, "repo", "mirror-status"); err != nil || !strings.Contains(out, "github.com/"+handle+"/existing") {
		t.Errorf("mirror-status after mirror-github: %v\n%s", err, out)
	}
	// A later push follows the new mirror like any linked repo's.
	writeFile(t, clone, "g.txt", "g\n")
	mustRun(t, clone, "git", "add", "g.txt")
	mustRun(t, clone, "git", "commit", "-q", "-m", "more")
	mustRunHome(t, srv.home, clone, "git", "push", "-q", "origin", "feat")
	newFeat := strings.TrimSpace(mustRun(t, clone, "git", "rev-parse", "feat"))
	waitForCondition(t, 20*time.Second, "feat follows to GitHub", func() bool {
		got, err := exec.Command("git", "--git-dir", ghBare, "rev-parse", "refs/heads/feat").Output()
		return err == nil && strings.TrimSpace(string(got)) == newFeat
	})

	out, err = gs(clone, "repo", "mirror-github")
	if err == nil || !strings.Contains(out, "already mirrors to GitHub repository "+handle+"/existing") {
		t.Fatalf("second mirror-github = %v; want it refused:\n%s", err, out)
	}

	// GitHub already has octo/taken: refused, never linked or pushed into.
	taken := filepath.Join(srv.ghRoot, "octo", "taken.git")
	if err := os.MkdirAll(filepath.Dir(taken), 0o755); err != nil {
		t.Fatal(err)
	}
	mustRun(t, "", "git", "init", "-q", "--bare", taken)
	other := newRepo("other")
	out, err = gs(other, "repo", "mirror-github", "--owner", "octo", "--name", "taken")
	if err == nil || !strings.Contains(out, "GitHub already has a repository named octo/taken") {
		t.Fatalf("mirror-github onto a taken name = %v; want it refused:\n%s", err, out)
	}
	if got, _ := exec.Command("git", "--git-dir", taken, "for-each-ref").Output(); len(strings.TrimSpace(string(got))) != 0 {
		t.Errorf("the existing GitHub repository was pushed into:\n%s", got)
	}
	// The same repo then mirrors under another name, given by flag.
	out, err = gs(other, "repo", "mirror-github", "--owner", "octo", "--name", "other-mirror", "--visibility", "public")
	if err != nil || !strings.Contains(out, "created github.com/octo/other-mirror (public)") {
		t.Fatalf("mirror-github --name: %v\n%s", err, out)
	}
}
