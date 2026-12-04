package repostate

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

func TestManifestMirrored(t *testing.T) {
	wd := initRepoWithCommit(t)
	m := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: "1111111111111111111111111111111111111111",
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: "1111111111111111111111111111111111111111"}},
	}

	// No mirror ref yet: the manifest is not mirrored (an unpushed carve).
	if ManifestMirrored(context.Background(), wd, m) {
		t.Fatal("no mirror ref: want not mirrored")
	}

	// Write the mirror ref with the same blob: mirrored.
	blob, err := manifest.MarshalBlob(m)
	if err != nil {
		t.Fatal(err)
	}
	hash := exec.Command("git", "-C", wd, "hash-object", "-w", "--stdin")
	hash.Stdin = bytes.NewReader(blob)
	sha, err := hash.Output()
	if err != nil {
		t.Fatal(err)
	}
	ref := "refs/gitstack/branches/feat/manifest"
	if out, err := exec.Command("git", "-C", wd, "update-ref", ref, strings.TrimSpace(string(sha))).CombinedOutput(); err != nil {
		t.Fatalf("update-ref: %v\n%s", err, out)
	}
	if !ManifestMirrored(context.Background(), wd, m) {
		t.Fatal("matching mirror ref: want mirrored")
	}

	// Local manifest moves past the mirror (a fresh carve): not mirrored.
	m.Reviews = append(m.Reviews, manifest.ManifestRow{ReviewID: "R2", TipSHA: "2222222222222222222222222222222222222222"})
	if ManifestMirrored(context.Background(), wd, m) {
		t.Fatal("diverged manifest: want not mirrored")
	}

	if ManifestMirrored(context.Background(), wd, nil) {
		t.Fatal("nil manifest: want not mirrored")
	}
}

func TestManifestMirroredIgnoresTransientResolves(t *testing.T) {
	wd := initRepoWithCommit(t)
	m := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: "1111111111111111111111111111111111111111",
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: "1111111111111111111111111111111111111111"}},
	}

	// A push that carried --resolves recorded the drained thread ids in the
	// mirror blob; the on-disk manifest never persists them. The manifests are
	// otherwise identical, so the file must still count as mirrored — a
	// resolves-only difference wedged post-land cleanup before this tolerance.
	withResolves := *m
	withResolves.Resolves = []string{"01KX8GE1G25VSXBTZP21R68WF9"}
	blob, err := manifest.MarshalBlob(&withResolves)
	if err != nil {
		t.Fatal(err)
	}
	hash := exec.Command("git", "-C", wd, "hash-object", "-w", "--stdin")
	hash.Stdin = bytes.NewReader(blob)
	sha, err := hash.Output()
	if err != nil {
		t.Fatal(err)
	}
	ref := "refs/gitstack/branches/feat/manifest"
	if out, err := exec.Command("git", "-C", wd, "update-ref", ref, strings.TrimSpace(string(sha))).CombinedOutput(); err != nil {
		t.Fatalf("update-ref: %v\n%s", err, out)
	}
	if !ManifestMirrored(context.Background(), wd, m) {
		t.Fatal("resolves-only difference: want mirrored")
	}

	// Over-acceptance guard: tolerance must be limited to transient fields. A
	// mirror that differs in PERSISTENT content (an extra review row) on top
	// of the resolves noise must still read as not mirrored.
	diverged := *m
	diverged.Resolves = []string{"01KX8GE1G25VSXBTZP21R68WF9"}
	diverged.Reviews = append(append([]manifest.ManifestRow{}, m.Reviews...),
		manifest.ManifestRow{ReviewID: "R2", TipSHA: "2222222222222222222222222222222222222222"})
	diverged.BranchTip = "2222222222222222222222222222222222222222"
	dblob, err := manifest.MarshalBlob(&diverged)
	if err != nil {
		t.Fatal(err)
	}
	dhash := exec.Command("git", "-C", wd, "hash-object", "-w", "--stdin")
	dhash.Stdin = bytes.NewReader(dblob)
	dsha, err := dhash.Output()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", wd, "update-ref", ref, strings.TrimSpace(string(dsha))).CombinedOutput(); err != nil {
		t.Fatalf("update-ref: %v\n%s", err, out)
	}
	if ManifestMirrored(context.Background(), wd, m) {
		t.Fatal("persistent difference alongside resolves: want not mirrored")
	}
}

// A mirror blob the current schema cannot parse (garbage, or a newer schema's
// unknown field tripping DisallowUnknownFields) must read as NOT mirrored: the
// conservative default protects the on-disk copy as a potential only-copy.
// Load-bearing — flipping this to "mirrored" would let sync/cleanup clear an
// unpushed carve — so pin it.
func TestManifestMirroredUnparseableMirror(t *testing.T) {
	wd := initRepoWithCommit(t)
	m := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: "1111111111111111111111111111111111111111",
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: "1111111111111111111111111111111111111111"}},
	}

	hash := exec.Command("git", "-C", wd, "hash-object", "-w", "--stdin")
	hash.Stdin = bytes.NewReader([]byte("{not valid manifest json"))
	sha, err := hash.Output()
	if err != nil {
		t.Fatal(err)
	}
	ref := "refs/gitstack/branches/feat/manifest"
	if out, err := exec.Command("git", "-C", wd, "update-ref", ref, strings.TrimSpace(string(sha))).CombinedOutput(); err != nil {
		t.Fatalf("update-ref: %v\n%s", err, out)
	}
	if ManifestMirrored(context.Background(), wd, m) {
		t.Fatal("unparseable mirror: want not mirrored")
	}
}
