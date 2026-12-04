package selfupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectOwner(t *testing.T) {
	for _, c := range []struct {
		exe, goos string
		stamped   bool
		want      Owner
	}{
		{"/opt/homebrew/Cellar/gs/0.12.0/bin/gs", "darwin", true, OwnerHomebrew},
		{"/home/linuxbrew/.linuxbrew/Cellar/gs/0.12.0/bin/gs", "linux", true, OwnerHomebrew},
		{`C:\Users\me\scoop\apps\gs\current\gs.exe`, "windows", true, OwnerScoop},
		{"/usr/bin/gs", "linux", true, OwnerPackage},
		{"/usr/local/bin/gs", "darwin", true, OwnerSelf},
		{"/home/me/.local/bin/gs", "linux", true, OwnerSelf},
		{"/usr/local/bin/gs", "darwin", false, OwnerSource},
		{"/opt/homebrew/Cellar/gs/0.12.0/bin/gs", "darwin", false, OwnerSource},
	} {
		if got := DetectOwner(c.exe, c.goos, c.stamped); got != c.want {
			t.Errorf("DetectOwner(%q, %s, %v) = %q; want %q", c.exe, c.goos, c.stamped, got, c.want)
		}
		if got := c.want.Instruction(); (got == "") != (c.want == OwnerSelf) {
			t.Errorf("%q.Instruction() = %q", c.want, got)
		}
	}
}

type entry struct {
	name string
	typ  byte
	body string
}

func tarGz(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o755, Size: int64(len(e.body))}
		if e.typ != tar.TypeReg {
			h.Size, h.Linkname = 0, "/etc/passwd"
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestExtractGS(t *testing.T) {
	got, err := ExtractGS(tarGz(t,
		entry{"LICENSE", tar.TypeReg, "license"},
		entry{"gs", tar.TypeReg, "binary"},
		entry{"THIRD_PARTY_NOTICES.md", tar.TypeReg, "notices"},
	))
	if err != nil || string(got) != "binary" {
		t.Fatalf("ExtractGS = %q, %v", got, err)
	}
	if got, err := ExtractGS(tarGz(t, entry{"./gs", tar.TypeReg, "binary"})); err != nil || string(got) != "binary" {
		t.Fatalf("ExtractGS(./gs) = %q, %v", got, err)
	}
	for name, archive := range map[string][]byte{
		"symlink":        tarGz(t, entry{"gs", tar.TypeSymlink, ""}),
		"hard link":      tarGz(t, entry{"gs", tar.TypeLink, ""}),
		"directory":      tarGz(t, entry{"gs", tar.TypeDir, ""}),
		"two gs":         tarGz(t, entry{"gs", tar.TypeReg, "a"}, entry{"./gs", tar.TypeReg, "b"}),
		"no gs":          tarGz(t, entry{"bin/gs", tar.TypeReg, "a"}),
		"not an archive": []byte("PK\x03\x04 a zip"),
	} {
		if _, err := ExtractGS(archive); err == nil {
			t.Errorf("ExtractGS(%s) = nil error", name)
		}
	}
}

func TestInstall(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "gs")
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Install(target, []byte("new")); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "new" {
		t.Fatalf("target = %q, %v; want new", got, err)
	}
	if st, _ := os.Stat(target); st.Mode().Perm() != 0o755 {
		t.Fatalf("target mode = %v; want 0755", st.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".gs-update-*")); len(left) != 0 {
		t.Fatalf("temp files left behind: %v", left)
	}
}

func TestInstallUnwritable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes any folder")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "gs")
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	err := Install(target, []byte("new"))
	var nw *NotWritableError
	if !errors.As(err, &nw) {
		t.Fatalf("Install into a read-only folder = %v; want *NotWritableError", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(nw.File)) })
	if got, _ := os.ReadFile(target); string(got) != "old" {
		t.Fatalf("target = %q; want it untouched", got)
	}
	if got, _ := os.ReadFile(nw.File); string(got) != "new" {
		t.Fatalf("staged file = %q; want the new binary", got)
	}
	if !strings.Contains(err.Error(), "sudo install -m 0755 "+nw.File+" "+target) {
		t.Fatalf("error = %q; want the sudo install line", err)
	}
}
