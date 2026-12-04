package server_test

import (
	"encoding/json"
	"os"
	"testing"

	server "github.com/alethi-dev/gitstack/ui/server"
)

// TestTreeResponseMatchesGolden pins the required Go TreeResponse JSON fields
// against the golden fixture. New optional entry metadata may be added, but
// these baseline fields must keep round-tripping.
func TestTreeResponseMatchesGolden(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../testdata/fixtures/tree_main_root.json")
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	var got server.TreeResponse
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Rev != "main" {
		t.Errorf("rev = %q, want main", got.Rev)
	}
	if got.Path != "" {
		t.Errorf("path = %q, want empty", got.Path)
	}
	if got.ResolvedSHA == "" {
		t.Errorf("resolved_sha missing")
	}
	if len(got.Entries) != 2 {
		t.Fatalf("entries len = %d, want 2", len(got.Entries))
	}
	if got.Entries[0].Name != "src" || got.Entries[0].Kind != server.TreeEntryKindTree {
		t.Errorf("entry[0] = %+v, want name=src kind=tree", got.Entries[0])
	}
	if got.Entries[0].Mode != "040000" {
		t.Errorf("entry[0].mode = %q, want 040000", got.Entries[0].Mode)
	}
	if got.Entries[1].Name != "README.md" || got.Entries[1].Kind != server.TreeEntryKindBlob {
		t.Errorf("entry[1] = %+v, want name=README.md kind=blob", got.Entries[1])
	}
	if got.Entries[1].Size != 10 {
		t.Errorf("entry[1].size = %d, want 10", got.Entries[1].Size)
	}
}
