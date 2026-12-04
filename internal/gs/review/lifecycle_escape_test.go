package review

import (
	"bytes"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/render"
)

// TestFormatLandResultEscapesServerText: every server field gs submit prints
// goes through SafeLine. A conflicting file path comes from the repo, so a
// contributor can plant control bytes in it without a hostile server.
func TestFormatLandResultEscapesServerText(t *testing.T) {
	var buf bytes.Buffer
	r := render.New(&buf, render.Options{Plain: true})
	out := formatLandResult(r, landResponse{
		BaseBranch:  "main\x1b[2J",
		Landed:      []landedEntry{{ReviewID: "R1\x1b[2J", LandedCommitSHA: "abc\r"}},
		Restacked:   []restackedEntry{{ReviewID: "R2\x1b[1A", NewPatchset: 2}},
		NeedsRebase: []needsRebaseEntry{{ReviewID: "R3", ConflictingFiles: []string{"ok.go", "a\x1b[2Jb.go"}}},
		GitHubMirror: &mirrorPushEntry{
			Ref:   "refs/heads/x\x1b]0;t\x07",
			State: "failed",
			Error: "push refused",
		},
	})
	if strings.ContainsAny(out, "\x1b\r\x07") {
		t.Fatalf("land output has a raw control byte:\n%q", out)
	}
	if !strings.Contains(out, `a\x1b[2Jb.go`) {
		t.Errorf("land output lacks the escaped conflicting file:\n%s", out)
	}
	if !strings.Contains(out, `\x1b[2J`) {
		t.Errorf("land output lacks the literal \\x1b[2J:\n%s", out)
	}
}
