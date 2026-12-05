package server_test

import (
	"strings"
	"testing"

	server "github.com/alethi-dev/gitstack/ui/server"
)

func TestHighlightCacheHit(t *testing.T) {
	t.Parallel()
	c := server.NewHighlightCache(8)
	src := "package foo\nfunc Foo() {}\n"
	got1, lang1, err := c.Highlight("abc123", "foo.go", []byte(src))
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	// Go now has a bundled tree-sitter grammar, so a .go blob renders via the
	// tree-sitter engine (structural ts-* classes) rather than Chroma. The lang
	// label still comes from Chroma's detection ("Go", capitalised) and the
	// Chroma-compatible lntable gutter is preserved by the engine's
	// line-numbered mode.
	if lang1 != "Go" {
		t.Errorf("lang = %q, want Go", lang1)
	}
	if !strings.Contains(got1, "<pre") {
		t.Errorf("highlighted html missing <pre>: %q", got1)
	}
	if !strings.Contains(got1, `class="lntable"`) || !strings.Contains(got1, `class="lnt" id="L1"`) {
		t.Errorf("highlighted html missing line-number gutter: %q", got1)
	}
	if !strings.Contains(got1, `<a class="lnlinks" href="#L1">`) {
		t.Errorf("highlighted html missing linkable line numbers: %q", got1)
	}
	// Tree-sitter rendering must emit structural classes: `func` -> ts-keyword,
	// `Foo` -> ts-function.
	if !strings.Contains(got1, "ts-keyword") || !strings.Contains(got1, "ts-function") {
		t.Errorf("expected tree-sitter ts-* classes (Go now renders via tree-sitter), got: %q", got1)
	}
	got2, _, _ := c.Highlight("abc123", "foo.go", []byte(src))
	if got1 != got2 {
		t.Errorf("cache returned different html")
	}
	if c.Hits() != 1 {
		t.Errorf("hits = %d, want 1", c.Hits())
	}
	if c.Misses() != 1 {
		t.Errorf("misses = %d, want 1", c.Misses())
	}
}

func TestHighlightUsesTreeSitterForBundledLang(t *testing.T) {
	t.Parallel()
	// Python has a bundled tree-sitter grammar, so a .py blob must be rendered
	// by the tree-sitter engine (structural ts-* classes) wrapped in the same
	// Chroma-compatible lntable gutter as Chroma blobs.
	c := server.NewHighlightCache(8)
	src := "def area(self, factor: float) -> float:\n    return self.radius * factor\n"
	got, lang, err := c.Highlight("py-sha", "circle.py", []byte(src))
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	if lang != "Python" {
		t.Errorf("lang = %q, want Python", lang)
	}
	if !strings.Contains(got, "ts-function") {
		t.Errorf("expected tree-sitter ts-function class, got: %s", got)
	}
	if !strings.Contains(got, `class="lntable"`) {
		t.Errorf("expected lntable gutter, got: %s", got)
	}
}

func TestHighlightCacheKeyIncludesEngine(t *testing.T) {
	t.Parallel()
	// With no tree-sitter grammars bundled, every blob is rendered by Chroma
	// and the cache key carries engine="chroma". Two distinct blobs differing
	// only by engine must not collide; same blob must hit.
	c := server.NewHighlightCache(8)
	src := "package foo\nfunc Foo() {}\n"
	_, _, err := c.Highlight("sha-eng", "foo.go", []byte(src))
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	if _, _, err := c.Highlight("sha-eng", "foo.go", []byte(src)); err != nil {
		t.Fatalf("highlight: %v", err)
	}
	if c.Hits() != 1 {
		t.Errorf("hits = %d, want 1 (engine-keyed entry must hit on repeat)", c.Hits())
	}
}

func TestHighlightCacheLRUEviction(t *testing.T) {
	t.Parallel()
	c := server.NewHighlightCache(2)
	c.Highlight("sha-a", "a.go", []byte("package a\n"))
	c.Highlight("sha-b", "b.go", []byte("package b\n"))
	c.Highlight("sha-c", "c.go", []byte("package c\n")) // evicts sha-a
	c.Highlight("sha-a", "a.go", []byte("package a\n")) // miss again
	if c.Misses() != 4 {
		t.Errorf("misses = %d, want 4 (a, b, c, a-refetch)", c.Misses())
	}
}

func TestHighlightBinaryReturnsEmpty(t *testing.T) {
	t.Parallel()
	c := server.NewHighlightCache(2)
	got, lang, err := c.Highlight("sha-bin", "img.png", []byte{0x89, 0x50, 0x4E, 0x47, 0x00, 0x00})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if got != "" {
		t.Errorf("html = %q, want empty for binary", got)
	}
	if lang != "" {
		t.Errorf("lang = %q, want empty for binary", lang)
	}
}

func TestHighlightLicenseDoesNotGuessZed(t *testing.T) {
	t.Parallel()
	c := server.NewHighlightCache(2)
	body := []byte(`Permission is hereby granted.
This permission notice and definition of rights is intentionally prose.
`)
	html, lang, err := c.Highlight("sha-license", "LICENSE", body)
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	if lang != "" {
		t.Errorf("lang = %q, want empty for prose license file", lang)
	}
	if !strings.Contains(html, "<pre") || !strings.Contains(html, "Permission is hereby granted") {
		t.Errorf("license text was not rendered as escaped plain text: %q", html)
	}
}

func TestHighlightDotfileDoesNotGuessLanguage(t *testing.T) {
	t.Parallel()
	c := server.NewHighlightCache(2)
	html, lang, err := c.Highlight("sha-ignore", ".gitignore", []byte("*.log\nnode_modules/\n"))
	if err != nil {
		t.Fatalf("highlight: %v", err)
	}
	if lang != "" {
		t.Errorf("lang = %q, want empty for dotfile", lang)
	}
	if !strings.Contains(html, "*.log") || !strings.Contains(html, "node_modules/") {
		t.Errorf("dotfile text was not rendered as escaped plain text: %q", html)
	}
}

// Starlark files (the landing policy, Bazel and Tilt files) render through
// Python's tree-sitter grammar in the code view.
func TestHighlightStarlarkFiles(t *testing.T) {
	t.Parallel()
	c := server.NewHighlightCache(8)
	src := "def review(r):\n    return [lgtms(1), check(\"build\")]\n"
	for _, file := range []string{".gitstack/policy.star", "pkg/BUILD.bazel", "Tiltfile"} {
		got, lang, err := c.Highlight("star-"+file, file, []byte(src))
		if err != nil {
			t.Fatalf("%s: highlight: %v", file, err)
		}
		if lang != "Python" {
			t.Errorf("%s: lang = %q, want Python", file, lang)
		}
		if !strings.Contains(got, `<span class="ts-keyword">def</span>`) || !strings.Contains(got, `<span class="ts-function">review</span>`) {
			t.Errorf("%s: expected tree-sitter token spans, got: %s", file, got)
		}
	}
}
