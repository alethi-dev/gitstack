package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/config"
)

// TestEnvTokenGitCredential runs the credential lookup git does on a push:
// with GS_TOKEN set, the helper gs injects answers for GS_SERVER with the
// env token, even though the global git config still lists the helper an
// older login installed for that server.
func TestEnvTokenGitCredential(t *testing.T) {
	home := setupFreezeTest(t)
	gitConfig := filepath.Join(t.TempDir(), "gitconfig")
	t.Setenv("GIT_CONFIG_GLOBAL", gitConfig)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv(config.ProfileEnv, "")
	resetGitConfigEnv(t)
	// A stored login for the same server, with its persisted helper.
	gsDir := filepath.Join(home, ".config", "gs")
	if err := os.MkdirAll(gsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(gsDir, "credential-helper.sh")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\necho username=gs\necho password=stored-tok\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"", "!" + helper} {
		if out, err := exec.Command("git", "config", "--global", "--add", "credential.https://srv.example.helper", v).CombinedOutput(); err != nil {
			t.Fatalf("git config: %v\n%s", err, out)
		}
	}

	fill := func() string {
		t.Helper()
		cmd := exec.Command("git", "credential", "fill")
		cmd.Stdin = strings.NewReader("protocol=https\nhost=srv.example\n\n")
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git credential fill: %v", err)
		}
		return string(out)
	}
	if got := fill(); !strings.Contains(got, "password=stored-tok\n") {
		t.Fatalf("without GS_TOKEN: %q; want the stored token", got)
	}

	t.Setenv(config.TokenEnv, "env-tok")
	t.Setenv(config.ServerEnv, "https://srv.example")
	freezeProfileEnv()
	got := fill()
	if !strings.Contains(got, "password=env-tok\n") || !strings.Contains(got, "username=gs\n") {
		t.Errorf("with GS_TOKEN: %q; want username=gs and the env token", got)
	}
	// The helper itself reads $GS_TOKEN; the token is not in its value.
	for _, k := range []string{"GIT_CONFIG_VALUE_0", "GIT_CONFIG_VALUE_1"} {
		if v := os.Getenv(k); strings.Contains(v, "env-tok") {
			t.Errorf("the token is in the helper's config value: %s = %q", k, v)
		}
	}
}

func TestEnvTokenLeavesOtherServersAlone(t *testing.T) {
	setupFreezeTest(t)
	resetGitConfigEnv(t)
	t.Setenv(config.TokenEnv, "env-tok")
	t.Setenv(config.ServerEnv, "https://srv.example/")
	freezeProfileEnv()
	// Two helper entries, then the first-request header and its redirect
	// guard (applyGitAuthHeader), all scoped to GS_SERVER.
	if got := os.Getenv("GIT_CONFIG_COUNT"); got != "4" {
		t.Fatalf("GIT_CONFIG_COUNT = %q; want 4", got)
	}
	want := map[string]string{
		"GIT_CONFIG_KEY_0": "credential.https://srv.example.helper",
		"GIT_CONFIG_KEY_1": "credential.https://srv.example.helper",
		"GIT_CONFIG_KEY_2": "http.https://srv.example/.extraHeader",
		"GIT_CONFIG_KEY_3": "http.https://srv.example/.followRedirects",
	}
	for k, v := range want {
		if got := os.Getenv(k); got != v {
			t.Errorf("%s = %q; want %q", k, got, v)
		}
	}
}
