package server

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// codeBrowseFixture is the bare repo the committed code-browse fixture
// script builds, run once and copied per test.
var codeBrowseFixture = gittest.NewTemplate(func(t *testing.T, dir string) struct{} {
	_, here, _, _ := runtime.Caller(0)
	script := filepath.Join(filepath.Dir(here), "..", "testdata", "codebrowse-fixture.sh")
	if out, err := exec.Command(script, dir).CombinedOutput(); err != nil {
		t.Fatalf("seed fixture: %v\n%s", err, out)
	}
	return struct{}{}
})

// seedCodeBrowseFixture seeds a bare repo from the committed code-browse
// fixture script (README.md, src/foo.go, src/bar/baz.go on main).
func seedCodeBrowseFixture(t *testing.T) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "fixture.git")
	codeBrowseFixture.CopyTo(t, bare)
	return bare
}

// readsFor serves the bare repo at bare through the in-process git side,
// as the repo testns/<name>: a root holding a link to it.
func readsFor(t *testing.T, bare string) (gitserver.Reads, gitserver.RepoID) {
	t.Helper()
	root := repocachetest.Root(t)
	name := strings.TrimSuffix(filepath.Base(bare), ".git")
	at := repotest.Path(root, "testns", name)
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bare, at); err != nil {
		t.Fatal(err)
	}
	return local.New(root), repotest.RepoID("testns", name)
}

// openFixtureTree opens rev of the bare repo at bare as a code tree.
func openFixtureTree(t *testing.T, bare, rev string) (*codeTree, error) {
	t.Helper()
	git, repo := readsFor(t, bare)
	return openCodeTree(context.Background(), git, repo, rev)
}

// pushFiles commits files (path to content) onto main, as a clone, commit,
// and push of main would.
func pushFiles(t *testing.T, bare string, files map[string]string) {
	t.Helper()
	gittest.WriteCommits(t, bare, gittest.Commit{
		Ref: "refs/heads/main", Parent: "refs/heads/main", Files: files,
		Message: "add files", Ident: "Test <test@example.com>",
	})
}

// The sidebar's listings skip file sizes (an object lookup per file) and
// the directory pane's keep them; the two are cached apart.
func TestCodeTreeListSizes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bare := seedCodeBrowseFixture(t)
	ct, err := openFixtureTree(t, bare, "main")
	if err != nil {
		t.Fatalf("openCodeTree: %v", err)
	}
	sidebar, err := ct.list(ctx, "", false)
	if err != nil {
		t.Fatalf("list without sizes: %v", err)
	}
	sized, err := ct.list(ctx, "", true)
	if err != nil {
		t.Fatalf("list with sizes: %v", err)
	}
	if got := sidebar.Entries[1]; got.Name != "README.md" || got.Size != 0 {
		t.Errorf("sidebar README entry = %+v, want no size", got)
	}
	if got := sized.Entries[1]; got.Name != "README.md" || got.Size != 10 {
		t.Errorf("pane README entry = %+v, want size 10", got)
	}
}

// Cached listings are shared across requests, so each caller gets its own
// copy, and a branch that moves lists its new commit rather than a cached
// listing of the old one.
func TestCodeTreeListCache(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bare := seedCodeBrowseFixture(t)
	ct, err := openFixtureTree(t, bare, "main")
	if err != nil {
		t.Fatalf("openCodeTree: %v", err)
	}
	first, err := ct.list(ctx, "src", false)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	first.Entries[0].Name = "mutated"
	again, err := ct.list(ctx, "src", false)
	if err != nil {
		t.Fatalf("list again: %v", err)
	}
	if again.Entries[0].Name != "bar" {
		t.Errorf("cached listing was mutated through a caller's copy: %+v", again.Entries)
	}

	pushFiles(t, bare, map[string]string{"src/new.go": "package foo\n"})

	moved, err := openFixtureTree(t, bare, "main")
	if err != nil {
		t.Fatalf("openCodeTree after push: %v", err)
	}
	if moved.resolvedSHA == ct.resolvedSHA {
		t.Fatalf("main did not move")
	}
	after, err := moved.list(ctx, "src", false)
	if err != nil {
		t.Fatalf("list after push: %v", err)
	}
	names := make([]string, 0, len(after.Entries))
	for _, e := range after.Entries {
		names = append(names, e.Name)
	}
	if len(names) != 3 || names[2] != "new.go" {
		t.Errorf("src after push = %v, want [bar foo.go new.go]", names)
	}
}

// blobInfo describes a file from its object header alone: the same size,
// id and mode a full read reports.
func TestCodeTreeBlobInfo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bare := seedCodeBrowseFixture(t)
	ct, err := openFixtureTree(t, bare, "main")
	if err != nil {
		t.Fatalf("openCodeTree: %v", err)
	}
	info, err := ct.blobInfo(ctx, "src/foo.go")
	if err != nil {
		t.Fatalf("blobInfo: %v", err)
	}
	body, sha, mode, err := ct.readBlob(ctx, "src/foo.go")
	if err != nil {
		t.Fatalf("readBlob: %v", err)
	}
	if info.Size != int64(len(body)) || info.BlobSHA != sha || info.Mode != mode || !info.Binary {
		t.Errorf("blobInfo = %+v, want size %d, sha %s, mode %s, binary", info, len(body), sha, mode)
	}
	if _, err := ct.blobInfo(ctx, "src"); !errors.Is(err, ErrNotABlob) {
		t.Errorf("blobInfo(dir): err = %v, want ErrNotABlob", err)
	}
	if _, err := ct.blobInfo(ctx, "nope.png"); !errors.Is(err, ErrPathNotFound) {
		t.Errorf("blobInfo(missing): err = %v, want ErrPathNotFound", err)
	}
}

// The blob page renders a file inline only up to BlobMaxRenderSize bytes
// and BlobMaxRenderLines lines; past either it offers the raw file.
func TestLoadBlobRenderCaps(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bare := seedCodeBrowseFixture(t)
	pushFiles(t, bare, map[string]string{
		"at-cap.txt":     strings.Repeat("x\n", BlobMaxRenderLines),
		"many-lines.txt": strings.Repeat("x\n", BlobMaxRenderLines+1),
		"many-bytes.txt": strings.Repeat("y", BlobMaxRenderSize) + "\n",
	})
	ct, err := openFixtureTree(t, bare, "main")
	if err != nil {
		t.Fatalf("openCodeTree: %v", err)
	}
	for path, tooLarge := range map[string]bool{
		"at-cap.txt":     false,
		"many-lines.txt": true,
		"many-bytes.txt": true,
	} {
		got, err := ct.loadBlob(ctx, path, NewHighlightCache(4))
		if err != nil {
			t.Fatalf("loadBlob %s: %v", path, err)
		}
		if got.TooLarge != tooLarge {
			t.Errorf("%s: TooLarge = %v, want %v", path, got.TooLarge, tooLarge)
		}
		if tooLarge && (got.ContentHTML != "" || got.LineCount != 0) {
			t.Errorf("%s: too large but rendered (%d lines)", path, got.LineCount)
		}
		if !tooLarge && (got.ContentHTML == "" || got.LineCount != BlobMaxRenderLines) {
			t.Errorf("%s: want %d rendered lines, got %d", path, BlobMaxRenderLines, got.LineCount)
		}
	}
}
