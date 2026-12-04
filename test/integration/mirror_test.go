//go:build integration

package integration_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// TestGitHubMirrorEndToEnd proves the #151 mirror hardening through the real
// product workflow: a dedicated server in local GitHub App mode, a mirrored
// repo, and the gs binary driving push → submit → wedge → surface → resync.
//
// It asserts end to end:
//  1. serialized pushes: a stack submit leaves the local "GitHub" bare at the
//     landed tip with no stale-info drift;
//  2. a commit made on GitHub directly (a CMS) is taken before the next land,
//     which lands on top of it and reaches GitHub, instead of leaving the two
//     mains apart;
//  3. per-ref status: a wedge of main (GitHub refusing its pushes) keeps
//     reporting after an unrelated branch mirrors fine;
//  4. client surfacing: gs submit says the land is on GitStack only, gs push
//     prints the failing-ref warning, gs repo mirror-status shows per-branch
//     state and that GitHub's main was changed outside GitStack, a plain
//     gs repo resync-github leaves that main alone, and --force main
//     recovers it.
func TestGitHubMirrorEndToEnd(t *testing.T) {
	const (
		ghOwner    = "octo"
		ghRepoName = "mirrored"
		handle     = "prsync" // bootPRSyncServer mints this user
	)
	srv := bootPRSyncServer(t, "mirror-e2e-secret")
	ns := handle
	repoQual := ns + "/" + ghRepoName

	// GitStack repo + clone + base commit on main.
	apiPostTo(t, srv, srv.token, "/repos",
		map[string]any{"namespace": ns, "name": ghRepoName}, nil)
	clone := t.TempDir()
	mustRunHome(t, srv.home, "", "git", "clone", "-q", srv.url+"/"+repoQual+".git", clone)
	mustRun(t, clone, "git", "config", "user.email", handle+"@gitstack.test")
	mustRun(t, clone, "git", "config", "user.name", handle)
	writeFile(t, clone, "README.md", "# mirrored\n")
	mustRun(t, clone, "git", "add", "README.md")
	mustRun(t, clone, "git", "commit", "-q", "-m", "base commit")
	pushBaseBranch(t, srv, clone)
	baseSHA := strings.TrimSpace(mustRun(t, clone, "git", "rev-parse", "HEAD"))

	// The "GitHub" side: a local bare seeded with the same base, plus the
	// mirror link (localProvider.RemoteURL resolves to this path).
	ghBare := filepath.Join(srv.ghRoot, ghOwner, ghRepoName+".git")
	if err := os.MkdirAll(filepath.Dir(ghBare), 0o755); err != nil {
		t.Fatal(err)
	}
	mustRun(t, "", "git", "init", "-q", "--bare", ghBare)
	mustRun(t, "", "git", "--git-dir", ghBare, "fetch", "-q", clone, baseSHA)
	mustRun(t, "", "git", "--git-dir", ghBare, "update-ref", "refs/heads/main", baseSHA)
	setGitHubLink(t, srv, ns, ghRepoName, registry.GitHubLink{
		Owner: ghOwner, Repo: ghRepoName, RepoID: localRepoIDLike(ghOwner, ghRepoName),
		InstallationID: 1, MirrorEnabled: true,
	})

	gs := func(args ...string) string {
		t.Helper()
		out, err := runGSHome(srv.home, clone, args...)
		if err != nil {
			t.Fatalf("gs %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return out
	}
	gitClone := func(args ...string) string {
		t.Helper()
		return strings.TrimSpace(mustRunHome(t, srv.home, clone, "git", args...))
	}
	ghMain := func() string {
		t.Helper()
		return strings.TrimSpace(mustRun(t, "", "git", "--git-dir", ghBare, "rev-parse", "refs/heads/main"))
	}

	// --- 1. Stack of two reviews; gs push mirrors the branch ---------------
	gitClone("checkout", "-q", "-b", "feat")
	writeFile(t, clone, "a.txt", "a\n")
	gitClone("add", "a.txt")
	gs("commit", "-m", "add a")
	writeFile(t, clone, "b.txt", "b\n")
	gitClone("add", "b.txt")
	gs("commit", "-m", "add b")
	gs("push")
	gs("review", "create", "HEAD~2..HEAD~1", "-t", "mirror-e2e: part 1")
	gs("review", "create", "HEAD~1..HEAD", "-t", "mirror-e2e: part 2")

	branchTip := gitClone("rev-parse", "HEAD")
	waitForCondition(t, 20*time.Second, "branch feat mirrored", func() bool {
		out, err := exec.Command("git", "--git-dir", ghBare, "rev-parse", "refs/heads/feat").CombinedOutput()
		return err == nil && strings.TrimSpace(string(out)) == branchTip
	})

	// --- 2. Healthy stack submit: mirror follows, no warning ---------------
	// This mirror-only fixture has no CI webhook or required-check config, so
	// the repository owner uses the documented bootstrap override.
	out := gs("submit", "--stack", "--skip-checks")
	if strings.Contains(out, "warning:") {
		t.Fatalf("healthy submit printed a mirror warning:\n%s", out)
	}
	serverMain := strings.Fields(gitClone("ls-remote", "origin", "refs/heads/main"))[0]
	waitForCondition(t, 20*time.Second, "mirror main at landed tip", func() bool {
		return ghMain() == serverMain
	})

	// --- 3. A commit made on GitHub directly (a CMS) ------------------------
	commitOnGitHub := func(msg string) string {
		t.Helper()
		tree := strings.TrimSpace(mustRun(t, "", "git", "--git-dir", ghBare, "rev-parse", "refs/heads/main^{tree}"))
		sha := strings.TrimSpace(gitWithEnv(t, ghBare,
			[]string{
				"GIT_AUTHOR_NAME=Octo", "GIT_AUTHOR_EMAIL=octo@example.com",
				"GIT_COMMITTER_NAME=Octo", "GIT_COMMITTER_EMAIL=octo@example.com",
			},
			"commit-tree", tree, "-p", ghMain(), "-m", msg))
		mustRun(t, "", "git", "--git-dir", ghBare, "update-ref", "refs/heads/main", sha)
		return sha
	}
	cms := commitOnGitHub("commit made on GitHub")

	// --- 4. Next land goes on top of it and reaches GitHub ------------------
	newStack := func(branch, file string) {
		t.Helper()
		gitClone("checkout", "-q", "main")
		gitClone("pull", "-q", "origin", "main")
		gitClone("checkout", "-q", "-b", branch)
		writeFile(t, clone, file, file+"\n")
		gitClone("add", file)
		gs("commit", "-m", "add "+file)
		gs("push")
		gs("review", "create", "-t", "mirror-e2e: "+branch)
	}
	newStack("feat2", "c.txt")
	out = gs("submit", "--stack", "--skip-checks")
	if strings.Contains(out, "warning:") {
		t.Fatalf("land over a GitHub commit printed a warning:\n%s", out)
	}
	serverMain = strings.Fields(gitClone("ls-remote", "origin", "refs/heads/main"))[0]
	if got := ghMain(); got != serverMain {
		t.Fatalf("mirror main = %s; want the land %s, pushed before the land returned", got, serverMain)
	}
	if parent := strings.TrimSpace(mustRun(t, "", "git", "--git-dir", ghBare, "rev-parse", serverMain+"^")); parent != cms {
		t.Fatalf("land sits on %s; want on GitHub's commit %s", parent, cms)
	}

	// --- 5. Wedge main: GitHub refuses its pushes (a protection rule) -------
	hook := filepath.Join(ghBare, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nwhile read old new ref; do\n  if [ \"$ref\" = refs/heads/main ]; then echo protected >&2; exit 1; fi\ndone\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	newStack("feat2b", "c2.txt")
	out = gs("submit", "--stack", "--skip-checks")
	if !strings.Contains(out, "the land is on GitStack, but GitHub does not have it yet") {
		t.Fatalf("wedged submit did not warn about the mirror failure:\n%s", out)
	}
	if !strings.Contains(out, "next: gs repo resync-github") || !strings.Contains(out, "gs repo mirror-status") {
		t.Fatalf("wedged submit did not give the next commands:\n%s", out)
	}
	if got := ghMain(); got != serverMain {
		t.Fatalf("mirror main = %s; want it left at %s", got, serverMain)
	}

	// --- 6. Per-ref status: an unrelated branch push doesn't mask main -----
	// The mirror queue retries a refused push a few times before it records
	// the failure.
	waitForCondition(t, 90*time.Second, "main recorded failing", func() bool {
		out, err := runGSHome(srv.home, clone, "repo", "mirror-status")
		return err == nil && strings.Contains(out, "failing")
	})
	gitClone("checkout", "-q", "-b", "feat3")
	writeFile(t, clone, "d.txt", "d\n")
	gitClone("add", "d.txt")
	gs("commit", "-m", "add d")
	pushOut := gs("push")
	if !strings.Contains(pushOut, "GitHub mirror failing for main") {
		t.Fatalf("gs push did not warn about the failing main mirror:\n%s", pushOut)
	}
	statusOut := gs("repo", "mirror-status")
	if !strings.Contains(statusOut, "failing") || !strings.Contains(statusOut, "main") {
		t.Fatalf("mirror-status does not show main failing:\n%s", statusOut)
	}
	// feat3 itself mirrors fine — and that success must not clear main.
	feat3Tip := gitClone("rev-parse", "HEAD")
	waitForCondition(t, 20*time.Second, "feat3 mirrored", func() bool {
		out, err := exec.Command("git", "--git-dir", ghBare, "rev-parse", "refs/heads/feat3").CombinedOutput()
		return err == nil && strings.TrimSpace(string(out)) == feat3Tip
	})
	statusOut = gs("repo", "mirror-status")
	if !strings.Contains(statusOut, "failing") {
		t.Fatalf("main's failure was masked by feat3's success:\n%s", statusOut)
	}
	// GitHub takes pushes again, but someone committed on its main meanwhile.
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	oob := commitOnGitHub("out-of-band commit on GitHub")
	statusOut = gs("repo", "mirror-status")
	if !strings.Contains(statusOut, "changed outside GitStack") || !strings.Contains(statusOut, "resync-github --force main") {
		t.Fatalf("mirror-status does not say main was changed on GitHub and how to force it:\n%s", statusOut)
	}

	// --- 7. Resync: a plain resync leaves GitHub's out-of-band main alone,
	// naming it with --force recovers, then status is clean ----------------
	resyncOut := gs("repo", "resync-github")
	if !strings.Contains(resyncOut, "main") || !strings.Contains(resyncOut, "--force main") {
		t.Fatalf("plain resync did not list main as left alone:\n%s", resyncOut)
	}
	time.Sleep(time.Second)
	if got := ghMain(); got != oob {
		t.Fatalf("plain resync overwrote GitHub's out-of-band main: %s", got)
	}
	resyncOut = gs("repo", "resync-github", "--force", "main")
	if !strings.Contains(resyncOut, "mirror-status") {
		t.Fatalf("resync output missing the mirror-status hint:\n%s", resyncOut)
	}
	serverMain2 := strings.Fields(gitClone("ls-remote", "origin", "refs/heads/main"))[0]
	waitForCondition(t, 30*time.Second, "resync forced mirror main", func() bool {
		return ghMain() == serverMain2
	})
	waitForCondition(t, 30*time.Second, "mirror-status clean after resync", func() bool {
		out, err := runGSHome(srv.home, clone, "repo", "mirror-status")
		return err == nil && !strings.Contains(out, "failing")
	})
}

// waitForCondition polls cond until true or the deadline expires.
func waitForCondition(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
