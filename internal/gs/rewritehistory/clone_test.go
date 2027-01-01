package rewritehistory

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
)

// A git that was stopped can go on writing objects for a moment; the folder
// must be gone all the same.
func TestRemoveFolderWhileWritten(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "web.git")
	objects := filepath.Join(dir, "objects")
	if err := os.MkdirAll(objects, 0o755); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i, end := 0, time.Now().Add(300*time.Millisecond); time.Now().Before(end); i++ {
			sub := filepath.Join(objects, strconv.Itoa(i))
			_ = os.Mkdir(sub, 0o755)
			_ = os.WriteFile(filepath.Join(sub, "x"), []byte("x"), 0o600)
		}
	}()
	time.Sleep(20 * time.Millisecond)
	err := RemoveFolder(dir)
	<-done
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the folder is still there: %v", err)
	}
}

// One that cannot be deleted is named, not passed over.
func TestRemoveFolderLeft(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may delete anything")
	}
	parent := t.TempDir()
	dir := filepath.Join(parent, "web.git")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	left, ok := errors.AsType[*FolderLeftError](RemoveFolder(dir))
	if !ok || left.Dir != dir || !errors.Is(left, fs.ErrPermission) {
		t.Errorf("got %v", left)
	}
}

// A git init that was stopped half way has made the folder already.
func TestPrepareStoppedInInit(t *testing.T) {
	bin := t.TempDir()
	stub := "#!/bin/sh\nfor dir; do :; done\nmkdir -p \"$dir/objects\"\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(stub), 0o755); err != nil { //nolint:gosec // a program
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir := filepath.Join(t.TempDir(), "new", "web.git")
	if _, err := Prepare(t.Context(), "https://example.com", "acme/web", "https://example.com/acme/web.git", dir, io.Discard); err == nil {
		t.Fatal("a failed git init went on")
	}
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the folder is still there: %v", err)
	}

	// One that was there before is not Prepare's to delete.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Prepare(t.Context(), "https://example.com", "acme/web", "https://example.com/acme/web.git", dir, io.Discard); clierr.Code(err) != "folder_exists" {
		t.Errorf("a folder in the way: %v", err)
	}
	if _, err := os.Lstat(dir); err != nil {
		t.Errorf("it is gone: %v", err)
	}
}
