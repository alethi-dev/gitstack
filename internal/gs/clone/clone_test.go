package clone

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCloneSucceeds(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src.git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", src).CombinedOutput(); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	dst := filepath.Join(t.TempDir(), "dst")
	if err := Run(context.Background(), src, dst); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, ".git")); err != nil {
		t.Errorf("clone dst missing .git: %v", err)
	}
	// The Change-Id-era commit-msg hook must NOT be installed by gs clone.
	if _, err := os.Stat(filepath.Join(dst, ".git", "hooks", "commit-msg")); err == nil {
		t.Errorf("commit-msg should not be installed; review-centric design dropped it")
	}
}

func TestBuildCloneURL(t *testing.T) {
	cases := []struct {
		server, ns, name, want string
	}{
		{"http://srv:8080", "alice", "site", "http://srv:8080/alice/site.git"},
		{"http://srv:8080/", "alice", "site", "http://srv:8080/alice/site.git"},
		{"https://gitstack.test", "bob", "tool", "https://gitstack.test/bob/tool.git"},
	}
	for _, c := range cases {
		got := BuildCloneURL(c.server, c.ns, c.name)
		if got != c.want {
			t.Errorf("BuildCloneURL(%q,%q,%q) = %q; want %q",
				c.server, c.ns, c.name, got, c.want)
		}
	}
}

func TestIsPassThroughURL(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"alice/site", false},
		{"http://srv/alice/site.git", true},
		{"https://srv/alice/site.git", true},
		{"git@host:alice/site.git", true},
		{"ssh://host/alice", true},
		{"file:///tmp/site", true},
		{"", false},
	}
	for _, c := range cases {
		if got := IsPassThroughURL(c.in); got != c.want {
			t.Errorf("IsPassThroughURL(%q) = %v; want %v", c.in, got, c.want)
		}
	}
}

func TestWorkdirForArgs(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"https://srv/alice/site.git"}, "site"},
		{[]string{"https://srv/alice/site/"}, "site"},
		{[]string{"git@host:alice/tool.git"}, "tool"},
		{[]string{"https://srv/alice/site.git", "custom"}, "custom"},
		{nil, ""},
	}
	for _, c := range cases {
		if got := WorkdirForArgs(c.args...); got != c.want {
			t.Errorf("WorkdirForArgs(%v) = %q, want %q", c.args, got, c.want)
		}
	}
}

// newFilterableSource makes a bare repo whose main has a/one.txt and
// b/two.txt, served over file:// with filters allowed, and returns its URL.
func newFilterableSource(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join(root, "src.git")
	work := filepath.Join(root, "work")
	for _, args := range [][]string{
		{"init", "--bare", "--initial-branch=main", src},
		{"-C", src, "config", "uploadpack.allowFilter", "true"},
		{"init", "--initial-branch=main", work},
		{"-C", work, "config", "user.email", "t@t"},
		{"-C", work, "config", "user.name", "t"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	for _, f := range []string{"a/one.txt", "b/two.txt"} {
		p := filepath.Join(work, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"-C", work, "add", "."},
		{"-C", work, "commit", "-m", "init"},
		{"-C", work, "push", src, "main"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return "file://" + src
}

func gitConfig(t *testing.T, dir, key string) string {
	t.Helper()
	out, _ := exec.Command("git", "-C", dir, "config", "--get", key).Output()
	return string(out)
}

func TestRunWithPartial(t *testing.T) {
	url := newFilterableSource(t)
	dst := filepath.Join(t.TempDir(), "dst")
	if err := RunWith(context.Background(), Options{Partial: true}, url, dst); err != nil {
		t.Fatalf("RunWith: %v", err)
	}
	if got := gitConfig(t, dst, "remote.origin.partialclonefilter"); got != PartialFilter+"\n" {
		t.Errorf("partialclonefilter = %q, want %q", got, PartialFilter)
	}
	for _, f := range []string{"a/one.txt", "b/two.txt"} {
		if _, err := os.Stat(filepath.Join(dst, f)); err != nil {
			t.Errorf("%s not checked out: %v", f, err)
		}
	}
}

func TestRunWithDefaultsToFull(t *testing.T) {
	url := newFilterableSource(t)
	dst := filepath.Join(t.TempDir(), "dst")
	if err := RunWith(context.Background(), Options{}, url, dst); err != nil {
		t.Fatalf("RunWith: %v", err)
	}
	if got := gitConfig(t, dst, "remote.origin.partialclonefilter"); got != "" {
		t.Errorf("default clone is partial: partialclonefilter %q", got)
	}
}

func TestRunWithSparse(t *testing.T) {
	url := newFilterableSource(t)
	dst := filepath.Join(t.TempDir(), "dst")
	if err := RunWith(context.Background(), Options{Sparse: []string{"a"}}, url, dst); err != nil {
		t.Fatalf("RunWith: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "a", "one.txt")); err != nil {
		t.Errorf("a/one.txt not checked out: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "b")); !os.IsNotExist(err) {
		t.Errorf("b/ checked out outside the sparse set (stat err %v)", err)
	}
	if got := gitConfig(t, dst, "remote.origin.partialclonefilter"); got != PartialFilter+"\n" {
		t.Errorf("sparse clone is not partial: partialclonefilter = %q", got)
	}
}

func TestOptionsArgs(t *testing.T) {
	cases := []struct {
		opts Options
		want string
	}{
		{Options{}, ""},
		{Options{Partial: true}, "--filter=blob:none"},
		{Options{Sparse: []string{"a"}}, "--filter=blob:none --sparse"},
		{Options{Partial: true, Sparse: []string{"a"}}, "--filter=blob:none --sparse"},
	}
	for _, c := range cases {
		if got := strings.Join(c.opts.Args(), " "); got != c.want {
			t.Errorf("%+v.Args() = %q, want %q", c.opts, got, c.want)
		}
	}
}
