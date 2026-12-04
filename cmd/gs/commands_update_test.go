package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/selfupdate"
	"github.com/alethi-dev/gitstack/internal/releasetrust"
	"github.com/alethi-dev/gitstack/internal/releasetrust/releasetest"
)

// gsArchive is a release archive holding bin as gs.
func gsArchive(t *testing.T, bin string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for name, body := range map[string]string{"LICENSE": "license", "gs": bin} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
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

// updateEnv points gs update at a fake release repo, a gs binary at exe
// running current, and a server at serverVersion.
type updateEnv struct {
	exe string
}

func setupUpdate(t *testing.T, current, serverVersion string) updateEnv {
	t.Helper()
	root, signer := releasetest.NewKey(t), releasetest.NewKey(t)
	trust := releasetest.Trust(t, root, releasetest.List(t, root, 1, signer))
	rel := func(v, minServer string) *releasetest.Release {
		return releasetest.SignedRelease(t, v, signer,
			&releasetrust.Compat{Version: v, MinServer: minServer, MinClient: minServer},
			map[string][]byte{releasetrust.ArchiveAsset(v, "linux", "amd64"): gsArchive(t, "gs "+v)})
	}
	repo := releasetest.NewRepo(t, rel("0.11.0", "0.10.0"), rel("0.12.0", "0.11.0"), rel("0.13.0", "0.12.0"))
	// gs update resolves symlinks (macOS's /tmp is one).
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env := updateEnv{exe: filepath.Join(dir, "gs")}
	if err := os.WriteFile(env.exe, []byte("gs "+current), 0o755); err != nil {
		t.Fatal(err)
	}
	saved := []any{newUpdater, updateExecutable, updateStamped, updateGOOS, updateServer}
	t.Cleanup(func() {
		newUpdater = saved[0].(func() selfupdate.Updater)
		updateExecutable = saved[1].(func() (string, error))
		updateStamped = saved[2].(func() bool)
		updateGOOS = saved[3].(string)
		updateServer = saved[4].(func(context.Context) (string, string))
	})
	newUpdater = func() selfupdate.Updater {
		return selfupdate.Updater{
			Source: repo.Source(), Trust: trust, KeysPath: filepath.Join(dir, selfupdate.KeysFile),
			Current: current, GOOS: "linux", GOARCH: "amd64",
		}
	}
	updateExecutable = func() (string, error) { return env.exe, nil }
	updateStamped = func() bool { return true }
	updateGOOS = "linux"
	updateServer = func(context.Context) (string, string) {
		if serverVersion == "" {
			return "", ""
		}
		return "https://git.example.com", serverVersion
	}
	return env
}

func (e updateEnv) installed(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(e.exe)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestUpdateInstallsNewest(t *testing.T) {
	env := setupUpdate(t, "0.11.0", "")
	out, err := runCommandForHelpTest(t, "update")
	if err != nil {
		t.Fatalf("gs update: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Updated gs 0.11.0 to 0.13.0 at "+env.exe) || env.installed(t) != "gs 0.13.0" {
		t.Fatalf("gs update = %q, installed %q; want 0.13.0", out, env.installed(t))
	}
}

func TestUpdateCheckChangesNothing(t *testing.T) {
	env := setupUpdate(t, "0.11.0", "")
	out, err := runCommandForHelpTest(t, "update", "--check")
	if err != nil {
		t.Fatalf("gs update --check: %v\n%s", err, out)
	}
	if !strings.Contains(out, "would replace gs 0.11.0 at "+env.exe+" with gs 0.13.0") || env.installed(t) != "gs 0.11.0" {
		t.Fatalf("gs update --check = %q, installed %q", out, env.installed(t))
	}
}

func TestUpdateFollowsTheServer(t *testing.T) {
	env := setupUpdate(t, "0.11.0", "0.11.4+2026.11.01.a1b2c3d")
	out, err := runCommandForHelpTest(t, "update")
	if err != nil {
		t.Fatalf("gs update: %v\n%s", err, out)
	}
	if !strings.Contains(out, "gs 0.13.0 needs a server running 0.12.0 or newer, and git.example.com runs 0.11.4+2026.11.01.a1b2c3d. Choosing gs 0.12.0.") ||
		env.installed(t) != "gs 0.12.0" {
		t.Fatalf("gs update = %q, installed %q; want 0.12.0", out, env.installed(t))
	}
}

func TestUpdateNamedVersion(t *testing.T) {
	env := setupUpdate(t, "0.11.0", "")
	if out, err := runCommandForHelpTest(t, "update", "v0.12.0"); err != nil || env.installed(t) != "gs 0.12.0" {
		t.Fatalf("gs update v0.12.0 = %q, %v, installed %q", out, err, env.installed(t))
	}
	// Never older than this gs.
	env = setupUpdate(t, "0.12.0", "")
	if out, err := runCommandForHelpTest(t, "update", "0.11.0"); err == nil || !strings.Contains(err.Error(), "never installs an older version") {
		t.Fatalf("gs update 0.11.0 from 0.12.0 = %q, %v", out, err)
	}
	if env.installed(t) != "gs 0.12.0" {
		t.Fatalf("installed %q after a refused downgrade", env.installed(t))
	}
}

func TestUpdateUpToDate(t *testing.T) {
	env := setupUpdate(t, "0.13.0", "")
	out, err := runCommandForHelpTest(t, "update")
	if err != nil || !strings.Contains(out, "gs 0.13.0 is up to date.") || env.installed(t) != "gs 0.13.0" {
		t.Fatalf("gs update = %q, %v", out, err)
	}
}

// A gs that Homebrew (or Scoop, or a package) installed is never replaced:
// --check prints the command and exits 0, a plain run refuses with it.
func TestUpdateManagedBinary(t *testing.T) {
	env := setupUpdate(t, "0.11.0", "")
	cellar := filepath.Join(filepath.Dir(env.exe), "Cellar", "gs", "0.11.0", "bin")
	if err := os.MkdirAll(cellar, 0o755); err != nil {
		t.Fatal(err)
	}
	env.exe = filepath.Join(cellar, "gs")
	if err := os.WriteFile(env.exe, []byte("gs 0.11.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	updateExecutable = func() (string, error) { return env.exe, nil }

	out, err := runCommandForHelpTest(t, "update", "--check")
	if err != nil || !strings.Contains(out, "brew upgrade alethi-dev/tap/gs") {
		t.Fatalf("gs update --check under Homebrew = %q, %v", out, err)
	}
	_, err = runCommandForHelpTest(t, "update")
	if err == nil || !strings.Contains(err.Error(), "brew upgrade alethi-dev/tap/gs") || clierr.Code(err) != "update_managed" {
		t.Fatalf("gs update under Homebrew = %v (code %q); want update_managed", err, clierr.Code(err))
	}
	if env.installed(t) != "gs 0.11.0" {
		t.Fatalf("installed %q; want the Homebrew binary untouched", env.installed(t))
	}

	updateStamped = func() bool { return false }
	if _, err := runCommandForHelpTest(t, "update"); err == nil || !strings.Contains(err.Error(), "built from source") {
		t.Fatalf("gs update from a source build = %v", err)
	}
}
