package login

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestMain keeps every `git config --global` this package's tests run (a
// login that installs its helper, logout and prune that remove one) out of
// the developer's global git config, whatever the caller's environment.
// Tests that inspect the file point GIT_CONFIG_GLOBAL at their own.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "gs-login-test-")
	if err != nil {
		panic(err)
	}
	os.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, "gitconfig"))
	os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// Outside any repository: profile selection reads the working
	// directory's repo (its pin, its origin), and the tests' profiles are
	// not this checkout's.
	if err := os.Chdir(dir); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// isolatedGitGlobal gives the test a fresh HOME and an empty global git
// config of its own, returning the HOME.
func isolatedGitGlobal(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	return home
}

func gitGlobal(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"config", "--global"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git config --global %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// helperValues returns the values of credential.<server>.helper in the
// test's global git config (nil when the key is absent).
func helperValues(t *testing.T, server string) []string {
	t.Helper()
	out, err := exec.Command("git", "config", "--global", "--null", "--get-all", "credential."+server+".helper").Output()
	if err != nil {
		return nil
	}
	vals := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	return vals
}

func TestPruneCredentialHelpers(t *testing.T) {
	home := isolatedGitGlobal(t)
	gsHelper := "!" + filepath.Join(home, ".config", "gs", "credential-helper.sh")
	otherHome := "!/somewhere/else/.config/gs/credential-helper.sh"

	// A live profile on https://live.example.
	if err := PersistAt(home, "https://live.example", "tok", false); err != nil {
		t.Fatal(err)
	}
	// Stale: a dead server's gs helper, written under another HOME too.
	gitGlobal(t, "--add", "credential.http://127.0.0.1:20001.helper", "")
	gitGlobal(t, "--add", "credential.http://127.0.0.1:20001.helper", gsHelper)
	gitGlobal(t, "--add", "credential.https://127.0.0.1:20002.helper", "")
	gitGlobal(t, "--add", "credential.https://127.0.0.1:20002.helper", otherHome)
	// The user's own helpers: never touched.
	gitGlobal(t, "--add", "credential.https://mine.example.helper", "osxkeychain")
	gitGlobal(t, "--add", "credential.helper", "osxkeychain")
	// A dead server's key that also carries the user's own helper: only the
	// gs value goes.
	gitGlobal(t, "--add", "credential.https://mixed.example.helper", "")
	gitGlobal(t, "--add", "credential.https://mixed.example.helper", gsHelper)
	gitGlobal(t, "--add", "credential.https://mixed.example.helper", "store")

	before := gitGlobal(t, "--list")
	var dry bytes.Buffer
	if err := PruneCredentialHelpers(&dry, true); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if after := gitGlobal(t, "--list"); after != before {
		t.Fatalf("dry run changed the config:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	for _, want := range []string{
		"would remove gs credential helper for http://127.0.0.1:20001",
		"would remove gs credential helper for https://127.0.0.1:20002",
		"would remove gs credential helper for https://mixed.example",
		"3 to remove",
	} {
		if !strings.Contains(dry.String(), want) {
			t.Errorf("dry-run output missing %q:\n%s", want, dry.String())
		}
	}
	if strings.Contains(dry.String(), "live.example") || strings.Contains(dry.String(), "mine.example") {
		t.Errorf("dry run names a key it must keep:\n%s", dry.String())
	}

	var out bytes.Buffer
	if err := PruneCredentialHelpers(&out, false); err != nil {
		t.Fatalf("prune: %v", err)
	}
	if !strings.Contains(out.String(), "removed 3") {
		t.Errorf("prune output = %q; want removed 3", out.String())
	}
	cases := map[string][]string{
		"http://127.0.0.1:20001":  nil,
		"https://127.0.0.1:20002": nil,
		"https://live.example":    {"", gsHelper},
		"https://mine.example":    {"osxkeychain"},
		"https://mixed.example":   {"", "store"},
	}
	for server, want := range cases {
		if got := helperValues(t, server); !reflect.DeepEqual(got, want) {
			t.Errorf("%s helpers = %q; want %q", server, got, want)
		}
	}
	if got := strings.TrimSpace(gitGlobal(t, "--get-all", "credential.helper")); got != "osxkeychain" {
		t.Errorf("credential.helper = %q; want osxkeychain", got)
	}

	// Nothing left to do.
	out.Reset()
	if err := PruneCredentialHelpers(&out, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "no stale gs credential helpers") {
		t.Errorf("second prune = %q", out.String())
	}
}

func TestLogoutRemovesItsCredentialHelper(t *testing.T) {
	home := isolatedGitGlobal(t)
	// /api/v1/me answers 401: nothing to revoke server-side.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	gsHelper := "!" + filepath.Join(home, ".config", "gs", "credential-helper.sh")

	// Two profiles on the same server, plus the user's own helper there.
	if err := PersistProfileAt(home, "", srv.URL, "tok-a", "", false); err != nil {
		t.Fatal(err)
	}
	if err := PersistProfileAt(home, "work", srv.URL, "tok-b", "", false); err != nil {
		t.Fatal(err)
	}
	gitGlobal(t, "--add", "credential."+srv.URL+".helper", "store")
	want := []string{"", gsHelper, "store"}
	if got := helperValues(t, srv.URL); !reflect.DeepEqual(got, want) {
		t.Fatalf("after login helpers = %q; want %q", got, want)
	}

	// The default profile still uses the server: the helper stays.
	if err := Logout("work"); err != nil {
		t.Fatalf("Logout(work): %v", err)
	}
	if got := helperValues(t, srv.URL); !reflect.DeepEqual(got, want) {
		t.Errorf("after logging out one of two profiles helpers = %q; want %q", got, want)
	}

	// The last profile on the server goes: so does gs's helper, the user's stays.
	if err := Logout(""); err != nil {
		t.Fatalf("Logout(default): %v", err)
	}
	if got, want := helperValues(t, srv.URL), []string{"", "store"}; !reflect.DeepEqual(got, want) {
		t.Errorf("after the last logout helpers = %q; want %q", got, want)
	}
}

func TestLogoutDropsKeyHoldingOnlyGSHelper(t *testing.T) {
	home := isolatedGitGlobal(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	if err := PersistProfileAt(home, "", srv.URL, "tok", "", false); err != nil {
		t.Fatal(err)
	}
	if err := Logout(""); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if got := helperValues(t, srv.URL); got != nil {
		t.Errorf("helpers after logout = %q; want the key gone", got)
	}
}
