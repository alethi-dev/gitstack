package server

import "github.com/alethi-dev/gitstack/internal/syntax/scopes"

// blobScopeRanges returns the blob's enclosing-scope ranges for the code
// browser's pinned scope bar, encoded for a data attribute as
// "start-end,start-end" (1-based, inclusive lines). The ranges are the
// language's tree-sitter block query captures (functions, methods, types:
// the same blocks the review diff expands to), minus one-line blocks, which
// can never scroll their first line out of view while their body shows.
// They are sorted by start line, outer block first on a tie, so the client
// can paint innermost-wins in one pass (package scopes, which the git side
// resolves code references with too).
//
// It returns "" when the language has no bundled grammar or block query,
// the blob is binary or over the render cap, or the parse fails: the page
// then simply shows no scope bar. Results cache by blob SHA and language
// in the shared highlight cache, like the highlighted HTML they sit beside.
func (c *HighlightCache) blobScopeRanges(blobSHA, filename string, body []byte) string {
	if !scopes.Eligible(body) {
		return ""
	}
	lang, ok := scopes.Language(filename)
	if !ok {
		return ""
	}
	key := blobSHA + "|" + lang + "|scopes"
	if cached, ok := c.lookup(key); ok {
		return cached
	}
	ranges, ok := scopes.Ranges(lang, body)
	if !ok {
		return ""
	}
	out := scopes.Encode(ranges)
	c.store(key, out, lang)
	return out
}
