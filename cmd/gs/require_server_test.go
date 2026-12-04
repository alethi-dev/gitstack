package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/serverfloor"
	"github.com/alethi-dev/gitstack/internal/protocol"
)

// floorRepo signs in to a fake server that runs version and answers only
// its health endpoint, and returns a clone of it with one commit and one
// staged file, and a git helper for it.
func floorRepo(t *testing.T, version string) (string, func(...string) string) {
	t.Helper()
	home := setupFreezeTest(t)
	// The config node and the floor check are cached per process.
	graft.ResetDefaultCache()
	serverChecks.Clear()
	t.Cleanup(func() {
		graft.ResetDefaultCache()
		serverChecks.Clear()
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(protocol.HeaderServer, version)
		if r.URL.Path != "/api/v1/health" {
			t.Errorf("gs called %s %s on a server it should refuse", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	dir := filepath.Join(home, ".config", "gs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("server = \""+srv.URL+"\"\ntoken = \"t\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wd := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", wd}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "feature")
	git("config", "user.email", "test@example.com")
	git("config", "user.name", "test")
	git("remote", "add", "origin", srv.URL+"/acme/api.git")
	if err := os.WriteFile(filepath.Join(wd, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "a.txt")
	git("commit", "-q", "-m", "first")
	if err := os.WriteFile(filepath.Join(wd, "b.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "b.txt")
	t.Chdir(wd)
	return wd, git
}

// gs refuses a server below its floor before it writes anything, on the
// paths that used to write first (commit --review) or swallow config
// errors (push, and the hydrate that status and checkout run).
func TestServerBelowFloorIsRefusedBeforeAnyWrite(t *testing.T) {
	for _, args := range [][]string{
		{"commit", "-m", "second", "--review", "-t", "second"},
		{"push"},
		{"status"},
		{"stack"},
		{"review", "list"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			_, git := floorRepo(t, "0.1.0")
			head := git("rev-parse", "HEAD")
			err := newCommand().Run(context.Background(), append([]string{"gs"}, args...))
			if !serverfloor.IsRefusal(err) || clierr.Code(err) != serverfloor.Code {
				t.Fatalf("gs %v = %v; want server_upgrade_required", args, err)
			}
			if !strings.Contains(err.Error(), "runs GitStack 0.1.0") || !strings.Contains(err.Error(), buildinfo.MinServer) {
				t.Errorf("message = %q; want the server's version and the floor", err.Error())
			}
			if got := git("rev-parse", "HEAD"); got != head {
				t.Errorf("HEAD moved to %s; want nothing committed", got)
			}
			if staged := git("diff", "--cached", "--name-only"); staged != "b.txt" {
				t.Errorf("staged = %q; want b.txt still staged", staged)
			}
		})
	}
}

// A dev server, a hosted build and a pre-stamping build ID all pass the
// floor; plain commits never ask the server.
func TestServerFloorPasses(t *testing.T) {
	for _, v := range []string{"dev", buildinfo.Release + "+2026.11.02.29bc1c8", "2026.10.18-05db118"} {
		floorRepo(t, v)
		if err := requireServer(context.Background()); err != nil {
			t.Errorf("server %q: requireServer = %v; want nil", v, err)
		}
	}
	_, git := floorRepo(t, "0.1.0")
	if err := newCommand().Run(context.Background(), []string{"gs", "commit", "-m", "second"}); err != nil {
		t.Fatalf("plain gs commit against an old server = %v; want it to commit locally", err)
	}
	if got := git("log", "-1", "--format=%s"); got != "second" {
		t.Errorf("HEAD subject = %q; want second", got)
	}
}
