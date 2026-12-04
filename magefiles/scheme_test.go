//go:build mage

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// envMap parses dotenv content into key -> raw value.
func envMap(content string) map[string]string {
	m := map[string]string{}
	for _, line := range strings.Split(content, "\n") {
		if k := envKey(line); k != "" {
			_, v, _ := strings.Cut(line, "=")
			m[k] = v
		}
	}
	return m
}

func TestRewriteEnvScheme(t *testing.T) {
	p, _ := resolveProfile("sandbox", "/repo")
	p.Port, p.Scheme = 20001, "http"
	httpEnv := renderSandboxEnv(p, "keep-this-key") + "# a comment\nOPERATOR_EXTRA=1\n"

	p.Scheme = "https"
	httpsEnv := rewriteEnvOrigin(httpEnv, p)
	got := envMap(httpsEnv)
	want := envMap(renderSandboxEnv(p, "keep-this-key"))
	want["OPERATOR_EXTRA"] = "1"
	if len(got) != len(want) {
		t.Errorf("http->https keys = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("http->https %s = %q, want %q", k, got[k], v)
		}
	}
	if !strings.Contains(httpsEnv, "# a comment\n") {
		t.Errorf("comment dropped:\n%s", httpsEnv)
	}

	// And back: the TLS files go, the URLs return to http, and everything
	// else (above all the secret key) is untouched.
	p.Scheme = "http"
	back := rewriteEnvOrigin(httpsEnv, p)
	if got, want := envMap(back), envMap(httpEnv); len(got) != len(want) {
		t.Errorf("https->http keys = %v, want %v", got, want)
	} else {
		for k, v := range want {
			if got[k] != v {
				t.Errorf("https->http %s = %q, want %q", k, got[k], v)
			}
		}
	}
	if strings.Contains(back, "GITSTACK_TLS_") {
		t.Errorf("https->http kept TLS files:\n%s", back)
	}
	// Rewriting to the scheme a file already has changes nothing.
	if again := rewriteEnvOrigin(back, p); again != back {
		t.Errorf("same-scheme rewrite changed the file:\n%s\nvs\n%s", again, back)
	}
}

func TestSwitchSandboxSchemeNoops(t *testing.T) {
	p, _ := resolveProfile("sandbox", t.TempDir())
	p.Port = 20001
	for _, scheme := range []string{"", "http"} {
		p.Scheme = scheme
		if err := switchSandboxOrigin(context.Background(), &p, "http", ""); err != nil {
			t.Fatalf("scheme %q: %v", scheme, err)
		}
	}
	if _, err := os.Stat(p.EnvFile); !os.IsNotExist(err) {
		t.Fatalf("a no-op switch touched the env file: %v", err)
	}
}

// https -> http needs no mkcert, so it runs everywhere; a sandbox with no
// users or clones exercises the env and state rewrite.
func TestSwitchSandboxSchemeToHTTP(t *testing.T) {
	p, _ := resolveProfile("sandbox", t.TempDir())
	p.Port, p.Scheme = 20001, "https"
	if err := os.MkdirAll(p.ServerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.EnvFile, []byte(renderSandboxEnv(p, "k")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeState(p.StateFile, State{Port: 20001, UIURL: p.BaseURL()}); err != nil {
		t.Fatal(err)
	}
	if err := switchSandboxOrigin(context.Background(), &p, "http", ""); err != nil {
		t.Fatal(err)
	}
	if p.Scheme != "http" {
		t.Errorf("profile scheme = %q, want http", p.Scheme)
	}
	if got, _ := resolveSandboxScheme(p); got != "http" {
		t.Errorf("env scheme after switch = %q, want http", got)
	}
	if key, _ := readEnvValue(p.EnvFile, "GITSTACK_SECRET_KEY"); key != "k" {
		t.Errorf("secret key = %q, want it preserved", key)
	}
	st, err := readState(p.StateFile)
	if err != nil || st.UIURL != "http://127.0.0.1:20001" {
		t.Errorf("state UIURL = %q (%v), want the http URL", st.UIURL, err)
	}
}

// --localhost moves the URLs to localhost and keeps everything else,
// the listen address above all: the server still binds 127.0.0.1.
func TestSwitchSandboxOriginToLocalhost(t *testing.T) {
	p, _ := resolveProfile("sandbox", t.TempDir())
	p.Port, p.Scheme = 20001, "http"
	if err := os.MkdirAll(p.ServerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.EnvFile, []byte(renderSandboxEnv(p, "k")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeState(p.StateFile, State{Port: 20001, UIURL: p.BaseURL()}); err != nil {
		t.Fatal(err)
	}
	if got, _ := resolveSandboxHost(p); got != sandboxHostIP {
		t.Fatalf("host before = %q, want %s", got, sandboxHostIP)
	}
	if err := switchSandboxOrigin(context.Background(), &p, "http", sandboxHostName); err != nil {
		t.Fatal(err)
	}
	if got, _ := resolveSandboxHost(p); got != sandboxHostName {
		t.Errorf("env host after switch = %q, want localhost", got)
	}
	for key, want := range map[string]string{
		"GITSTACK_PUBLIC_URL":       "http://localhost:20001",
		"GITSTACK_GH_APP_SETUP_URL": "http://localhost:20001/github/install/callback",
		"GITSTACK_LISTEN":           "127.0.0.1:20001",
		"GITSTACK_SECRET_KEY":       "k",
	} {
		if got, _ := readEnvValue(p.EnvFile, key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	st, err := readState(p.StateFile)
	if err != nil || st.UIURL != "http://localhost:20001" {
		t.Errorf("state UIURL = %q (%v), want the localhost URL", st.UIURL, err)
	}
	// And back with --no-localhost.
	if err := switchSandboxOrigin(context.Background(), &p, "http", sandboxHostIP); err != nil {
		t.Fatal(err)
	}
	if got, _ := readEnvValue(p.EnvFile, "GITSTACK_PUBLIC_URL"); got != "http://127.0.0.1:20001" {
		t.Errorf("GITSTACK_PUBLIC_URL after --no-localhost = %q", got)
	}
}

func TestParseSandboxFlags(t *testing.T) {
	f, err := parseSandboxFlags([]string{"--localhost"})
	if err != nil || f.localhost != 1 {
		t.Fatalf("parse = %+v, %v", f, err)
	}
	f, err = parseSandboxFlags([]string{"--no-localhost"})
	if err != nil || f.localhost != -1 {
		t.Fatalf("parse = %+v, %v", f, err)
	}
	if _, err := parseSandboxFlags([]string{"--local"}); err == nil {
		t.Fatal("an unknown flag parsed")
	}
	for _, c := range []struct {
		flag          int
		current, want string
	}{
		{0, "", sandboxHostIP},
		{0, sandboxHostName, sandboxHostName},
		{0, sandboxHostIP, sandboxHostIP},
		{1, "", sandboxHostName},
		{1, sandboxHostIP, sandboxHostName},
		{-1, sandboxHostName, sandboxHostIP},
	} {
		if got := (sandboxFlags{localhost: c.flag}).wantHost(c.current); got != c.want {
			t.Errorf("wantHost(flag %d, current %q) = %q, want %q", c.flag, c.current, got, c.want)
		}
	}
}

func TestRepointCheckouts(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	ours, theirs := filepath.Join(dir, "sandbox"), filepath.Join(dir, "other")
	git("init", "-q", ours)
	git("-C", ours, "remote", "add", "origin", "http://127.0.0.1:20001/dev/sandbox.git")
	git("init", "-q", theirs)
	git("-C", theirs, "remote", "add", "origin", "https://example.test/x.git")
	if err := os.WriteFile(filepath.Join(dir, "stray.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := repointCheckouts(context.Background(), dir, "http://127.0.0.1:20001", "https://127.0.0.1:20001"); err != nil {
		t.Fatal(err)
	}
	if got := git("-C", ours, "remote", "get-url", "origin"); got != "https://127.0.0.1:20001/dev/sandbox.git" {
		t.Errorf("seeded clone origin = %q", got)
	}
	if got := git("-C", theirs, "remote", "get-url", "origin"); got != "https://example.test/x.git" {
		t.Errorf("unrelated origin rewritten to %q", got)
	}
}
