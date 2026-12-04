package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestComputeFileDiff_ImageFlag pins FileDiff.Image: set for raster images and
// SVG on either side of the change, independent of Binary (a PNG stays
// binary with null hunks; an SVG keeps its text hunks), and never set for a
// non-image binary.
func TestComputeFileDiff_ImageFlag(t *testing.T) {
	t.Parallel()
	work := filepath.Join(t.TempDir(), "imgwork")
	gitRun(t, "", "init", work)
	gitRun(t, work, "config", "user.email", "x@y")
	gitRun(t, work, "config", "user.name", "x")
	gitRun(t, work, "config", "commit.gpgsign", "false")
	write := func(rel string, body []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(work, rel), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	png := []byte{0x89, 'P', 'N', 'G', 0, 1, 2, 3, 0, 0, 0, 0}
	jpg := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 1, 2, 3, 0, 0, 0, 0}

	// Base: a jpg to modify, an svg to delete, a png to rename away from.
	write("photo.jpg", jpg)
	write("icon.svg", []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"><rect/></svg>\n"))
	write("old-logo.png", png)
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-m", "base")
	base := gitCap(t, work, "rev-parse", "HEAD")
	baseTree := gitCap(t, work, "rev-parse", "HEAD^{tree}")

	// Tip: add a png and a non-image binary, modify the jpg, delete the svg,
	// rename the png to a non-image extension. new.png gets distinct bytes so
	// -M pairs old-logo.png with old-logo.bak rather than with new.png.
	write("new.png", append(append([]byte{}, png...), 7, 7, 7, 7))
	write("blob.bin", []byte{0, 1, 2, 3, 0xFF, 0xFE, 0, 0, 0, 0, 0, 0})
	write("photo.jpg", append(append([]byte{}, jpg...), 9, 9, 9))
	gitRun(t, work, "rm", "-q", "icon.svg")
	gitRun(t, work, "mv", "old-logo.png", "old-logo.bak")
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "-m", "tip")
	tip := gitCap(t, work, "rev-parse", "HEAD")

	bare := filepath.Join(work, ".git")
	compute := func(file string) *FileDiff {
		t.Helper()
		fd, err := ComputeFileDiff(context.Background(), testLocal(t, bare), testRepo(t, bare), base, tip, baseTree, "", file)
		if err != nil {
			t.Fatalf("ComputeFileDiff(%s): %v", file, err)
		}
		return fd
	}

	t.Run("added png is image and binary with null hunks", func(t *testing.T) {
		fd := compute("new.png")
		if fd.Status != "added" || !fd.Image || !fd.Binary || fd.Hunks != nil {
			t.Fatalf("got status=%q image=%v binary=%v hunks=%v", fd.Status, fd.Image, fd.Binary, fd.Hunks)
		}
	})
	t.Run("deleted svg is image, not binary, keeps hunks", func(t *testing.T) {
		fd := compute("icon.svg")
		if fd.Status != "deleted" || !fd.Image || fd.Binary || len(fd.Hunks) == 0 {
			t.Fatalf("got status=%q image=%v binary=%v hunks=%d", fd.Status, fd.Image, fd.Binary, len(fd.Hunks))
		}
	})
	t.Run("modified jpg is image and binary", func(t *testing.T) {
		fd := compute("photo.jpg")
		if fd.Status != "modified" || !fd.Image || !fd.Binary {
			t.Fatalf("got status=%q image=%v binary=%v", fd.Status, fd.Image, fd.Binary)
		}
	})
	t.Run("rename away from png is image via old_path", func(t *testing.T) {
		fd := compute("old-logo.bak")
		if fd.Status != "renamed" || fd.OldPath == nil || *fd.OldPath != "old-logo.png" {
			t.Fatalf("got status=%q old_path=%v", fd.Status, fd.OldPath)
		}
		if !fd.Image {
			t.Fatal("expected image=true from the .png old_path")
		}
	})
	t.Run("non-image binary stays image=false", func(t *testing.T) {
		fd := compute("blob.bin")
		if !fd.Binary || fd.Image {
			t.Fatalf("got binary=%v image=%v", fd.Binary, fd.Image)
		}
	})
}
