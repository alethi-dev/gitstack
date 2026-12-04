package treesitter

import (
	_ "embed"
	"sort"
)

// Block queries: per-language lists of node patterns whose extent counts as a
// "semantic block" for the diff viewer's expand-to-enclosing-block control.
// They run through the same predicate-free query engine as highlighting, so
// no new wasm exports are needed (the bundled grammar modules expose only the
// minimal parse/query API). Languages without a blocks.scm simply don't
// support block expansion — callers fall back to plain range reveals.

//go:embed queries/go/blocks.scm
var goBlocks []byte

//go:embed queries/python/blocks.scm
var pythonBlocks []byte

//go:embed queries/javascript/blocks.scm
var javascriptBlocks []byte

//go:embed queries/typescript/blocks.scm
var typescriptBlocks []byte

//go:embed queries/tsx/blocks.scm
var tsxBlocks []byte

//go:embed queries/rust/blocks.scm
var rustBlocks []byte

//go:embed queries/bash/blocks.scm
var bashBlocks []byte

//go:embed queries/templ/blocks.scm
var templBlocks []byte

//go:embed queries/gsx/blocks.scm
var gsxBlocks []byte

var blockQueries = map[string][]byte{
	"go":         goBlocks,
	"python":     pythonBlocks,
	"javascript": javascriptBlocks,
	"typescript": typescriptBlocks,
	"tsx":        tsxBlocks,
	"rust":       rustBlocks,
	"bash":       bashBlocks,
	"templ":      templBlocks,
	"gsx":        gsxBlocks,
}

// SupportsBlocks reports whether langID has both a bundled grammar and a
// block query.
func SupportsBlocks(langID string) bool {
	if !Supports(langID) {
		return false
	}
	_, ok := blockQueries[langID]
	return ok
}

// LineRange is a 1-based inclusive line span within a source blob.
type LineRange struct {
	StartLine int
	EndLine   int
}

// BlockRanges parses src and returns the line range of every semantic block
// (per the language's block query), in capture order. Nested blocks appear as
// overlapping ranges. ok=false when the language has no block query; err is
// reserved for engine failures (callers usually treat err like ok=false and
// fall back to a plain reveal).
func BlockRanges(langID string, src []byte) ([]LineRange, bool, error) {
	query, hasQuery := blockQueries[langID]
	if !hasQuery || !Supports(langID) {
		return nil, false, nil
	}
	caps, err := captures(langID, src, query)
	if err != nil {
		return nil, false, err
	}
	starts := lineStartOffsets(src)
	ranges := make([]LineRange, 0, len(caps))
	for _, c := range caps {
		if c.end <= c.start {
			continue
		}
		ranges = append(ranges, LineRange{
			StartLine: lineOfOffset(starts, int(c.start)),
			// end is exclusive; the last byte of the node determines its line.
			EndLine: lineOfOffset(starts, int(c.end)-1),
		})
	}
	return ranges, true, nil
}

// lineStartOffsets returns the byte offset of the start of each 1-based line;
// index i holds line i+1's start.
func lineStartOffsets(src []byte) []int {
	starts := []int{0}
	for i, b := range src {
		if b == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

// lineOfOffset maps a byte offset to its 1-based line number.
func lineOfOffset(starts []int, off int) int {
	// First line start strictly greater than off; the line is the one before.
	i := sort.SearchInts(starts, off+1)
	return i
}
