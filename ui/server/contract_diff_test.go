package server_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	server "github.com/alethi-dev/gitstack/ui/server"
)

// TestDiffContract_GoMatchesTS pins the FileDiff Go JSON shape against the
// TS interface in ui/widgets/diff-viewer/types.ts: every json field reachable
// from FileDiff (its hunks and lines included) must appear there. The check
// is self-extending (collectJSONFields), so a new or renamed Go field fails
// until types.ts names it.
func TestDiffContract_GoMatchesTS(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join("..", "widgets", "diff-viewer", "types.ts"))
	if err != nil {
		t.Fatalf("read types.ts: %v", err)
	}
	ts := string(b)

	fields := map[string]bool{}
	collectJSONFields(reflect.TypeOf(server.FileDiff{}), map[reflect.Type]bool{}, fields)
	if len(fields) < 15 {
		t.Fatalf("only %d fields collected; reflection walk is broken", len(fields))
	}
	for f := range fields {
		if !strings.Contains(ts, f+":") && !strings.Contains(ts, f+"?:") {
			t.Errorf("types.ts missing FileDiff wire field %q", f)
		}
	}
}

// TestContextContract_GoMatchesTS pins the ContextLines/ContextLine wire
// shape (ui/server/diff_context.go) against the TS mirror in
// ui/widgets/diff-viewer/gaps.ts (ContextLinesResponse/ContextLineWire), and
// the shared per-request line cap. Self-extending, like the FileDiff pin.
func TestContextContract_GoMatchesTS(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join("..", "widgets", "diff-viewer", "gaps.ts"))
	if err != nil {
		t.Fatalf("read gaps.ts: %v", err)
	}
	ts := string(b)

	fields := map[string]bool{}
	collectJSONFields(reflect.TypeOf(server.ContextLines{}), map[reflect.Type]bool{}, fields)
	if len(fields) < 8 {
		t.Fatalf("only %d fields collected; reflection walk is broken", len(fields))
	}
	for f := range fields {
		if !strings.Contains(ts, f+":") && !strings.Contains(ts, f+"?:") {
			t.Errorf("gaps.ts missing context wire field %q", f)
		}
	}
	// The client must never request more lines than the server accepts.
	if !strings.Contains(ts, "MAX_CONTEXT_REQUEST_LINES = 2000") || server.MaxContextRequestLines != 2000 {
		t.Errorf("context request cap drifted: gaps.ts vs MaxContextRequestLines=%d", server.MaxContextRequestLines)
	}
}
