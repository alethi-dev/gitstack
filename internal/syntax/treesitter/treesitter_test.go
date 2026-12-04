package treesitter_test

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/syntax/treesitter"
)

func TestSupportsReportsBundledGrammars(t *testing.T) {
	// Bundled: python + tier-1 batch (go/javascript/bash/css/html/rust) + the
	// tier-1 batch-2 set (json/typescript/tsx/yaml/markdown) + templ and gsx.
	for _, id := range []string{
		"python", "go", "javascript", "bash", "css", "html", "rust",
		"json", "typescript", "tsx", "yaml", "markdown", "templ", "gsx",
	} {
		if !treesitter.Supports(id) {
			t.Errorf("Supports(%q) = false, want true (grammar is bundled)", id)
		}
	}
	// An id with no bundled grammar must report false.
	if treesitter.Supports("cobol") {
		t.Error("Supports(cobol) = true, want false (no grammar bundled)")
	}
}

func TestLangIDMapsKnownHints(t *testing.T) {
	if got := treesitter.LangID("TypeScript"); got != "typescript" {
		t.Errorf("LangID(TypeScript) = %q, want typescript", got)
	}
	if got := treesitter.LangID("unknownlang"); got != "" {
		t.Errorf("LangID(unknownlang) = %q, want empty", got)
	}
}

func TestCSSIsNonEmpty(t *testing.T) {
	if treesitter.CSS() == "" {
		t.Fatal("CSS() must return the token stylesheet even with no grammars")
	}
}
