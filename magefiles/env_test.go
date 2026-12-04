//go:build mage

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRenderSandboxEnv(t *testing.T) {
	p, _ := resolveProfile("sandbox", "/repo")
	p.Port = 18481 // resolveProfile no longer sets Port; render needs a concrete one
	got := renderSandboxEnv(p, "test-secret-key")
	must := []string{
		"GITSTACK_LISTEN=\"127.0.0.1:18481\"",
		"GITSTACK_PUBLIC_URL=\"http://127.0.0.1:18481\"",
		"GITSTACK_DEV_AUTH=true",
		"GITSTACK_SIGNUP_MODE=open",
		"GITSTACK_GH_APP_MODE=local",
		"GITSTACK_GH_APP_LOCAL_REPO_ROOT=\"" + p.GitHubDir + "\"",
		// main now requires GITSTACK_SECRET_KEY or the server refuses to start.
		"GITSTACK_SECRET_KEY=\"test-secret-key\"",
	}
	for _, m := range must {
		if !strings.Contains(got, m) {
			t.Errorf("env missing %q in:\n%s", m, got)
		}
	}
}

// The sandbox's GitHub sign-in uses the stand-in, which the server runs
// only beside dev login: the env file must keep it on.
func TestSandboxGitHubSignIn(t *testing.T) {
	if !slices.Contains(sandboxServerEnv, "GITSTACK_GH_OAUTH_MODE=local") {
		t.Fatalf("sandbox server env %v lacks the GitHub stand-in", sandboxServerEnv)
	}
	p, _ := resolveProfile("sandbox", "/repo")
	p.Port = 18481
	if got := renderSandboxEnv(p, "k"); !strings.Contains(got, "GITSTACK_DEV_AUTH=true") {
		t.Fatalf("the stand-in needs dev login, which the env file does not set:\n%s", got)
	}
}

func TestRenderSandboxEnvTLS(t *testing.T) {
	p, _ := resolveProfile("sandbox", "/repo")
	p.Port, p.Scheme = 18481, "https"
	got := renderSandboxEnv(p, "k")
	for _, m := range []string{
		"GITSTACK_PUBLIC_URL=\"https://127.0.0.1:18481\"",
		"GITSTACK_LISTEN=\"127.0.0.1:18481\"",
		"GITSTACK_TLS_CERT_FILE=\"" + tlsCertFile(p) + "\"",
		"GITSTACK_TLS_KEY_FILE=\"" + tlsKeyFile(p) + "\"",
		"GITSTACK_GH_APP_SETUP_URL=\"https://127.0.0.1:18481/github/install/callback\"",
	} {
		if !strings.Contains(got, m) {
			t.Errorf("env missing %q in:\n%s", m, got)
		}
	}
	// A plain-http sandbox must not name certificate files: the server would
	// then serve TLS on a URL the env advertises as http.
	p.Scheme = "http"
	if plain := renderSandboxEnv(p, "k"); strings.Contains(plain, "GITSTACK_TLS_") {
		t.Errorf("http env names TLS files:\n%s", plain)
	}
}

func TestResolveSandboxScheme(t *testing.T) {
	p, _ := resolveProfile("sandbox", t.TempDir())
	if got, err := resolveSandboxScheme(p); got != "" || err != nil {
		t.Fatalf("no env file: got (%q, %v), want undecided", got, err)
	}
	if err := os.MkdirAll(p.ServerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for scheme, want := range map[string]string{"https": "https", "http": "http"} {
		p.Port, p.Scheme = 20001, scheme
		if err := os.WriteFile(p.EnvFile, []byte(renderSandboxEnv(p, "k")), 0o600); err != nil {
			t.Fatal(err)
		}
		p.Scheme = ""
		if got, err := resolveSandboxScheme(p); got != want || err != nil {
			t.Errorf("%s env: got (%q, %v), want %q", scheme, got, err, want)
		}
		p.Scheme = want
		if got := p.BaseURL(); got != want+"://127.0.0.1:20001" {
			t.Errorf("BaseURL = %q", got)
		}
	}
}

func TestNewSecretKey(t *testing.T) {
	a, err := newSecretKey()
	if err != nil {
		t.Fatal(err)
	}
	if len(a) < 32 {
		t.Errorf("secret key too short: %q (%d chars)", a, len(a))
	}
	b, _ := newSecretKey()
	if a == b {
		t.Errorf("two secret keys identical: %q", a)
	}
}

func TestReadEnvValue(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "x.env")
	os.WriteFile(f, []byte("GITSTACK_LISTEN=\"127.0.0.1:9999\"\nOTHER=1\n"), 0o600)
	got, err := readEnvValue(f, "GITSTACK_LISTEN")
	if err != nil {
		t.Fatal(err)
	}
	if got != "127.0.0.1:9999" {
		t.Errorf("got %q; want 127.0.0.1:9999", got)
	}
}

func TestUnsetEnvKeepsShellAndEnvFileValues(t *testing.T) {
	envFile := filepath.Join(t.TempDir(), "sandbox.env")
	if err := os.WriteFile(envFile, []byte("GITSTACK_PLAN_ENFORCE=true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITSTACK_TEST_SHELL_SET", "1")
	got := unsetEnv([]string{"GITSTACK_HOSTED=true", "GITSTACK_PLAN_ENFORCE=false", "GITSTACK_TEST_SHELL_SET=0"}, envFile)
	if want := []string{"GITSTACK_HOSTED=true"}; !slices.Equal(got, want) {
		t.Fatalf("unsetEnv = %v, want %v", got, want)
	}
}
