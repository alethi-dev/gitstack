package server_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	server "github.com/alethi-dev/gitstack/ui/server"
)

// codeBrowseFixture is the bare repo the committed codebrowse-fixture.sh
// script builds, run once and copied per test.
var codeBrowseFixture = gittest.NewTemplate(func(t *testing.T, dir string) struct{} {
	_, here, _, _ := runtime.Caller(0)
	repoRoot := filepath.Join(filepath.Dir(here), "..", "..")
	script := filepath.Join(repoRoot, "ui", "testdata", "codebrowse-fixture.sh")
	if out, err := exec.Command(script, dir).CombinedOutput(); err != nil {
		t.Fatalf("seed fixture: %v\n%s", err, out)
	}
	return struct{}{}
})

// mustFixtureRepo gives the test a fresh copy of the
// codebrowse-fixture.sh bare repo as testns/fixture, served by the
// in-process git side.
func mustFixtureRepo(t *testing.T) (gitserver.Reads, gitserver.RepoID) {
	t.Helper()
	root := repocachetest.Root(t)
	bare := repotest.Path(root, "testns", "fixture")
	if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
		t.Fatal(err)
	}
	codeBrowseFixture.CopyTo(t, bare)
	return local.New(root), repotest.RepoID("testns", "fixture")
}

func TestLoadTreeRoot(t *testing.T) {
	t.Parallel()
	git, repo := mustFixtureRepo(t)
	got, err := server.LoadTree(context.Background(), git, repo, "main", "")
	if err != nil {
		t.Fatalf("LoadTree: %v", err)
	}
	if len(got.Entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(got.Entries))
	}
	if got.Entries[0].Name != "src" || got.Entries[0].Kind != server.TreeEntryKindTree {
		t.Errorf("entry[0] = %+v, want src/tree", got.Entries[0])
	}
	if got.Entries[1].Name != "README.md" || got.Entries[1].Kind != server.TreeEntryKindBlob {
		t.Errorf("entry[1] = %+v, want README.md/blob", got.Entries[1])
	}
	if got.Entries[1].Size != 10 {
		t.Errorf("README size = %d, want 10", got.Entries[1].Size)
	}
	if got.ResolvedSHA == "" {
		t.Errorf("resolved_sha is empty")
	}
}

func TestLoadTreeSubdir(t *testing.T) {
	t.Parallel()
	git, repo := mustFixtureRepo(t)
	got, err := server.LoadTree(context.Background(), git, repo, "main", "src/bar")
	if err != nil {
		t.Fatalf("LoadTree: %v", err)
	}
	if len(got.Entries) != 1 || got.Entries[0].Name != "baz.go" {
		t.Errorf("entries = %+v, want [baz.go]", got.Entries)
	}
	if got.Path != "src/bar" {
		t.Errorf("path = %q, want src/bar", got.Path)
	}
}

func TestLoadTreeUnknownRev(t *testing.T) {
	t.Parallel()
	git, repo := mustFixtureRepo(t)
	if _, err := server.LoadTree(context.Background(), git, repo, "no-such-branch", ""); !errors.Is(err, server.ErrUnknownRev) {
		t.Errorf("err = %v, want ErrUnknownRev", err)
	}
}

func TestLoadTreePathNotFound(t *testing.T) {
	t.Parallel()
	git, repo := mustFixtureRepo(t)
	if _, err := server.LoadTree(context.Background(), git, repo, "main", "no/such/dir"); !errors.Is(err, server.ErrPathNotFound) {
		t.Errorf("err = %v, want ErrPathNotFound", err)
	}
}

func TestLoadBlobUTF8(t *testing.T) {
	t.Parallel()
	git, repo := mustFixtureRepo(t)
	cache := server.NewHighlightCache(4)
	got, err := server.LoadBlob(context.Background(), git, repo, "main", "src/foo.go", cache)
	if err != nil {
		t.Fatalf("LoadBlob: %v", err)
	}
	if got.Binary {
		t.Errorf("binary = true, want false")
	}
	if got.Lang == "" {
		t.Errorf("lang empty; want a go-family language")
	}
	if got.ContentHTML == "" {
		t.Errorf("content_html empty")
	}
	if got.LineCount < 1 {
		t.Errorf("line_count = %d, want >=1", got.LineCount)
	}
	if got.BlobSHA == "" {
		t.Errorf("blob_sha empty")
	}
	if got.Mode != "100644" {
		t.Errorf("mode = %q, want 100644", got.Mode)
	}
	if got.LastCommitSHA == "" {
		t.Errorf("last_commit_sha empty")
	}
	if got.LastCommitAt == "" {
		t.Errorf("last_commit_at empty")
	}
}

func TestLoadBlobNotABlob(t *testing.T) {
	t.Parallel()
	git, repo := mustFixtureRepo(t)
	if _, err := server.LoadBlob(context.Background(), git, repo, "main", "src", server.NewHighlightCache(4)); !errors.Is(err, server.ErrNotABlob) {
		t.Errorf("err = %v, want ErrNotABlob", err)
	}
}

func TestTreeETagStable(t *testing.T) {
	t.Parallel()
	a := server.TreeETag("deadbeef", "src")
	b := server.TreeETag("deadbeef", "src")
	c := server.TreeETag("deadbeef", "other")
	if a != b {
		t.Errorf("ETag not stable: %q != %q", a, b)
	}
	if a == c {
		t.Errorf("ETag collided across paths: %q == %q", a, c)
	}
}
