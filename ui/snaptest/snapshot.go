package snaptest

import (
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// assetVersionRE matches a static asset URL's ?v= fingerprint (ui.AssetURL).
var assetVersionRE = regexp.MustCompile(`\?v=[0-9a-f]{12}\b`)

// pageVersionRE matches the gs-page-version meta tag (ui.PageVersion), which
// changes whenever any page asset does.
var pageVersionRE = regexp.MustCompile(`(<meta name="gs-page-version" content=")[0-9a-f]{12}(")`)

// diffVersionRE matches the diff render version (uiserver.DiffRenderVersion)
// in diff-viewer props and pinned diff URLs. It changes with every build.
var diffVersionRE = regexp.MustCompile(`("diffVersion": ?"|rv=)[0-9a-f]{12}`)

// AssertSnapshot is the byte-for-byte HTML golden-file helper shared by the
// UI snapshot tests (ui/server pages, ui/views chrome, ui/components).
//
// Convention:
//   - Pass -update to (re)generate goldens, e.g. `go test ./ui/views/ -update`.
//   - Goldens live at <test-package-dir>/testdata/snapshots/<name>. Go runs
//     tests with the working directory set to their package dir, so a caller
//     in package server_test writes to ui/server/testdata/snapshots/.
//   - Snapshots are reviewed on diff during code review; they are never
//     auto-regenerated in CI. A mismatch means the rendered HTML changed —
//     inspect the diff before deciding to run -update.
var updateSnapshots = flag.Bool("update", false, "update HTML snapshot golden files instead of asserting against them")

// AssertSnapshot compares got byte-for-byte against
// testdata/snapshots/<name> (relative to the calling test's package dir).
// With -update it writes the golden file instead of asserting. Static asset
// ?v= fingerprints change whenever the asset does, so they are normalized
// to ?v=ASSET_VERSION before comparing, the page version to PAGE_VERSION,
// and the diff render version to DIFF_VERSION.
func AssertSnapshot(t *testing.T, got []byte, name string) {
	t.Helper()
	got = assetVersionRE.ReplaceAll(got, []byte("?v=ASSET_VERSION"))
	got = pageVersionRE.ReplaceAll(got, []byte("${1}PAGE_VERSION${2}"))
	got = diffVersionRE.ReplaceAll(got, []byte("${1}DIFF_VERSION"))
	path := filepath.Join("testdata", "snapshots", name)
	if *updateSnapshots {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir snapshots: %v", err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatalf("write snapshot: %v", err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read snapshot %s: %v (run with -update to create)", path, err)
	}
	if string(got) != string(want) {
		t.Fatalf("snapshot %s mismatch.\n--- want ---\n%s\n--- got ---\n%s",
			name, string(want), string(got))
	}
}
