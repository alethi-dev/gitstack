package repoedit

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// commit sends only what differs from the base (new files included, by
// blob id), binary files as base64, and deletes; then the folder builds on
// the new commit, so a second commit sends only its own change.
func TestCommit(t *testing.T) {
	f := newFakeRepo(t)
	c, api := f.client()
	dir := t.TempDir()
	ctx := context.Background()
	if _, err := Get(ctx, c, "https://x", "main", []string{"src", "docs", "README.md"}, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(ctx, c, api, CommitOptions{Dir: dir, Message: "m"}); err == nil || !strings.Contains(err.Error(), "--branch") {
		t.Fatalf("no branch: %v", err)
	}
	if _, err := Commit(ctx, c, api, CommitOptions{Dir: dir, Branch: "fix", Message: "m"}); err == nil || !strings.Contains(err.Error(), "nothing to commit") {
		t.Fatalf("no change: %v", err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dir, "src/auth.go"), []byte("package src\n\nfunc Login() {}\n"), 0o644))
	must(os.MkdirAll(filepath.Join(dir, "new/deep"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "new/deep/n.txt"), []byte("n\n"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "docs/image.bin"), []byte{0xff, 0x00}, 0o644))
	must(os.Remove(filepath.Join(dir, "docs/guide.md")))
	must(os.WriteFile(filepath.Join(dir, ".DS_Store"), []byte("junk"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "src/auth.go~"), []byte("backup"), 0o644))

	if _, err := Commit(ctx, c, api, CommitOptions{Dir: dir, Branch: "fix", Message: "m", Adds: []string{"nope.txt"}}); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("--add of a missing file: %v", err)
	}
	res, err := Commit(ctx, c, api, CommitOptions{Dir: dir, Branch: "fix", Message: "fix: login", NewReview: true, Title: "Login",
		Deletes: []string{"README.md"}, Adds: []string{"new/deep/n.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	req := f.posts[len(f.posts)-1]
	var got []string
	for _, e := range req.Files {
		switch {
		case e.Delete:
			got = append(got, "delete "+e.Path)
		default:
			got = append(got, strings.TrimSpace(e.Encoding+" "+e.Path))
		}
	}
	if want := "base64 docs/image.bin, new/deep/n.txt, src/auth.go, delete README.md"; strings.Join(got, ", ") != want {
		t.Fatalf("sent %q; want %q", strings.Join(got, ", "), want)
	}
	if req.Base != f.branches["main"] || req.Branch != "fix" || !req.NewReview || req.Title != "Login" || req.Message != "fix: login" {
		t.Fatalf("request = %+v", req)
	}
	if res.Review == nil || res.Review.ReviewID != "R7" || !res.CreatedBranch || strings.Join(res.Missing, ",") != "docs/guide.md" ||
		strings.Join(res.Untracked, ",") != ".DS_Store,src/auth.go~" {
		t.Fatalf("result = %+v", res)
	}
	if _, err := os.Stat(filepath.Join(dir, "README.md")); !os.IsNotExist(err) {
		t.Errorf("the deleted README.md is still in the folder: %v", err)
	}
	m, _ := LoadMeta(dir)
	if m.Base != res.Commit || m.Branch != "fix" || m.Rev != "fix" || slices.Contains(m.Files, "README.md") || !slices.Contains(m.Files, "new/deep/n.txt") {
		t.Fatalf("meta after commit = %+v", m)
	}

	// The second commit builds on the first and goes to the same branch.
	must(os.WriteFile(filepath.Join(dir, "src/run.sh"), []byte("#!/bin/sh\necho\n"), 0o755))
	if _, err := Commit(ctx, c, api, CommitOptions{Dir: dir, Message: "more"}); err != nil {
		t.Fatal(err)
	}
	req = f.posts[len(f.posts)-1]
	if req.Base != res.Commit || req.Branch != "fix" || len(req.Files) != 1 || req.Files[0].Path != "src/run.sh" {
		t.Fatalf("second request = %+v", req)
	}
}

// A refused commit says what to do, and leaves the folder's record alone.
func TestCommitRefused(t *testing.T) {
	f := newFakeRepo(t)
	c, api := f.client()
	dir := t.TempDir()
	ctx := context.Background()
	if _, err := Get(ctx, c, "https://x", "main", []string{"README.md"}, dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.refuse, f.refuseBody = 409, `{"error":{"code":"branch_moved","message":"fix is at bbbb, not aaaa"}}`
	_, err := Commit(ctx, c, api, CommitOptions{Dir: dir, Branch: "fix", Message: "m"})
	if err == nil || !strings.Contains(err.Error(), "acme/web: fix is at bbbb, not aaaa") || !strings.Contains(err.Error(), "Get them again into a new folder") ||
		!reviewclient.IsErrorCode(err, "branch_moved") {
		t.Fatalf("err = %v", err)
	}
	if m, _ := LoadMeta(dir); m.Base != f.branches["main"] || m.Branch != "" {
		t.Fatalf("meta changed on a refusal: %+v", m)
	}
	if _, err := Commit(ctx, c, api, CommitOptions{Dir: t.TempDir(), Branch: "fix", Message: "m"}); err == nil || !strings.Contains(err.Error(), "gs repo get") {
		t.Fatalf("unfilled folder: %v", err)
	}
	// A tracked file turned into a symlink is refused (an untracked one is
	// only listed).
	readme := filepath.Join(dir, "README.md")
	if err := os.Remove(readme); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hosts", readme); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(ctx, c, api, CommitOptions{Dir: dir, Branch: "fix", Message: "m"}); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink: %v", err)
	}
}
