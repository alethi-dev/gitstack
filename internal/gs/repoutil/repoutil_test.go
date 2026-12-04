package repoutil

import (
	"os/exec"
	"path/filepath"
	"testing"
)

func TestInferRepoFromOrigin(t *testing.T) {
	cases := []struct {
		url, want string
	}{
		{"https://example.com/foo/bar.git", "foo/bar"},
		{"http://host:8080/alice/site.git", "alice/site"},
		{"https://example.com/foo/baz", "foo/baz"},
		{"git@host:alice/site.git", "alice/site"},
		{"ssh://user@host/alice/site.git", "alice/site"},
		{"file:///tmp/repos/alice/site.git", "alice/site"},
	}
	for _, c := range cases {
		dir := t.TempDir()
		run := func(args ...string) {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		run("init", "-q")
		run("remote", "add", "origin", c.url)
		if got := InferRepoFromOrigin(dir); got != c.want {
			t.Errorf("InferRepoFromOrigin(%q) = %q, want %q", c.url, got, c.want)
		}
	}
}

func TestInferRepoFromOriginEmpty(t *testing.T) {
	dir := t.TempDir()
	if got := InferRepoFromOrigin(filepath.Join(dir, "nope")); got != "" {
		t.Errorf("InferRepoFromOrigin(missing) = %q, want \"\"", got)
	}
}
