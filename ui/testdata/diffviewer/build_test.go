package diffviewer

import "testing"

// TestBuildFixture produces a bare repo with a base commit and a patchset-2
// commit exercising every diff status the renderer must handle: added,
// modified, deleted, renamed, binary, plus a multi-hunk modification. It is
// shared by the backend diff tests (ui/server) and the httpserver route test.
func TestBuildFixture(t *testing.T) {
	fx, err := Build(t.TempDir())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if fx.BareRepoPath == "" {
		t.Fatal("BareRepoPath empty")
	}
	if fx.BaseSHA == "" || fx.BaseTreeSHA == "" {
		t.Fatal("BaseSHA/BaseTreeSHA empty")
	}
	if fx.Patchset1TipSHA == "" || fx.Patchset2TipSHA == "" {
		t.Fatal("expected two patchset tips")
	}
	if fx.Patchset1TipSHA == fx.Patchset2TipSHA {
		t.Fatal("patchset tips should differ")
	}

	want := map[string]string{
		"added.txt":     "added",
		"modified.go":   "modified",
		"deleted.md":    "deleted",
		"renamed_to.go": "renamed",
		"logo.png":      "modified",
		"multi_hunk.go": "modified",
	}
	if len(fx.FilesPatchset2) != len(want) {
		t.Errorf("FilesPatchset2 has %d files, want %d (%v)", len(fx.FilesPatchset2), len(want), fx.FilesPatchset2)
	}
	for path, status := range want {
		got, ok := fx.FilesPatchset2[path]
		if !ok {
			t.Errorf("missing file %s in patchset 2", path)
			continue
		}
		if got != status {
			t.Errorf("file %s status %q, want %q", path, got, status)
		}
	}
}
