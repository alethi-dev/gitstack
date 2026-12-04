package server

import (
	"strings"

	"github.com/alecthomas/chroma/v2"

	"github.com/alethi-dev/gitstack/internal/codesearch"
	"github.com/alethi-dev/gitstack/internal/syntax/treesitter"
)

// diffHighlightMaxBytes caps the blob size the diff highlighter will process.
// Larger blobs render as plain text (the diff body itself is already capped at
// diffTooLargeBytes, but a small change can live in a very large file).
const diffHighlightMaxBytes = 512 * 1024

// diffHighlightMaxLineBytes caps the longest line the diff highlighter will
// process. Minified/generated one-liners (e.g. a 123KB single-line app.css)
// pass every byte- and line-count guard, but tokenizing one inflates a single
// diff row into hundreds of KB of span HTML (~19k spans measured) that freezes
// the client laying it out. No human-written code line comes close to this
// cap; such blobs render as plain text. The client tokenizer applies the same
// cap (maxHighlightLineLength in ui/widgets/diff-viewer/syntax.tsx).
const diffHighlightMaxLineBytes = 2048

// HighlightLines returns per-line highlighted HTML for a blob — one balanced
// fragment per source line, so line N maps to out[N-1]. It uses the same
// tree-sitter engine as the blob/tree view, rendered without the lntable
// gutter (LineNumbers:false), where newlines sit outside token spans so a
// plain split on "\n" never cuts through an open <span>.
//
// It returns (nil, false) — telling the caller to fall back to plain text /
// the client tokenizer — for binary blobs, blobs over diffHighlightMaxBytes,
// blobs with a line over diffHighlightMaxLineBytes (minified/generated
// one-liners), and languages without a bundled tree-sitter grammar (the
// Chroma fallback is whole-file only and isn't reused here). Results cache by
// blob SHA + language.
func (c *HighlightCache) HighlightLines(blobSHA, filename string, body []byte) ([]string, bool) {
	if len(body) == 0 || len(body) > diffHighlightMaxBytes || codesearch.IsBinary(body) {
		return nil, false
	}
	if longestLine(body) > diffHighlightMaxLineBytes {
		return nil, false
	}
	lexer := matchFilenameLexer(filename)
	if lexer == nil {
		return nil, false
	}
	lang := chroma.Coalesce(lexer).Config().Name
	tsLang := treesitter.LangID(lang)
	if !treesitter.Supports(tsLang) {
		return nil, false
	}

	// Distinct engine suffix so these entries never collide with the blob
	// view's lntable-wrapped "treesitter" entries for the same blob.
	key := blobSHA + "|" + lang + "|treesitter-lines"
	if cached, ok := c.lookup(key); ok {
		return splitHighlightedLines(cached), true
	}
	out, err := treesitter.Highlight(tsLang, body, treesitter.Options{LineNumbers: false})
	if err != nil {
		return nil, false
	}
	c.store(key, out, lang)
	return splitHighlightedLines(out), true
}

// longestLine returns the byte length of the longest line in body.
func longestLine(body []byte) int {
	longest, lineStart := 0, 0
	for i, b := range body {
		if b == '\n' {
			if n := i - lineStart; n > longest {
				longest = n
			}
			lineStart = i + 1
		}
	}
	if n := len(body) - lineStart; n > longest {
		longest = n
	}
	return longest
}

// splitHighlightedLines turns the LineNumbers:false render into one entry per
// source line. renderSpans emits a trailing "\n" for the common case of a file
// ending in a newline; the resulting empty final element is dropped so line N
// maps cleanly to index N-1.
func splitHighlightedLines(body string) []string {
	if body == "" {
		return nil
	}
	lines := strings.Split(body, "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	return lines
}

// lookup returns a cached entry's html by key (and bumps LRU recency). Shared
// by Highlight, HighlightLines and blobScopeRanges.
func (c *HighlightCache) lookup(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.idx[key]; ok {
		c.ll.MoveToFront(el)
		c.hits.Add(1)
		return el.Value.(*cacheEntry).html, true
	}
	c.misses.Add(1)
	return "", false
}

// store inserts html under key and evicts the oldest entries past capacity.
func (c *HighlightCache) store(key, html, lang string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.idx[key]; ok {
		c.ll.MoveToFront(el)
		return
	}
	ent := &cacheEntry{key: key, html: html, lang: lang}
	c.idx[key] = c.ll.PushFront(ent)
	for c.ll.Len() > c.capacity {
		old := c.ll.Back()
		if old == nil {
			break
		}
		c.ll.Remove(old)
		delete(c.idx, old.Value.(*cacheEntry).key)
	}
}
