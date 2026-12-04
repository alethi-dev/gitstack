package server

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/syntax/scopes"
	"github.com/alethi-dev/gitstack/internal/syntax/treesitter"
)

// The scope bar's ranges drop one-line blocks, dedupe, and order by start
// line with the outer block first on a tie, so the client can paint
// innermost-wins in one pass.
func TestEncodeScopeRanges(t *testing.T) {
	t.Parallel()
	got := scopes.Encode(scopes.Normalize([]treesitter.LineRange{
		{StartLine: 20, EndLine: 30},
		{StartLine: 3, EndLine: 3}, // one line: never needs a bar
		{StartLine: 5, EndLine: 18},
		{StartLine: 5, EndLine: 40}, // same start, outer: first
		{StartLine: 20, EndLine: 30},
	}))
	if want := "5-40,5-18,20-30"; got != want {
		t.Errorf("Encode(Normalize(ranges)) = %q, want %q", got, want)
	}
	if got := scopes.Encode(scopes.Normalize(nil)); got != "" {
		t.Errorf("Encode(Normalize(nil)) = %q, want empty", got)
	}
}

func TestBlobScopeRanges(t *testing.T) {
	t.Parallel()
	src := []byte(`package demo

type Cache struct {
	n int
}

func (c *Cache) Get() int {
	f := func() int {
		return c.n
	}
	return f()
}

func One() {}
`)
	c := NewHighlightCache(10)
	got := c.blobScopeRanges("sha1", "demo.go", src)
	// The type, the method, and the closure inside it; One() is one line.
	if want := "3-5,7-12,8-10"; got != want {
		t.Errorf("blobScopeRanges(go) = %q, want %q", got, want)
	}
	// Cached by blob SHA: a second call is a hit with the same answer.
	hits := c.hits.Load()
	if again := c.blobScopeRanges("sha1", "demo.go", src); again != got || c.hits.Load() != hits+1 {
		t.Errorf("second call = %q (hits %d -> %d), want a cache hit", again, hits, c.hits.Load())
	}
	// Languages without a block query, and binary blobs, get no bar.
	if got := c.blobScopeRanges("sha2", "notes.txt", []byte("a\nb\n")); got != "" {
		t.Errorf("plain text scopes = %q, want empty", got)
	}
	if got := c.blobScopeRanges("sha3", "demo.go", []byte("package x\x00\n")); got != "" {
		t.Errorf("binary scopes = %q, want empty", got)
	}
}

func TestHasCodeOutline(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		path, lang string
		want       bool
	}{
		{"main.go", "Go", true},
		{"app.tsx", "TSX", true},
		{"README.md", "markdown", false},
		{"notes.txt", "plaintext", false},
		{"LICENSE", "", false},
	} {
		if got := hasCodeOutline(c.path, c.lang); got != c.want {
			t.Errorf("hasCodeOutline(%q, %q) = %v, want %v", c.path, c.lang, got, c.want)
		}
	}
}
