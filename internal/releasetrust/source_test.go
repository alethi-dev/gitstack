package releasetrust_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/releasetrust"
	"github.com/alethi-dev/gitstack/internal/releasetrust/releasetest"
)

func TestSourceReleases(t *testing.T) {
	repo := releasetest.NewRepo(t,
		&releasetest.Release{Tag: "v0.9.0"},
		&releasetest.Release{Tag: "v0.10.1"},
		&releasetest.Release{Tag: "v0.11.0", Draft: true},
		&releasetest.Release{Tag: "v0.12.0-rc.1"},
		&releasetest.Release{Tag: "v0.12.0", Prerelease: true},
		&releasetest.Release{Tag: "v0.10.2"},
		&releasetest.Release{Tag: "0.13.0"},
		&releasetest.Release{Tag: "latest"},
	)
	got, err := repo.Source().Releases(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"0.10.2", "0.10.1", "0.9.0"}; !slices.Equal(got, want) {
		t.Fatalf("Releases = %v; want %v", got, want)
	}
}

func TestSourceVerify(t *testing.T) {
	ctx := context.Background()
	root, signer, other := releasetest.NewKey(t), releasetest.NewKey(t), releasetest.NewKey(t)
	list := releasetest.Trust(t, root, releasetest.List(t, root, 1, signer)).Floor()
	archive := releasetrust.ArchiveAsset("0.12.0", "linux", "amd64")
	good := releasetest.SignedRelease(t, "0.12.0", signer,
		&releasetrust.Compat{Version: "0.12.0", MinServer: "0.11.0", MinClient: "0.11.0"},
		map[string][]byte{archive: []byte("archive bytes")})
	old := releasetest.SignedRelease(t, "0.10.2", signer, nil, nil)
	forged := releasetest.SignedRelease(t, "0.12.1", other, nil, nil)
	badCompat := releasetest.SignedRelease(t, "0.12.2", signer, &releasetrust.Compat{Version: "0.12.2", MinServer: "0.11.0"}, nil)
	badCompat.Assets[releasetrust.CompatAsset("0.12.2")] = []byte(`{"version":"0.12.2","min_server":"0.1.0"}`)
	unsigned := releasetest.SignedRelease(t, "0.12.3", signer, nil, nil)
	delete(unsigned.Assets, releasetrust.ChecksumsAsset("0.12.3")+".minisig")
	src := releasetest.NewRepo(t, good, old, forged, badCompat, unsigned).Source()

	r, err := src.Verify(ctx, list, "0.12.0")
	if err != nil {
		t.Fatal(err)
	}
	if r.Compat == nil || r.Compat.MinServer != "0.11.0" {
		t.Fatalf("Compat = %+v; want min_server 0.11.0", r.Compat)
	}
	if err := r.Check(archive, []byte("archive bytes")); err != nil {
		t.Fatal(err)
	}
	if err := r.Check(archive, []byte("other bytes")); err == nil {
		t.Fatal("Check accepted bytes that do not match the checksum")
	}
	if err := r.Check("gitstack_0.12.0_darwin_arm64.tar.gz", nil); err == nil {
		t.Fatal("Check accepted an asset the checksums do not list")
	}
	for server, want := range map[string]bool{"0.11.0": true, "0.12.0+2026.11.01.a1b2c3d": true, "0.10.9": false, "dev": true, "": true} {
		if got := r.Supports(server); got != want {
			t.Errorf("Supports(%q) = %v; want %v", server, got, want)
		}
	}

	// A release from before compat.json counts as supporting any server.
	if r, err := src.Verify(ctx, list, "0.10.2"); err != nil || r.Compat != nil || !r.Supports("0.1.0") {
		t.Fatalf("Verify(0.10.2) = %+v, %v; want no compat, supported", r, err)
	}

	for name, v := range map[string]string{
		"signed by a key not on the list": "0.12.1",
		"compat.json changed":             "0.12.2",
		"no signature":                    "0.12.3",
		"missing release":                 "0.13.0",
		"not a version":                   "../0.12.0",
	} {
		if _, err := src.Verify(ctx, list, v); err == nil {
			t.Errorf("Verify(%s) = nil error", name)
		}
	}
	if _, err := src.Asset(ctx, "0.13.0", "x", 10); !errors.Is(err, releasetrust.ErrNoAsset) {
		t.Errorf("Asset(missing) = %v; want ErrNoAsset", err)
	}
	if _, err := src.Asset(ctx, "0.12.0", archive, 4); err == nil {
		t.Error("Asset over its cap = nil error")
	}
}

func TestSourceKeyList(t *testing.T) {
	ctx := context.Background()
	root, other, k1, k2 := releasetest.NewKey(t), releasetest.NewKey(t), releasetest.NewKey(t), releasetest.NewKey(t)
	tr := releasetest.Trust(t, root, releasetest.List(t, root, 1, k1))
	v2 := releasetest.List(t, root, 2, k1, k2)
	repo := releasetest.NewRepo(t,
		releasetest.SignedRelease(t, "0.12.0", k1, nil, nil).AttachList(v2),
		// The newest release carries a list a stolen release token made.
		releasetest.SignedRelease(t, "0.12.1", k2, nil, nil).AttachList(releasetest.List(t, other, 7, other)),
	)
	src := repo.Source()
	versions, err := src.Releases(ctx)
	if err != nil {
		t.Fatal(err)
	}
	l, signed, err := src.KeyList(ctx, tr, 0, versions)
	if err != nil || l.Version != 2 || string(signed.Body) != string(v2.Body) {
		t.Fatalf("KeyList = %d, %v; want version 2", l.Version, err)
	}
	// Seen version 3 before: the newest found (2) is refused.
	if _, _, err := src.KeyList(ctx, tr, 3, versions); err == nil {
		t.Fatal("KeyList(seen 3) = nil error")
	}
	// No releases with lists: the compiled-in list.
	if l, _, err := src.KeyList(ctx, tr, 0, nil); err != nil || l.Version != 1 {
		t.Fatalf("KeyList(no releases) = %d, %v; want 1", l.Version, err)
	}
}
