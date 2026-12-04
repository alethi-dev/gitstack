//go:build mage

package main

import (
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRemoveSandboxGitHelpers(t *testing.T) {
	// The test's own global git config: never the developer's.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"config", "--global"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git config %v: %v\n%s", args, err, out)
		}
	}
	values := func(server string) []string {
		t.Helper()
		out, err := exec.Command("git", "config", "--global", "--null", "--get-all", "credential."+server+".helper").Output()
		if err != nil {
			return nil
		}
		return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	}
	const helper = "!/home/dev/.config/gs/credential-helper.sh"
	// This sandbox, under both schemes; the https key also has the user's helper.
	git("--add", "credential.http://127.0.0.1:20500.helper", "")
	git("--add", "credential.http://127.0.0.1:20500.helper", helper)
	git("--add", "credential.https://127.0.0.1:20500.helper", "")
	git("--add", "credential.https://127.0.0.1:20500.helper", helper)
	git("--add", "credential.https://127.0.0.1:20500.helper", "store")
	// This sandbox at localhost (--localhost).
	git("--add", "credential.https://localhost:20500.helper", "")
	git("--add", "credential.https://localhost:20500.helper", helper)
	// Another worktree's sandbox.
	git("--add", "credential.https://127.0.0.1:20501.helper", "")
	git("--add", "credential.https://127.0.0.1:20501.helper", helper)

	if err := removeSandboxGitHelpers(Profile{Port: 20500}); err != nil {
		t.Fatal(err)
	}
	cases := map[string][]string{
		"http://127.0.0.1:20500":  nil,
		"https://127.0.0.1:20500": {"", "store"},
		"https://127.0.0.1:20501": {"", helper},
		"https://localhost:20500": nil,
	}
	for server, want := range cases {
		if got := values(server); !reflect.DeepEqual(got, want) {
			t.Errorf("%s helpers = %q; want %q", server, got, want)
		}
	}
	// A second destroy finds nothing to do.
	if err := removeSandboxGitHelpers(Profile{Port: 20500}); err != nil {
		t.Fatal(err)
	}
}
