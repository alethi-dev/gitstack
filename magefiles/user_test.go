//go:build mage

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeMkcert puts an mkcert on PATH whose -CAROOT is caRoot, holding a
// rootCA.pem, and returns that file.
func fakeMkcert(t *testing.T, caRoot string) string {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\necho '" + caRoot + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "mkcert"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.MkdirAll(caRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(caRoot, "rootCA.pem")
	if err := os.WriteFile(ca, []byte("pem"), 0o644); err != nil {
		t.Fatal(err)
	}
	return ca
}

// fakeServerBin stands in for gitstack-server, appending each invocation's
// args, '|'-joined, as one line of the returned log.
func fakeServerBin(t *testing.T, p Profile) string {
	t.Helper()
	log := filepath.Join(t.TempDir(), "calls.log")
	if err := os.MkdirAll(p.BinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s|' \"$@\" >> '" + log + "'\necho >> '" + log + "'\n"
	if err := os.WriteFile(filepath.Join(p.BinDir, "gitstack-server"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return log
}

func addTestUser(t *testing.T, p Profile, handle string) {
	t.Helper()
	if err := writeUserArtifacts(p, handle, "tok-"+handle); err != nil {
		t.Fatal(err)
	}
}

func readCalls(t *testing.T, log string) []string {
	t.Helper()
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// Every refresh rewrites each user's profile with the sandbox's current CA:
// mkcert's root on https (following a moved CAROOT), cleared on http.
func TestRefreshUserProfilesWritesCAFile(t *testing.T) {
	p, _ := resolveProfile("sandbox", t.TempDir())
	p.Port, p.Scheme = 20001, "https"
	log := fakeServerBin(t, p)
	addTestUser(t, p, "dev")
	addTestUser(t, p, "dev2")

	ca := fakeMkcert(t, filepath.Join(t.TempDir(), "caroot-a"))
	if err := refreshUserProfiles(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	moved := fakeMkcert(t, filepath.Join(t.TempDir(), "caroot-b"))
	if err := refreshUserProfiles(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	p.Scheme = "http"
	if err := refreshUserProfiles(t.Context(), p); err != nil {
		t.Fatal(err)
	}

	calls := readCalls(t, log)
	if len(calls) != 6 {
		t.Fatalf("got %d persist calls, want 6:\n%s", len(calls), strings.Join(calls, "\n"))
	}
	wants := []string{
		"--profile|sandbox-20001-dev|--handle|dev|--ca-file|" + ca + "|",
		"--profile|sandbox-20001-dev2|--handle|dev2|--ca-file|" + ca + "|",
		"--profile|sandbox-20001-dev|--handle|dev|--ca-file|" + moved + "|",
		"--profile|sandbox-20001-dev2|--handle|dev2|--ca-file|" + moved + "|",
		"--server|http://127.0.0.1:20001|--token|tok-dev|--profile|sandbox-20001-dev|--handle|dev|--ca-file||",
		"--server|http://127.0.0.1:20001|--token|tok-dev2|--profile|sandbox-20001-dev2|--handle|dev2|--ca-file||",
	}
	for i, want := range wants {
		if !strings.HasPrefix(calls[i], "dev|persist-gs-creds|") || !strings.Contains(calls[i], want) {
			t.Errorf("call %d = %q, want it to contain %q", i, calls[i], want)
		}
	}
	if !strings.Contains(calls[0], "--server|https://127.0.0.1:20001|") {
		t.Errorf("https call %q missing the https server", calls[0])
	}
}

// An https sandbox without mkcert's CA cannot write a profile gs could use
// inside an agent sandbox; it fails rather than dropping ca_file.
func TestPersistCredsHTTPSNeedsMkcert(t *testing.T) {
	p, _ := resolveProfile("sandbox", t.TempDir())
	p.Port, p.Scheme = 20001, "https"
	fakeServerBin(t, p)
	t.Setenv("PATH", t.TempDir())
	if err := persistCreds(t.Context(), p, "dev", "tok"); err == nil || !strings.Contains(err.Error(), "mkcert") {
		t.Fatalf("got %v, want an mkcert error", err)
	}
}
