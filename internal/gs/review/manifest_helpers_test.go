package review

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

func TestLoadOrInitManifestAbsent(t *testing.T) {
	dir := t.TempDir()
	m, err := loadOrInitManifest(dir, "feat")
	if err != nil {
		t.Fatal(err)
	}
	if m.Branch != "feat" || m.BranchTip != "" || len(m.Reviews) != 0 {
		t.Fatalf("unexpected manifest: %+v", m)
	}
}

func TestLoadOrInitManifestExisting(t *testing.T) {
	dir := t.TempDir()
	want := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("a", 40),
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: strings.Repeat("a", 40)},
		},
	}
	if err := manifest.Save(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err := loadOrInitManifest(dir, "feat")
	if err != nil {
		t.Fatal(err)
	}
	if got.Branch != want.Branch || got.BranchTip != want.BranchTip || len(got.Reviews) != 1 || got.Reviews[0].ReviewID != "R1" {
		t.Fatalf("roundtrip mismatch: %+v", got)
	}
}
