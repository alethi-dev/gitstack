//go:build mage

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

// testProcsEnv overrides how many test binaries (unit) or tests (integration)
// run at once.
const testProcsEnv = "GITSTACK_TEST_PROCS"

// testAll dispatches the Go test subcommands. Every one runs with capped
// parallelism: go test defaults to one package or test per CPU, and nearly
// every package here forks git, gs, or a server per test, so an uncapped run
// saturates the machine. Several agents or worktrees testing at once multiply
// that.
func testAll(ctx context.Context) error {
	sub, rest := GetConfig(ctx).sub()
	switch sub {
	case "-h", "--help", "help":
		return helpFor("test")
	}
	root, err := repoRoot(ctx)
	if err != nil {
		return err
	}
	procs, err := testProcs()
	if err != nil {
		return err
	}
	switch sub {
	case "unit", "":
		return testUnit(ctx, root, procs, rest)
	case "changed":
		return testChanged(ctx, root, rest)
	case "integration":
		return testIntegration(ctx, root, procs, rest)
	case "all":
		if err := testUnit(ctx, root, procs, nil); err != nil {
			return err
		}
		return testIntegration(ctx, root, procs, nil)
	default:
		return unknownSub("test", sub)
	}
}

// testUnit runs the unit tests (the integration suite is build-tagged out),
// at most procs packages at a time, each running at most half the CPUs'
// parallel tests ($GITSTACK_TEST_PROCS). args replaces the default ./...
// pattern.
func testUnit(ctx context.Context, root string, procs int, args []string) error {
	if len(args) == 0 {
		args = []string{"./..."}
	}
	parallel, err := testProcs()
	if err != nil {
		return err
	}
	env, cleanup, err := testEnv()
	if err != nil {
		return err
	}
	defer cleanup()
	goArgs := append([]string{"test", "-p", strconv.Itoa(procs), "-parallel", strconv.Itoa(parallel)}, args...)
	return cmd.Run(ctx, cmd.WithDir(root), cmd.WithEnv(env...), cmd.WithCMD("go", goArgs...))
}

// testIntegration runs the integration suite with at most procs tests at a
// time. args are extra go test flags (e.g. -run TestAmendMidStack).
func testIntegration(ctx context.Context, root string, procs int, args []string) error {
	env, cleanup, err := testEnv()
	if err != nil {
		return err
	}
	defer cleanup()
	goArgs := append([]string{"test", "-tags", "integration", "-parallel", strconv.Itoa(procs),
		"./test/integration/"}, args...)
	return cmd.Run(ctx, cmd.WithDir(root), cmd.WithEnv(env...), cmd.WithCMD("go", goArgs...))
}

// testEnv is the environment for every go test run mage starts: no fsync, a
// throwaway global git config, and on macOS the real git ahead of the
// /usr/bin/git launcher. The cleanup removes the scratch dir behind the last
// two.
func testEnv() ([]string, func(), error) {
	dir, err := os.MkdirTemp("", "gs-mage-test-")
	if err != nil {
		return nil, nil, errors.Wrap(err, "test env dir")
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	env := noFsyncEnv()
	cfg, err := isolatedGitConfigEnv(dir)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	env = append(env, cfg...)
	path, err := directGitPathEnv(dir)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return append(env, path...), cleanup, nil
}

// noFsyncEnv turns off git's fsync for every git the tests run (except the
// server's, which scrubs GIT_*). Test repos are throwaway, and skipping the
// flushes cut a git-heavy package's wall time by about a fifth. Env-scoped
// config wins over the GIT_CONFIG_GLOBAL=/dev/null many helpers pin. A caller
// that already set GIT_CONFIG_COUNT keeps its own config.
func noFsyncEnv() []string {
	if os.Getenv("GIT_CONFIG_COUNT") != "" {
		return nil
	}
	return []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.fsync", "GIT_CONFIG_VALUE_0=none"}
}

// isolatedGitConfigEnv points test-side git at a global config holding only a
// test identity, and skips the system config. Without it the developer's own
// ~/.gitconfig applies to every commit a fixture makes: commit.gpgsign alone
// ran ssh-keygen hundreds of times per run and signed test commits with a
// real key. CI has no such config, so this also makes local runs match CI. A
// caller that already set GIT_CONFIG_GLOBAL keeps it.
func isolatedGitConfigEnv(dir string) ([]string, error) {
	if os.Getenv("GIT_CONFIG_GLOBAL") != "" {
		return nil, nil
	}
	path := filepath.Join(dir, "gitconfig")
	body := "[user]\n\tname = GitStack Test\n\temail = test@gitstack.invalid\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		return nil, errors.Wrap(err, "write test gitconfig")
	}
	return []string{"GIT_CONFIG_GLOBAL=" + path, "GIT_CONFIG_NOSYSTEM=1"}, nil
}

// directGitPathEnv puts the real git binary first on PATH when the git found
// there is Apple's /usr/bin/git, which is a launcher that resolves the Xcode
// toolchain and then execs the real git. Tests spawn tens of thousands of
// git processes, and the launcher roughly tripled the cost of each one
// (about 11ms against 3.5ms per call). Anywhere else PATH is left alone.
//
// The link must not sit in a directory named bin: git derives its install
// prefix from its own path, so a link at <tmp>/bin/git would look for its
// helpers and templates under <tmp>. Elsewhere it falls back to the prefix it
// was built with. The link is used only if it reports the same exec path as
// the real binary.
func directGitPathEnv(dir string) ([]string, error) {
	if runtime.GOOS != "darwin" {
		return nil, nil
	}
	if found, err := exec.LookPath("git"); err != nil || found != "/usr/bin/git" {
		return nil, nil
	}
	out, err := exec.Command("xcrun", "-f", "git").Output()
	if err != nil {
		return nil, nil // no Xcode toolchain to point at; keep the launcher
	}
	real := strings.TrimSpace(string(out))
	linkDir := filepath.Join(dir, "direct-git")
	if err := os.Mkdir(linkDir, 0o700); err != nil {
		return nil, errors.Wrap(err, "test git link dir")
	}
	link := filepath.Join(linkDir, "git")
	if err := os.Symlink(real, link); err != nil {
		return nil, errors.Wrap(err, "link real git")
	}
	want, err := exec.Command(real, "--exec-path").Output()
	if err != nil {
		return nil, nil
	}
	got, err := exec.Command(link, "--exec-path").Output()
	if err != nil || string(got) != string(want) {
		return nil, nil
	}
	return []string{"PATH=" + linkDir + string(os.PathListSeparator) + os.Getenv("PATH")}, nil
}

// testProcs is GITSTACK_TEST_PROCS when set, else half the CPUs (at least 2),
// leaving room for the git and server processes each test spawns.
func testProcs() (int, error) {
	if v := os.Getenv(testProcsEnv); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return 0, errors.Errorf("%s=%q: want a positive integer", testProcsEnv, v)
		}
		return n, nil
	}
	return max(2, runtime.NumCPU()/2), nil
}
