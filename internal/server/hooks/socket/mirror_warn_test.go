package socket

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// mirrorFailingLines must emit one structured stderr line per failing ref
// (flattened, redacted, truncated) and nothing for a ref whose error is
// blank.
func TestMirrorFailingLines(t *testing.T) {
	if got := mirrorFailingLines(nil); got != "" {
		t.Fatalf("no failures: got %q; want empty", got)
	}
	got := mirrorFailingLines([]gitserver.MirrorFailure{
		{Ref: "refs/heads/main", At: "2026-07-14T02:00:00Z",
			Error: "git push mirror https://x-access-token:ghs_SECRET@github.com/d/u.git:\r\nremote rejected"},
		{Ref: "refs/heads/ok", At: "2026-07-14T02:01:00Z", Error: "  "},
		{Ref: "refs/heads/undated", Error: "boom"},
	})
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %q; want exactly two failing lines", got)
	}
	if !strings.HasPrefix(lines[0], "gs-mirror-failing refs/heads/main 2026-07-14T02:00:00Z ") {
		t.Errorf("line = %q; want the structured prefix", lines[0])
	}
	if lines[1] != "gs-mirror-failing refs/heads/undated - boom" {
		t.Errorf("line = %q; want the undated form", lines[1])
	}
	if strings.Contains(got, "ghs_SECRET") {
		t.Errorf("line leaked credentials: %q", got)
	}
	if strings.Contains(got, "\nremote") || strings.Contains(got, "\r") {
		t.Errorf("error not flattened to one line (CR/LF survived): %q", got)
	}
}
