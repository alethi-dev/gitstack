package nextpath_test

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/nextpath"
)

func TestSafe(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"root", "/", "/"},
		{"path query fragment", "/ok/path?x=1#frag", "/ok/path?x=1#frag"},
		{"handle", "/alice", "/alice"},
		// Browsers keep %5C encoded in the path, so it stays same-origin.
		{"percent-encoded backslash", "/%5Cevil.com", "/%5Cevil.com"},
		{"percent-encoded slash", "/%2Fevil.com", "/%2Fevil.com"},
		// Signed-out deep links carry the decoded path, spaces and all.
		{"space in file name", "/ns/repo/blob/main/my file.md", "/ns/repo/blob/main/my file.md"},
		// Browsers encode the space, so this is a path on this host.
		{"space after slash", "/ evil.com", "/ evil.com"},

		{"at the length cap", "/" + strings.Repeat("a", nextpath.MaxLen-1), "/" + strings.Repeat("a", nextpath.MaxLen-1)},
		{"over the length cap", "/" + strings.Repeat("a", nextpath.MaxLen), nextpath.Fallback},

		{"empty", "", nextpath.Fallback},
		{"relative", "dashboard", nextpath.Fallback},
		{"protocol-relative", "//evil.com", nextpath.Fallback},
		{"scheme", "https://evil.com", nextpath.Fallback},
		{"javascript", "javascript:alert(1)", nextpath.Fallback},
		{"slash backslash", `/\evil.com`, nextpath.Fallback},
		{"slash backslash slash", `/\/evil.com`, nextpath.Fallback},
		{"double backslash", `\\evil.com`, nextpath.Fallback},
		{"backslash later in path", `/ok\path`, nextpath.Fallback},
		{"tab", "/\t/evil.com", nextpath.Fallback},
		{"newline", "/\n/evil.com", nextpath.Fallback},
		{"carriage return", "/\r/evil.com", nextpath.Fallback},
		{"leading space", " //evil.com", nextpath.Fallback},
		{"leading space path", " /ok", nextpath.Fallback},
		{"tab after slash", "/\tevil.com", nextpath.Fallback},
		{"space between slashes", "/ /evil.com", nextpath.Fallback},
		{"spaces between slashes", "/  /evil.com", nextpath.Fallback},
		{"no-break space", "/ok\u00a0path", nextpath.Fallback},
		{"nul", "/ok\x00", nextpath.Fallback},
		{"unicode line separator", "/ok ", nextpath.Fallback},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := nextpath.Safe(tt.in); got != tt.want {
				t.Errorf("Safe(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
