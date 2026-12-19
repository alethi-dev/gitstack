package server_test

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
)

func TestLoadCommitDetailNonRoot(t *testing.T) {
	t.Parallel()
	bare, shas := fixtures.RepoLinearHistoryWithLanding(t, 3)
	target := shas[1] // "commit 2"; parent is shas[0]

	data, found, err := server.LoadCommitDetail(context.Background(), fixtures.Local(bare), repotest.RepoID("tester", "demo"), target, "csrf-x", "dv-src", "boot-src")
	if err != nil {
		t.Fatalf("LoadCommitDetail: %v", err)
	}
	if !found {
		t.Fatal("found: want true")
	}
	if data.Subject != "commit 2" {
		t.Fatalf("Subject: want %q, got %q", "commit 2", data.Subject)
	}
	if data.Body != "" {
		t.Fatalf("Body: want empty, got %q", data.Body)
	}
	if data.SHA != target || data.ShortSHA != target[:7] {
		t.Fatalf("SHA/ShortSHA: got %q/%q for %q", data.SHA, data.ShortSHA, target)
	}
	if data.ParentSHA != shas[0] || data.ParentShortSHA != shas[0][:7] {
		t.Fatalf("parent: want %q, got %q", shas[0], data.ParentSHA)
	}
	// The fixture's trees are non-cumulative: each commit replaces the prior
	// file, so commit 2 = delete file1.txt + add file2.txt = 2 files.
	if data.FileCount != 2 || len(data.DiffViewerProps.Files) != 2 {
		t.Fatalf("FileCount: want 2, got %d (props files %d)", data.FileCount, len(data.DiffViewerProps.Files))
	}
	if data.AddedLines < 1 {
		t.Fatalf("AddedLines: want >=1, got %d", data.AddedLines)
	}
	wantURL := "/api/v1/repos/tester/demo/commit/" + target + "/diff?rv=" + server.DiffRenderVersion()
	if data.DiffViewerProps.DiffUrl != wantURL {
		t.Fatalf("DiffUrl: want %q, got %q", wantURL, data.DiffViewerProps.DiffUrl)
	}
	if !data.DiffViewerProps.CommentsDisabled {
		t.Fatal("CommentsDisabled: want true")
	}
	if data.DiffViewerSrc != "dv-src" || data.BootstrapSrc != "boot-src" {
		t.Fatalf("asset srcs not threaded: %q / %q", data.DiffViewerSrc, data.BootstrapSrc)
	}
}

func TestLoadCommitDetailRootCommit(t *testing.T) {
	t.Parallel()
	bare, shas := fixtures.RepoLinearHistoryWithLanding(t, 1)
	root := shas[0]

	data, found, err := server.LoadCommitDetail(context.Background(), fixtures.Local(bare), repotest.RepoID("tester", "demo"), root, "csrf", "dv", "boot")
	if err != nil {
		t.Fatalf("LoadCommitDetail(root): %v", err)
	}
	if !found {
		t.Fatal("found: want true")
	}
	if data.ParentSHA != "" || data.ParentShortSHA != "" {
		t.Fatalf("root commit should have no parent, got %q", data.ParentSHA)
	}
	// Root commit diffs against the empty tree: only file1.txt added.
	if data.FileCount != 1 {
		t.Fatalf("FileCount: want 1, got %d", data.FileCount)
	}
}

func TestLoadCommitDetailUnknownSHA(t *testing.T) {
	t.Parallel()
	bare, _ := fixtures.RepoLinearHistoryWithLanding(t, 1)
	_, found, err := server.LoadCommitDetail(context.Background(), fixtures.Local(bare), repotest.RepoID("tester", "demo"),
		"deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", "csrf", "dv", "boot")
	if err != nil {
		t.Fatalf("unknown sha should not error, got %v", err)
	}
	if found {
		t.Fatal("found: want false for unknown sha")
	}
}

func TestCommitDiffRefs(t *testing.T) {
	t.Parallel()
	bare, shas := fixtures.RepoLinearHistoryWithLanding(t, 2)

	// Non-root: base is the parent commit, resolved is the full SHA.
	base, baseTree, resolved, err := server.CommitDiffRefs(context.Background(), fixtures.LocalAt(t, bare), fixtures.RepoAt(t, bare), shas[1])
	if err != nil {
		t.Fatalf("CommitDiffRefs(non-root): %v", err)
	}
	if base != shas[0] {
		t.Fatalf("base: want parent %q, got %q", shas[0], base)
	}
	if resolved != shas[1] {
		t.Fatalf("resolved: want %q, got %q", shas[1], resolved)
	}
	if baseTree == "" {
		t.Fatal("baseTree: want non-empty")
	}

	// Root: base is the empty tree.
	rootBase, _, _, err := server.CommitDiffRefs(context.Background(), fixtures.LocalAt(t, bare), fixtures.RepoAt(t, bare), shas[0])
	if err != nil {
		t.Fatalf("CommitDiffRefs(root): %v", err)
	}
	if rootBase != "4b825dc642cb6eb9a060e54bf8d69288fbee4904" {
		t.Fatalf("root base: want empty-tree SHA, got %q", rootBase)
	}
}
