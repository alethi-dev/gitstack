package releasetrust_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/releasetrust"
	"github.com/alethi-dev/gitstack/internal/releasetrust/releasetest"
)

// The committed root key and key list must verify together, or every
// release would be refused.
func TestCompiledRealKeysVerify(t *testing.T) {
	if err := releasetrust.Compiled().Err(); err != nil {
		t.Fatal(err)
	}
}

func TestNewTrustRefuses(t *testing.T) {
	root, other, signer := releasetest.NewKey(t), releasetest.NewKey(t), releasetest.NewKey(t)
	good := releasetest.List(t, root, 1, signer)
	for name, tr := range map[string]releasetrust.Trust{
		"not a key":  releasetrust.NewTrust("untrusted comment: not a key\nPLACEHOLDER\n", good),
		"wrong root": releasetrust.NewTrust(other.File(), good),
		"version 0":  releasetrust.NewTrust(root.File(), releasetest.List(t, root, 0, signer)),
		"no keys":    releasetrust.NewTrust(root.File(), releasetest.List(t, root, 1)),
		"zero":       {},
	} {
		if tr.Err() == nil {
			t.Errorf("%s: Err() = nil; want a refusal", name)
		}
		if _, _, err := tr.Newest(0); err == nil {
			t.Errorf("%s: Newest = nil error; want a refusal", name)
		}
	}
}

func TestNewest(t *testing.T) {
	root, other := releasetest.NewKey(t), releasetest.NewKey(t)
	k1, k2 := releasetest.NewKey(t), releasetest.NewKey(t)
	floor := releasetest.List(t, root, 2, k1)
	tr := releasetest.Trust(t, root, floor)

	// A missing list falls back to the compiled-in one.
	l, signed, err := tr.Newest(0)
	if err != nil || l.Version != 2 || string(signed.Body) != string(floor.Body) {
		t.Fatalf("Newest() = %d, %v; want the floor, version 2", l.Version, err)
	}

	// The highest valid version wins; lists signed by another root, or
	// lower than the floor, are skipped.
	v3 := releasetest.List(t, root, 3, k1, k2)
	v4 := releasetest.List(t, root, 4, k2)
	forged := releasetest.List(t, other, 9, k2)
	older := releasetest.List(t, root, 1, k2)
	tampered := releasetrust.SignedList{Body: []byte(strings.Replace(string(v4.Body), `"version": 4`, `"version": 5`, 1)), Sig: v4.Sig}
	l, signed, err = tr.Newest(0, v3, forged, older, v4, tampered)
	if err != nil || l.Version != 4 || string(signed.Body) != string(v4.Body) {
		t.Fatalf("Newest = %d, %v; want version 4", l.Version, err)
	}

	// A list naming a new key verifies a release that key signed, and one
	// that dropped the old key no longer trusts it.
	sums := []byte("0123  gitstack_0.12.0_checksums.txt\n")
	if err := l.Verify(sums, k2.Sign(sums)); err != nil {
		t.Fatalf("v4 refuses k2's signature: %v", err)
	}
	if err := l.Verify(sums, k1.Sign(sums)); err == nil {
		t.Fatal("v4 trusts k1, which it dropped")
	}
	if err := tr.Floor().Verify(sums, k2.Sign(sums)); err == nil {
		t.Fatal("the floor trusts k2, which it never named")
	}

	// Lower than seen: refused, so hiding the newer list cannot bring an
	// older one back.
	if _, _, err := tr.Newest(4, v3); err == nil {
		t.Fatal("Newest(seen 4, v3) = nil error; want a refusal")
	}
	if l, _, err := tr.Newest(4, v4); err != nil || l.Version != 4 {
		t.Fatalf("Newest(seen 4, v4) = %d, %v; want version 4", l.Version, err)
	}
	if _, _, err := tr.Newest(3); err == nil {
		t.Fatal("Newest(seen 3) with only the floor (2) = nil error; want a refusal")
	}
}

// Files made by the minisign command line (a throwaway root and signing
// key; minisign 0.12 signs prehashed by default) verify here.
func TestMinisignCLIFiles(t *testing.T) {
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	tr := releasetrust.NewTrust(string(read("root.pub")), releasetrust.SignedList{Body: read("keys.json"), Sig: read("keys.json.minisig")})
	if err := tr.Err(); err != nil {
		t.Fatal(err)
	}
	if err := tr.Floor().Verify(read("checksums.txt"), read("checksums.txt.minisig")); err != nil {
		t.Fatal(err)
	}
	if err := tr.Floor().Verify(append(read("checksums.txt"), 'x'), read("checksums.txt.minisig")); err == nil {
		t.Fatal("a changed checksums file verifies")
	}
}

func TestParseKeyList(t *testing.T) {
	k := releasetest.NewKey(t)
	l, err := releasetrust.ParseKeyList([]byte(`{"version": 3, "signing_keys": ["` + k.Line() + `"], "later_field": true}`))
	if err != nil || l.Version != 3 || len(l.Keys()) != 1 || l.Keys()[0] != k.Line() {
		t.Fatalf("ParseKeyList = %+v, %v", l, err)
	}
	for name, body := range map[string]string{
		"placeholder": `{"placeholder": "Not a key list.", "version": 0, "signing_keys": []}`,
		"bad key":     `{"version": 1, "signing_keys": ["RWSnotakey"]}`,
		"not json":    `version 1`,
		"negative":    `{"version": -1, "signing_keys": ["` + k.Line() + `"]}`,
	} {
		if _, err := releasetrust.ParseKeyList([]byte(body)); err == nil {
			t.Errorf("ParseKeyList(%s) = nil error", name)
		}
	}
}
