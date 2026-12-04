package httpapi

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// pushTwoVersions pushes two commits to tester/demo that write v1 and then
// v2 into a.txt, and returns the clone URL and v1's blob id.
func pushTwoVersions(t *testing.T) (url, oldBlob string) {
	t.Helper()
	ts, _ := newGitTestServer(t)
	url = strings.Replace(ts.URL, "http://", "http://gs:test-token@", 1) + "/tester/demo.git"
	work := filepath.Join(t.TempDir(), "demo")
	if out, err := exec.Command("git", "clone", url, work).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	run := gitIn(t, work)
	run("config", "user.email", "t@t")
	run("config", "user.name", "t")
	for _, v := range []string{"v1\n", "v2\n"} {
		if err := os.WriteFile(filepath.Join(work, "a.txt"), []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
		run("add", "a.txt")
		run("commit", "-m", "write "+strings.TrimSpace(v))
	}
	run("push", "origin", "HEAD:refs/heads/main")
	return url, strings.TrimSpace(run("rev-parse", "HEAD~1:a.txt"))
}

func gitIn(t *testing.T, dir string) func(args ...string) string {
	t.Helper()
	return func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
}

// TestPartialCloneSkipsOldBlobsAndFetchesOnDemand pins what a blobless
// clone (`git clone --filter=blob:none`) gets from the server: the
// checked-out files only, with an older file version left out of the clone
// and fetched from the server the first time a command reads it. Both wire
// protocols are covered; v0 is what an old or explicitly configured client
// speaks.
func TestPartialCloneSkipsOldBlobsAndFetchesOnDemand(t *testing.T) {
	t.Parallel()
	url, oldBlob := pushTwoVersions(t)
	for _, proto := range []string{"2", "0"} {
		t.Run("protocol v"+proto, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "demo")
			out, err := exec.Command("git", "-c", "protocol.version="+proto,
				"clone", "--filter=blob:none", url, dst).CombinedOutput()
			if err != nil {
				t.Fatalf("partial clone: %v\n%s", err, out)
			}
			if strings.Contains(string(out), "filtering not recognized by server") {
				t.Fatalf("server ignored the filter:\n%s", out)
			}
			run := gitIn(t, dst)
			run("config", "protocol.version", proto)
			// --missing=print lists objects the clone lacks without fetching
			// them: v1's blob must be among them.
			missing := run("rev-list", "--objects", "--all", "--missing=print")
			if !strings.Contains(missing, "?"+oldBlob) {
				t.Fatalf("old blob %s was downloaded by the clone; rev-list --missing=print:\n%s", oldBlob, missing)
			}
			if got := run("show", "HEAD~1:a.txt"); got != "v1\n" {
				t.Fatalf("on-demand fetch of the old version = %q, want %q", got, "v1\n")
			}
			body, err := os.ReadFile(filepath.Join(dst, "a.txt"))
			if err != nil || string(body) != "v2\n" {
				t.Fatalf("checked-out a.txt = %q, %v; want v2", body, err)
			}
		})
	}
}

// TestPartialCloneRefusesUnlistedFilters pins the filter allowlist: only
// the blob filters are served. A treeless clone (--filter=tree:0) would
// make every history command fetch trees one by one, and the other kinds
// (sparse:oid, object:type) have no use here.
func TestPartialCloneRefusesUnlistedFilters(t *testing.T) {
	t.Parallel()
	url, _ := pushTwoVersions(t)
	for _, filter := range []string{"tree:0", "object:type=blob"} {
		t.Run(filter, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "demo")
			out, err := exec.Command("git", "clone", "--filter="+filter, url, dst).CombinedOutput()
			if err == nil {
				t.Fatalf("clone with --filter=%s succeeded; want the server to refuse it:\n%s", filter, out)
			}
		})
	}
	dst := filepath.Join(t.TempDir(), "demo")
	if out, err := exec.Command("git", "clone", "--filter=blob:limit=1k", url, dst).CombinedOutput(); err != nil {
		t.Fatalf("clone with --filter=blob:limit=1k: %v\n%s", err, out)
	}
}
