package gitcmd

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommandNetworkFsckConfig(t *testing.T) {
	cmd := Command(context.Background(), Options{GitDir: "/repo.git", Network: true},
		"fetch", "https://example.com/x.git")
	joined := strings.Join(cmd.Args, " ")
	if !strings.Contains(joined, "-c fetch.fsckObjects=true") {
		t.Errorf("network command missing fetch.fsckObjects: %v", cmd.Args)
	}
	for _, id := range fsckDowngrades {
		if !strings.Contains(joined, "-c fetch.fsck."+id+"=warn") {
			t.Errorf("network command missing downgrade for %s: %v", id, cmd.Args)
		}
	}
	if strings.Contains(joined, "receive.fsck") {
		t.Errorf("network command should not carry receive-side fsck config: %v", cmd.Args)
	}

	// A non-network command must NOT verify objects: it never receives any.
	local := Command(context.Background(), Options{GitDir: "/repo.git"}, "rev-parse", "HEAD")
	if strings.Contains(strings.Join(local.Args, " "), "fsck") {
		t.Errorf("local command should not set fsck config: %v", local.Args)
	}
}

func TestReceiveFsckConfigMirrorsFetch(t *testing.T) {
	recv := strings.Join(ReceiveFsckConfig(), " ")
	fetch := strings.Join(FetchFsckConfig(), " ")
	if !strings.HasPrefix(recv, "-c receive.fsckObjects=true") {
		t.Errorf("receive config = %q; want receive.fsckObjects first", recv)
	}
	if !strings.HasPrefix(fetch, "-c fetch.fsckObjects=true") {
		t.Errorf("fetch config = %q; want fetch.fsckObjects first", fetch)
	}
	// Same downgrade list in both directions, only the key prefix differs.
	if strings.ReplaceAll(recv, "receive.", "fetch.") != fetch {
		t.Errorf("receive and fetch fsck config diverge:\n%s\n%s", recv, fetch)
	}
	for _, id := range fsckDowngrades {
		if !strings.Contains(recv, "-c receive.fsck."+id+"=warn") {
			t.Errorf("receive config missing downgrade for %s", id)
		}
	}
}

// A plain fsck of stored objects gets the same downgrades as a transfer.
func TestLocalFsckConfigMirrorsFetch(t *testing.T) {
	local := strings.Join(LocalFsckConfig(), " ")
	fetch := strings.TrimPrefix(strings.Join(FetchFsckConfig(), " "), "-c fetch.fsckObjects=true ")
	if strings.ReplaceAll(fetch, "fetch.fsck.", "fsck.") != local {
		t.Errorf("local and fetch fsck downgrades diverge:\n%s\n%s", local, fetch)
	}
}

// TestFsckDowngradesExcludePathSafetyChecks pins the path-safety checks that must stay at
// their (error) severity no matter how the downgrade list grows.
func TestFsckDowngradesExcludePathSafetyChecks(t *testing.T) {
	forbidden := []string{
		"gitmodulesSymlink", "gitmodulesParse", "gitmodulesName", "gitmodulesUrl",
		"gitmodulesPath", "gitmodulesLarge", "gitmodulesBlob", "gitmodulesMissing",
		"gitmodulesUpdate", "gitattributesSymlink", "gitattributesLarge",
		"gitattributesBlob", "gitattributesMissing", "gitattributesLineLength",
		"gitignoreSymlink", "mailmapSymlink", "hasDot", "hasDotdot", "hasDotgit",
		"fullPathname", "largePathname", "badParentSha1", "badTree", "badTreeSha1", "duplicateEntries",
		"treeNotSorted", "emptyName", "nulInCommit", "badDateOverflow",
	}
	have := map[string]bool{}
	for _, id := range fsckDowngrades {
		have[id] = true
	}
	for _, id := range forbidden {
		if have[id] {
			t.Errorf("fsck downgrade list must not weaken %s", id)
		}
	}
}

// --- Behavioral tests against a real git binary ---

// rawGit runs a fixture git command with a pinned identity and no ambient
// config. Raw git is permitted for test fixtures.
func rawGit(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x",
		"GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z",
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	c.Stdout = &out
	c.Stderr = &errb
	if err := c.Run(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, errb.String())
	}
	return strings.TrimSpace(out.String())
}

// fsckFixture is a bare source repo with three branches:
//
//   - refs/heads/main: a well-formed commit.
//   - refs/heads/symlink: a commit whose tree makes .gitmodules a symbolic
//     link, the object shape behind the CVE-2018-11235 client exploit.
//   - refs/heads/badtz: a commit whose ident lines carry the timezone "-0",
//     written with hash-object --literally, the way pre-1.0 git wrote them.
type fsckFixture struct {
	src                  string
	main, symlink, badtz string
}

func newFsckFixture(t *testing.T) fsckFixture {
	t.Helper()
	src := filepath.Join(t.TempDir(), "src.git")
	rawGit(t, "", "init", "--bare", "--initial-branch=main", src)
	g := func(stdin string, args ...string) string {
		return rawGit(t, stdin, append([]string{"--git-dir", src}, args...)...)
	}

	goodBlob := g("hello\n", "hash-object", "-w", "--stdin")
	goodTree := g("100644 blob "+goodBlob+"\tfile.txt\n", "mktree")
	main := g("", "commit-tree", goodTree, "-m", "good")
	g("", "update-ref", "refs/heads/main", main)

	target := g("target\n", "hash-object", "-w", "--stdin")
	evilTree := g("120000 blob "+target+"\t.gitmodules\n", "mktree")
	symlink := g("", "commit-tree", evilTree, "-m", "gitmodules symlink")
	g("", "update-ref", "refs/heads/symlink", symlink)

	raw := "tree " + goodTree + "\n" +
		"author t <t@x> 1234567890 -0\n" +
		"committer t <t@x> 1234567890 -0\n\n" +
		"bad timezone\n"
	badtz := g(raw, "hash-object", "-t", "commit", "-w", "--literally", "--stdin")
	g("", "update-ref", "refs/heads/badtz", badtz)

	return fsckFixture{src: src, main: main, symlink: symlink, badtz: badtz}
}

// newFetchDst is an empty bare repo to fetch into. Auto maintenance is off:
// since git 2.47 a fetch starts "git maintenance run --auto" detached in the
// background, which can still be writing under objects/ when the test's
// TempDir cleanup runs, failing the test with "directory not empty".
func newFetchDst(t *testing.T) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "dst.git")
	rawGit(t, "", "init", "--bare", "--initial-branch=main", dst)
	rawGit(t, "", "--git-dir", dst, "config", "maintenance.auto", "false")
	return dst
}

// networkFetch fetches one branch from the fixture into dst through the
// hardened runner and returns its stderr alongside the run error.
func networkFetch(t *testing.T, dst, src, branch string) (string, error) {
	t.Helper()
	var errb bytes.Buffer
	cmd := Command(context.Background(), Options{GitDir: dst, Network: true},
		"fetch", src, "refs/heads/"+branch+":refs/heads/"+branch)
	cmd.Stderr = &errb
	err := cmd.Run()
	return errb.String(), err
}

func refExists(t *testing.T, bare, ref string) bool {
	t.Helper()
	c := exec.Command("git", "--git-dir", bare, "rev-parse", "--verify", "--quiet", ref)
	c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
	return c.Run() == nil
}

// TestNetworkFetchFsckBehavioral proves the Network options make git verify
// what it receives: the .gitmodules symlink is refused and its ref never
// appears, while a well-formed commit and a commit carrying only downgraded
// historical noise both land. It also proves every downgrade id is one this
// git recognizes, since fetch-pack reports an unknown id on stderr.
func TestNetworkFetchFsckBehavioral(t *testing.T) {
	fx := newFsckFixture(t)
	dst := newFetchDst(t)

	stderr, err := networkFetch(t, dst, fx.src, "symlink")
	if err == nil {
		t.Fatalf("fetch of a .gitmodules symlink succeeded; want refusal\n%s", stderr)
	}
	if !strings.Contains(stderr, "gitmodulesSymlink") {
		t.Errorf("refusal did not name gitmodulesSymlink:\n%s", stderr)
	}
	if refExists(t, dst, "refs/heads/symlink") {
		t.Errorf("refs/heads/symlink was created despite the refused transfer")
	}

	stderr, err = networkFetch(t, dst, fx.src, "main")
	if err != nil {
		t.Fatalf("fetch of a well-formed commit failed: %v\n%s", err, stderr)
	}
	if strings.Contains(stderr, "unknown msg id") {
		t.Errorf("git does not recognize a downgrade id:\n%s", stderr)
	}
	if !refExists(t, dst, "refs/heads/main") {
		t.Errorf("refs/heads/main missing after a successful fetch")
	}

	stderr, err = networkFetch(t, dst, fx.src, "badtz")
	if err != nil {
		t.Fatalf("fetch of a bad-timezone commit failed despite the downgrade: %v\n%s", err, stderr)
	}
	if !strings.Contains(stderr, "badTimezone") {
		t.Errorf("downgraded badTimezone should still be reported as a warning:\n%s", stderr)
	}
	if !refExists(t, dst, "refs/heads/badtz") {
		t.Errorf("refs/heads/badtz missing after a downgraded fetch")
	}
}

// TestNetworkFetchWithoutFsckAcceptsMalformed documents the baseline the
// Network options fix: git alone does not verify received objects, so the
// same symlink commit is accepted by a plain fetch. If a future git refuses
// it by default this test, and the need for the config, both go away.
func TestNetworkFetchWithoutFsckAcceptsMalformed(t *testing.T) {
	fx := newFsckFixture(t)
	dst := newFetchDst(t)
	rawGit(t, "", "--git-dir", dst, "fetch", fx.src, "refs/heads/symlink:refs/heads/symlink")
	if !refExists(t, dst, "refs/heads/symlink") {
		t.Fatalf("baseline: plain git fetch did not accept the symlink commit")
	}
}

func TestMirrorCloneArgs(t *testing.T) {
	https := MirrorCloneArgs("https://x-access-token:t@github.com/o/r.git", "/tmp/dst.git")
	if strings.Contains(strings.Join(https, " "), "--no-local") {
		t.Errorf("https remote must not get --no-local: %v", https)
	}
	local := MirrorCloneArgs("/srv/src.git", "/tmp/dst.git")
	if !strings.Contains(strings.Join(local, " "), "--no-local") {
		t.Errorf("local path remote must get --no-local: %v", local)
	}
	for _, args := range [][]string{https, local} {
		if len(args) < 3 || args[len(args)-3] != "--" {
			t.Errorf("-- must directly precede the remote: %v", args)
		}
	}
}

// TestMirrorCloneFromLocalPathVerifies proves MirrorCloneArgs makes a clone
// from a local path go through index-pack, where fetch.fsckObjects runs: the
// fixture's .gitmodules symlink is refused and no clone is left behind. The
// same clone without --no-local succeeding is the baseline that shows why the
// flag matters: git copies a local repo by hardlink and never verifies it.
func TestMirrorCloneFromLocalPathVerifies(t *testing.T) {
	fx := newFsckFixture(t)

	dst := filepath.Join(t.TempDir(), "dst.git")
	out, err := Command(context.Background(), Options{Network: true},
		MirrorCloneArgs(fx.src, dst)...).CombinedOutput()
	if err == nil {
		t.Fatalf("mirror clone of a .gitmodules symlink succeeded; want refusal\n%s", out)
	}
	if !strings.Contains(string(out), "gitmodulesSymlink") {
		t.Errorf("refusal did not name gitmodulesSymlink:\n%s", out)
	}
	if _, statErr := os.Stat(dst); !os.IsNotExist(statErr) {
		t.Errorf("clone destination left behind after a refused clone: %v", statErr)
	}

	baseline := filepath.Join(t.TempDir(), "baseline.git")
	out, err = Command(context.Background(), Options{Network: true},
		"clone", "--mirror", "--", fx.src, baseline).CombinedOutput()
	if err != nil {
		t.Fatalf("baseline: local-path mirror clone without --no-local failed: %v\n%s", err, out)
	}
	if !refExists(t, baseline, "refs/heads/symlink") {
		t.Fatalf("baseline: hardlink clone did not carry the symlink commit; --no-local may no longer be needed")
	}
}

// ReceiveStrictArg carries every downgrade, in the form index-pack's
// --strict takes.
func TestReceiveStrictArg(t *testing.T) {
	got := ReceiveStrictArg()
	if !strings.HasPrefix(got, "--strict=zeropaddedfilemode=warn,") {
		t.Fatalf("ReceiveStrictArg() = %q", got)
	}
	for _, id := range fsckDowngrades {
		if !strings.Contains(got, strings.ToLower(id)+"=warn") {
			t.Errorf("ReceiveStrictArg() lacks %s", id)
		}
	}
}
