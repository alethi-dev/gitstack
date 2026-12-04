package selfupdate

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/releasetrust"
	"github.com/alethi-dev/gitstack/internal/releasetrust/releasetest"
)

// fixture is a throwaway root key, a signing key on its list, and a key on
// no list.
type fixture struct {
	root, signer, other releasetest.Key
	trust               releasetrust.Trust
}

func newFixture(t *testing.T) fixture {
	f := fixture{root: releasetest.NewKey(t), signer: releasetest.NewKey(t), other: releasetest.NewKey(t)}
	f.trust = releasetest.Trust(t, f.root, releasetest.List(t, f.root, 1, f.signer))
	return f
}

func (f fixture) updater(t *testing.T, repo *releasetest.Repo, current string) Updater {
	return Updater{
		Source:   repo.Source(),
		Trust:    f.trust,
		KeysPath: filepath.Join(t.TempDir(), KeysFile),
		Current:  current,
		GOOS:     "linux",
		GOARCH:   "amd64",
	}
}

func compat(v, minServer string) *releasetrust.Compat {
	return &releasetrust.Compat{Version: v, MinServer: minServer, MinClient: minServer}
}

// release is a signed release whose linux/amd64 archive is archive.
func (f fixture) release(t *testing.T, v string, signer releasetest.Key, c *releasetrust.Compat, archive []byte) *releasetest.Release {
	return releasetest.SignedRelease(t, v, signer, c, map[string][]byte{releasetrust.ArchiveAsset(v, "linux", "amd64"): archive})
}

func TestChoose(t *testing.T) {
	f := newFixture(t)
	repo := releasetest.NewRepo(t,
		f.release(t, "0.11.0", f.signer, compat("0.11.0", "0.10.0"), []byte("a")),
		f.release(t, "0.12.0", f.signer, compat("0.12.0", "0.11.0"), []byte("b")),
		f.release(t, "0.12.1", f.signer, compat("0.12.1", "0.11.0"), []byte("c")),
		f.release(t, "0.13.0", f.signer, compat("0.13.0", "0.12.0"), []byte("d")),
	)
	ctx := context.Background()
	for _, c := range []struct {
		name, current, want, server string
		target, newest, needs       string
	}{
		{name: "newest", current: "0.11.0", target: "0.13.0", newest: "0.13.0"},
		{name: "dev server", current: "0.11.0", server: "dev", target: "0.13.0", newest: "0.13.0"},
		{name: "server too old for the newest", current: "0.11.0", server: "0.11.5+2026.11.01.a1b2c3d", target: "0.12.1", newest: "0.13.0", needs: "0.12.0"},
		{name: "up to date", current: "0.13.0"},
		{name: "ahead", current: "0.13.1"},
		{name: "server too old for every newer", current: "0.12.1", server: "0.11.0", newest: "0.13.0", needs: "0.12.0"},
		{name: "named", current: "0.11.0", want: "0.12.0", target: "0.12.0", newest: "0.12.0"},
		{name: "named, current", current: "0.12.0", want: "0.12.0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := f.updater(t, repo, c.current).Choose(ctx, c.want, c.server)
			if err != nil {
				t.Fatal(err)
			}
			if got.Target != c.target || got.Newest != c.newest || got.NewestNeeds != c.needs {
				t.Fatalf("Choose = target %q newest %q needs %q; want %q %q %q", got.Target, got.Newest, got.NewestNeeds, c.target, c.newest, c.needs)
			}
		})
	}

	// A named version the server is too old for is still chosen, with a note.
	got, err := f.updater(t, repo, "0.11.0").Choose(ctx, "0.13.0", "0.11.0")
	if err != nil || got.Target != "0.13.0" || got.TargetNeeds != "0.12.0" {
		t.Fatalf("Choose(0.13.0, server 0.11.0) = %+v, %v; want target 0.13.0 needing 0.12.0", got, err)
	}

	for name, c := range map[string]struct{ current, want string }{
		"downgrade":     {"0.12.1", "0.12.0"},
		"not a version": {"0.11.0", "0.12"},
		"missing":       {"0.11.0", "0.15.0"},
	} {
		if _, err := f.updater(t, repo, c.current).Choose(ctx, c.want, ""); err == nil {
			t.Errorf("Choose(%s) = nil error", name)
		}
	}

	// A release signed by a key on no list is skipped for an older one,
	// refused when named, and named in the error when nothing newer
	// verifies.
	forged := f.release(t, "0.14.0", f.other, compat("0.14.0", "0.10.0"), []byte("e"))
	repo.Add(forged)
	if got, err := f.updater(t, repo, "0.11.0").Choose(ctx, "", ""); err != nil || got.Target != "0.13.0" {
		t.Fatalf("Choose past a forged release = %+v, %v; want 0.13.0", got, err)
	}
	if _, err := f.updater(t, repo, "0.11.0").Choose(ctx, "0.14.0", ""); err == nil {
		t.Fatal("Choose(forged 0.14.0) = nil error")
	}
	if _, err := f.updater(t, repo, "0.13.0").Choose(ctx, "", ""); err == nil || !strings.Contains(err.Error(), "no newer gs release verified") {
		t.Fatalf("Choose with only a forged release newer = %v", err)
	}
}

func TestDownload(t *testing.T) {
	f := newFixture(t)
	good := f.release(t, "0.12.0", f.signer, nil, []byte("archive"))
	swapped := f.release(t, "0.12.1", f.signer, nil, []byte("archive"))
	swapped.Assets[releasetrust.ArchiveAsset("0.12.1", "linux", "amd64")] = []byte("replaced")
	repo := releasetest.NewRepo(t, good, swapped)
	ctx := context.Background()
	u := f.updater(t, repo, "0.11.0")

	c, err := u.Choose(ctx, "0.12.0", "")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := u.Download(ctx, c); err != nil || string(got) != "archive" {
		t.Fatalf("Download = %q, %v", got, err)
	}
	c, err = u.Choose(ctx, "0.12.1", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Download(ctx, c); err == nil || !strings.Contains(err.Error(), "does not match its signed checksum") {
		t.Fatalf("Download of a replaced archive = %v; want a checksum refusal", err)
	}
	// No archive for this platform.
	u.GOOS = "plan9"
	if _, err := u.Download(ctx, Choice{Target: "0.12.0", release: c.release}); err == nil {
		t.Fatal("Download of a missing archive = nil error")
	}
}

// A release also carries gsadmin's archives (gsadmin_X.Y.Z_<os>_<arch>)
// and the server's compose.yaml, listed in the same signed checksums. gs
// update names its own archive exactly, so it never takes either, and a
// release with only gsadmin's archive for a platform has nothing gs can
// install there.
func TestDownloadNeverTakesGsadminOrCompose(t *testing.T) {
	f := newFixture(t)
	both := releasetest.SignedRelease(t, "0.12.0", f.signer, nil, map[string][]byte{
		releasetrust.ArchiveAsset("0.12.0", "linux", "amd64"): []byte("gs archive"),
		"gsadmin_0.12.0_linux_amd64.tar.gz":                   []byte("gsadmin archive"),
		"compose.yaml":                                        []byte("services: {}\n"),
	})
	onlyAdmin := releasetest.SignedRelease(t, "0.12.1", f.signer, nil, map[string][]byte{
		"gsadmin_0.12.1_linux_amd64.tar.gz": []byte("gsadmin archive"),
	})
	repo := releasetest.NewRepo(t, both, onlyAdmin)
	ctx := context.Background()
	u := f.updater(t, repo, "0.11.0")

	c, err := u.Choose(ctx, "0.12.0", "")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := u.Download(ctx, c); err != nil || string(got) != "gs archive" {
		t.Fatalf("Download = %q, %v; want gs's archive", got, err)
	}
	c, err = u.Choose(ctx, "0.12.1", "")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := u.Download(ctx, c); err == nil {
		t.Fatalf("Download with only gsadmin's archive = %q; want an error", got)
	}
}

func TestDownloadOversized(t *testing.T) {
	f := newFixture(t)
	big := make([]byte, maxArchive+1)
	repo := releasetest.NewRepo(t, f.release(t, "0.12.0", f.signer, nil, big))
	u := f.updater(t, repo, "0.11.0")
	c, err := u.Choose(context.Background(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Download(context.Background(), c); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("Download of an oversized archive = %v", err)
	}
}

// The key list a gs update trusted is stored; a later run refuses an older
// one, even when the release carrying the newer one is gone.
func TestChooseStoresKeyList(t *testing.T) {
	f := newFixture(t)
	rotated := releasetest.NewKey(t)
	v2 := releasetest.List(t, f.root, 2, rotated)
	repo := releasetest.NewRepo(t, f.release(t, "0.12.0", rotated, nil, []byte("a")).AttachList(v2))
	ctx := context.Background()
	u := f.updater(t, repo, "0.11.0")
	if c, err := u.Choose(ctx, "", ""); err != nil || c.Target != "0.12.0" {
		t.Fatalf("Choose = %+v, %v; want 0.12.0, signed by the rotated key", c, err)
	}
	if _, seen := u.loadKeys(); seen != 2 {
		t.Fatalf("stored key list = %d; want 2", seen)
	}
	// The release with list 2 is gone, and one signed by the dropped key
	// is all there is: the stored list still decides, so it is refused.
	u.Source = releasetest.NewRepo(t, f.release(t, "0.12.1", f.signer, nil, []byte("b"))).Source()
	if _, err := u.Choose(ctx, "0.12.1", ""); err == nil {
		t.Fatal("Choose of a release signed by a dropped key = nil error")
	}
	// A release the rotated key signed still verifies with the stored list.
	u.Source = releasetest.NewRepo(t, f.release(t, "0.12.2", rotated, nil, []byte("c"))).Source()
	if c, err := u.Choose(ctx, "", ""); err != nil || c.Target != "0.12.2" {
		t.Fatalf("Choose = %+v, %v; want 0.12.2", c, err)
	}
}

// The committed placeholders trust nothing, so gs update installs nothing.
func TestChoosePlaceholderTrustsNothing(t *testing.T) {
	if releasetrust.Compiled().Err() == nil {
		t.Skip("release/ holds a real root key")
	}
	f := newFixture(t)
	u := f.updater(t, releasetest.NewRepo(t, f.release(t, "0.12.0", f.signer, nil, []byte("a"))), "0.11.0")
	u.Trust = releasetrust.Compiled()
	if c, err := u.Choose(context.Background(), "", ""); err == nil {
		t.Fatalf("Choose with the placeholder trust = %+v; want a refusal", c)
	}
}
