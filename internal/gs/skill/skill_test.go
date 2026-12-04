package skill

import (
	"strings"
	"testing"
)

func TestContentIsNonEmptyAndNamedGitstack(t *testing.T) {
	got := string(Content())
	if got == "" {
		t.Fatal("Content() is empty; embed failed")
	}
	if !strings.HasPrefix(got, "---\n") {
		t.Fatalf("content should start with YAML frontmatter, got:\n%.40q", got)
	}
	if want := "name: " + Name; !strings.Contains(got, want) {
		t.Fatalf("content frontmatter missing %q", want)
	}
}
