package gitcmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// hasEnv reports whether env contains an entry with the given key (any value).
func hasEnvKey(env []string, key string) bool {
	prefix := key + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return true
		}
	}
	return false
}

func envValue(env []string, key string) (string, bool) {
	prefix := key + "="
	// Later entries win, mirroring git/exec semantics.
	val, found := "", false
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			val, found = strings.TrimPrefix(kv, prefix), true
		}
	}
	return val, found
}

func TestBaseEnvDropsAmbientGitVariables(t *testing.T) {
	// Ambient GIT_* variables an operator's shell (or an attacker-influenced
	// parent process) might carry. None may survive into the sanitized env.
	t.Setenv("GIT_CONFIG_GLOBAL", "/tmp/attacker-global")
	t.Setenv("GIT_CONFIG_SYSTEM", "/tmp/attacker-system")
	t.Setenv("GIT_EXTERNAL_DIFF", "/tmp/attacker-diff")
	t.Setenv("GIT_SSH_COMMAND", "ssh -oProxyCommand=payload")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.pager")
	t.Setenv("GIT_CONFIG_VALUE_0", "payload")
	t.Setenv("GIT_DIR", "/tmp/attacker-dir")
	t.Setenv("GIT_ALTERNATE_OBJECT_DIRECTORIES", "/tmp/evil")
	t.Setenv("PATH", "/usr/bin:/bin")

	env := BaseEnv()

	// The pinned, server-controlled values.
	if v, ok := envValue(env, "GIT_CONFIG_GLOBAL"); !ok || v != os.DevNull {
		t.Fatalf("GIT_CONFIG_GLOBAL = %q, want %q", v, os.DevNull)
	}
	if v, ok := envValue(env, "GIT_CONFIG_SYSTEM"); !ok || v != os.DevNull {
		t.Fatalf("GIT_CONFIG_SYSTEM = %q, want %q", v, os.DevNull)
	}
	if v, ok := envValue(env, "GIT_CONFIG_NOSYSTEM"); !ok || v != "1" {
		t.Fatalf("GIT_CONFIG_NOSYSTEM = %q, want 1", v)
	}
	if v, ok := envValue(env, "GIT_TERMINAL_PROMPT"); !ok || v != "0" {
		t.Fatalf("GIT_TERMINAL_PROMPT = %q, want 0", v)
	}
	if v, ok := envValue(env, "GIT_PAGER"); !ok || v != "cat" {
		t.Fatalf("GIT_PAGER = %q, want cat", v)
	}

	// The dangerous ambient variables must be gone entirely.
	for _, k := range []string{
		"GIT_EXTERNAL_DIFF", "GIT_SSH_COMMAND", "GIT_CONFIG_COUNT",
		"GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0", "GIT_DIR",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES",
	} {
		if hasEnvKey(env, k) {
			t.Errorf("sanitized env still carries ambient %s", k)
		}
	}

	// A non-GIT inherited variable git needs (PATH) survives.
	if v, ok := envValue(env, "PATH"); !ok || v == "" {
		t.Errorf("PATH not inherited into sanitized env")
	}
}

func TestCommandHooksDisabledByDefault(t *testing.T) {
	cmd := Command(context.Background(), Options{GitDir: "/repo.git"}, "log")
	joined := strings.Join(cmd.Args, " ")
	if !strings.Contains(joined, "-c core.hooksPath="+os.DevNull) {
		t.Fatalf("default command missing hooks-disabled flag: %v", cmd.Args)
	}
}

func TestCommandReceivePackHooksExplicitDir(t *testing.T) {
	cmd := Command(context.Background(), Options{
		Hooks:    HooksEnabled,
		HooksDir: "/repo.git/hooks",
	}, "receive-pack", "/repo.git")
	joined := strings.Join(cmd.Args, " ")
	if !strings.Contains(joined, "-c core.hooksPath=/repo.git/hooks") {
		t.Fatalf("receive-pack command missing explicit hooks dir: %v", cmd.Args)
	}
	if strings.Contains(joined, "core.hooksPath="+os.DevNull) {
		t.Fatalf("receive-pack command should not disable hooks: %v", cmd.Args)
	}
}

func TestCommandNetworkProtocolPolicy(t *testing.T) {
	cmd := Command(context.Background(), Options{GitDir: "/repo.git", Network: true},
		"fetch", "https://example.com/x.git")
	joined := strings.Join(cmd.Args, " ")
	for _, want := range []string{
		"-c protocol.allow=never",
		"-c protocol.https.allow=always",
		"-c protocol.file.allow=always",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("network command missing %q: %v", want, cmd.Args)
		}
	}

	// A non-network command must NOT carry protocol policy.
	local := Command(context.Background(), Options{GitDir: "/repo.git"}, "rev-parse", "HEAD")
	if strings.Contains(strings.Join(local.Args, " "), "protocol.allow") {
		t.Errorf("local command should not set protocol policy: %v", local.Args)
	}
}

func TestCommandWaitDelay(t *testing.T) {
	cmd := Command(context.Background(), Options{WaitDelay: 10 * time.Second}, "version")
	if cmd.WaitDelay != 10*time.Second {
		t.Errorf("WaitDelay = %v; want 10s", cmd.WaitDelay)
	}

	// The zero value keeps the historical wait-indefinitely behavior.
	plain := Command(context.Background(), Options{}, "version")
	if plain.WaitDelay != 0 {
		t.Errorf("default WaitDelay = %v; want 0", plain.WaitDelay)
	}
}

func TestCommandAppendsTrustedEnv(t *testing.T) {
	cmd := Command(context.Background(), Options{Env: []string{"GIT_PROTOCOL=version=2"}}, "version")
	if v, ok := envValue(cmd.Env, "GIT_PROTOCOL"); !ok || v != "version=2" {
		t.Fatalf("trusted GIT_PROTOCOL not appended: %v", cmd.Env)
	}
	// BaseEnv hardening is still present alongside the trusted addition.
	if v, ok := envValue(cmd.Env, "GIT_CONFIG_GLOBAL"); !ok || v != os.DevNull {
		t.Fatalf("BaseEnv hardening lost when Env supplied: %v", cmd.Env)
	}
}

// --- Behavioral tests against a real git binary ---

// initBareRepoWithCommit builds a bare repo with a single commit on main and
// returns (bare, commitSHA). It uses raw git — permitted for test fixtures.
func initBareRepoWithCommit(t *testing.T) (string, string) {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "repo.git")
	run := func(args ...string) []byte {
		t.Helper()
		c := exec.Command("git", args...)
		c.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x",
			"GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z",
			"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return out
	}
	run("init", "--bare", "--initial-branch=main", bare)
	blob := strings.TrimSpace(string(func() []byte {
		c := exec.Command("git", "--git-dir", bare, "hash-object", "-w", "--stdin")
		c.Stdin = strings.NewReader("hello\n")
		out, err := c.Output()
		if err != nil {
			t.Fatalf("hash-object: %v", err)
		}
		return out
	}()))
	tree := strings.TrimSpace(string(func() []byte {
		c := exec.Command("git", "--git-dir", bare, "mktree")
		c.Stdin = strings.NewReader("100644 blob " + blob + "\tfile.txt\n")
		out, err := c.Output()
		if err != nil {
			t.Fatalf("mktree: %v", err)
		}
		return out
	}()))
	sha := strings.TrimSpace(string(run("--git-dir", bare, "commit-tree", tree, "-m", "init")))
	run("--git-dir", bare, "update-ref", "refs/heads/main", sha)
	return bare, sha
}

// TestHooksDisabledByDefaultBehavioral proves the runner does not execute a
// repository-configured hook by default, and does when receive-pack-style hook
// enablement selects the directory explicitly. The reference-transaction hook
// fires on any ref update, so `update-ref` exercises both paths without a push.
func TestHooksDisabledByDefaultBehavioral(t *testing.T) {
	bare, sha := initBareRepoWithCommit(t)
	hooksDir := filepath.Join(bare, "hooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(t.TempDir(), "hook-fired")
	hook := "#!/bin/sh\ntouch " + sentinel + "\n"
	if err := os.WriteFile(filepath.Join(hooksDir, "reference-transaction"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()

	// Default: hooks disabled → sentinel must NOT appear.
	if out, err := Command(ctx, Options{GitDir: bare}, "update-ref", "refs/heads/def", sha).CombinedOutput(); err != nil {
		t.Fatalf("update-ref (default): %v\n%s", err, out)
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("hook fired under default hooks-disabled policy (stat err=%v)", err)
	}

	// Explicit hooks dir (receive-pack path) → sentinel must appear.
	if out, err := Command(ctx, Options{GitDir: bare, Hooks: HooksEnabled, HooksDir: hooksDir},
		"update-ref", "refs/heads/enabled", sha).CombinedOutput(); err != nil {
		t.Fatalf("update-ref (hooks enabled): %v\n%s", err, out)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("hook did NOT fire when explicitly enabled: %v", err)
	}
}

// TestExternalDiffStrippedBehavioral proves an ambient GIT_EXTERNAL_DIFF cannot
// steer a runner diff into executing an external program.
func TestExternalDiffStrippedBehavioral(t *testing.T) {
	bare, sha := initBareRepoWithCommit(t)

	// A second commit so there is a diff to render.
	run := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", args...)
		c.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x",
			"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	blob2 := func() string {
		c := exec.Command("git", "--git-dir", bare, "hash-object", "-w", "--stdin")
		c.Stdin = strings.NewReader("changed\n")
		out, err := c.Output()
		if err != nil {
			t.Fatalf("hash-object: %v", err)
		}
		return strings.TrimSpace(string(out))
	}()
	tree2 := func() string {
		c := exec.Command("git", "--git-dir", bare, "mktree")
		c.Stdin = strings.NewReader("100644 blob " + blob2 + "\tfile.txt\n")
		out, err := c.Output()
		if err != nil {
			t.Fatalf("mktree: %v", err)
		}
		return strings.TrimSpace(string(out))
	}()
	sha2 := run("--git-dir", bare, "commit-tree", tree2, "-p", sha, "-m", "change")

	sentinel := filepath.Join(t.TempDir(), "extdiff-fired")
	extDiff := filepath.Join(t.TempDir(), "extdiff.sh")
	if err := os.WriteFile(extDiff, []byte("#!/bin/sh\ntouch "+sentinel+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Ambient variable the runner must strip.
	t.Setenv("GIT_EXTERNAL_DIFF", extDiff)

	if out, err := Command(context.Background(), Options{GitDir: bare},
		"diff", "--no-ext-diff", "--no-textconv", sha, sha2).CombinedOutput(); err != nil {
		t.Fatalf("diff: %v\n%s", err, out)
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("ambient GIT_EXTERNAL_DIFF was invoked despite sanitized env (stat err=%v)", err)
	}
}

// Background git gets one pack thread and a modest delta window, and runs
// under nice where the system has it; other git runs as it did.
func TestBackgroundCommand(t *testing.T) {
	plain := Command(context.Background(), Options{}, "version")
	if strings.Contains(strings.Join(plain.Args, " "), "pack.threads") || filepath.Base(plain.Path) == "nice" {
		t.Fatalf("plain git looks like background git: %v", plain.Args)
	}
	ctx := WithBackground(context.Background(), true)
	bg := Command(ctx, Options{}, "version")
	joined := strings.Join(bg.Args, " ")
	for _, want := range []string{"pack.threads=1", "pack.windowMemory=64m"} {
		if !strings.Contains(joined, want) {
			t.Errorf("background git lacks %s: %v", want, bg.Args)
		}
	}
	if nicePath() != "" && (filepath.Base(bg.Path) != "nice" || bg.Args[1] != "-n") {
		t.Errorf("background git does not run under nice: %s %v", bg.Path, bg.Args)
	}
	if out, err := bg.CombinedOutput(); err != nil || !strings.HasPrefix(string(out), "git version") {
		t.Fatalf("background git version: %v %s", err, out)
	}
	if BackgroundFrom(WithBackground(ctx, false)) {
		t.Fatal("WithBackground(false) did not turn it off")
	}
}
