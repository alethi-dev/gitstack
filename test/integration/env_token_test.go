//go:build integration

package integration_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestEnvTokenDrivesAPIAndGitTransport is the headless path: a machine with
// no gs login and no credential helper in its git config, only GS_TOKEN and
// GS_SERVER. gs must answer `gs auth token`, call the API as the token's
// user, and clone and push over git with the same token, without writing
// anything to the machine's gs or git config.
func TestEnvTokenDrivesAPIAndGitTransport(t *testing.T) {
	repo, _ := newRepoAndClone(t) // alice's repo; bob can write to it
	name := strings.TrimPrefix(repo, "alice/")

	home := t.TempDir()
	gitConfig := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(gitConfig, []byte("[user]\n\tname = bob\n\temail = bob@gitstack.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(dir string, extraEnv []string, args ...string) (string, string, error) {
		t.Helper()
		cmd := exec.Command(binGS, args...)
		cmd.Dir = gsCwd(dir)
		cmd.Env = append(os.Environ(),
			"HOME="+home,
			"GIT_CONFIG_GLOBAL="+gitConfig,
			"GS_PROFILE=",
			"GS_SKILL_REFRESH=off",
		)
		cmd.Env = append(cmd.Env, extraEnv...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}
	must := func(dir string, env []string, args ...string) string {
		t.Helper()
		stdout, stderr, err := run(dir, env, args...)
		if err != nil {
			t.Fatalf("gs %s: %v\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), err, stdout, stderr)
		}
		return stdout
	}

	// Signed out, nothing in the environment.
	stdout, stderr, err := run("", nil, "auth", "token")
	if err == nil || stdout != "" || !strings.Contains(stderr, "not signed in") {
		t.Fatalf("signed out auth token: err=%v stdout=%q stderr=%q", err, stdout, stderr)
	}

	// GS_TOKEN with no server anywhere is a clear error, and never echoes the token.
	tokenOnly := []string{"GS_TOKEN=" + bobToken, "GS_SERVER="}
	stdout, stderr, err = run("", tokenOnly, "auth", "token")
	if err == nil || !strings.Contains(stderr, "GS_SERVER") || stdout != "" {
		t.Fatalf("GS_TOKEN without GS_SERVER: err=%v stdout=%q stderr=%q", err, stdout, stderr)
	}
	if strings.Contains(stderr, bobToken) {
		t.Fatalf("error output carries the token: %q", stderr)
	}

	env := []string{"GS_TOKEN=" + bobToken, "GS_SERVER=" + serverURL}
	if got := must("", env, "auth", "token"); got != bobToken+"\n" {
		t.Fatalf("auth token = %q; want bob's token and a newline", got)
	}
	if got := must("", env, "auth", "token", "--json"); !strings.Contains(got, `"server":"`+serverURL+`"`) ||
		!strings.Contains(got, `"source":"GS_TOKEN"`) {
		t.Errorf("auth token --json = %s", got)
	}
	if got := must("", env, "whoami"); !strings.Contains(got, "Signed in as bob") {
		t.Errorf("whoami = %q; want bob", got)
	}

	// Raw git in the same environment has no credential: the repo is
	// private, so what follows authenticates only through gs.
	raw := exec.Command("git", "ls-remote", serverURL+"/"+repo+".git")
	raw.Env = append(os.Environ(), "HOME="+home, "GIT_CONFIG_GLOBAL="+gitConfig, "GIT_TERMINAL_PROMPT=0")
	raw.Env = append(raw.Env, env...)
	if out, err := raw.CombinedOutput(); err == nil {
		t.Fatalf("raw git ls-remote succeeded without a credential helper:\n%s", out)
	}

	// Git transport: clone, then push a review, as bob.
	clone := filepath.Join(t.TempDir(), "clone")
	must("", env, "clone", repo, clone)
	must(clone, env, "switch", "-c", "env-token")
	writeFile(t, clone, "env.txt", "pushed with GS_TOKEN\n")
	must(clone, env, "add", "env.txt")
	must(clone, env, "commit", "-m", "env: a file pushed with GS_TOKEN")
	must(clone, env, "review", "create", "-t", "env token review")
	must(clone, env, "fetch", "origin")

	bare := serverBare(t, suiteServer(), "alice", name)
	tip := strings.TrimSpace(mustGitIn(t, clone, "rev-parse", "HEAD"))
	out, err := exec.Command("git", "--git-dir", bare, "rev-parse", "refs/heads/env-token").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != tip {
		t.Fatalf("server branch env-token = %q (err %v); want the pushed tip %s", out, err, tip)
	}
	author := strings.TrimSpace(mustGitIn(t, clone, "log", "-1", "--format=%ae"))
	if author != "bob@gitstack.test" {
		t.Errorf("commit author = %q", author)
	}

	// Nothing was persisted: no gs credentials, no git credential helper.
	if _, err := os.Stat(filepath.Join(home, ".config", "gs", "token")); !os.IsNotExist(err) {
		t.Errorf("GS_TOKEN wrote a token file (stat err %v)", err)
	}
	body, err := os.ReadFile(gitConfig)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "credential") {
		t.Errorf("GS_TOKEN wrote git config:\n%s", body)
	}
}
