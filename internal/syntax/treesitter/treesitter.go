// Package treesitter provides structural (parse-tree) syntax highlighting for a
// bundled tier of languages, executed via tree-sitter grammars compiled to
// WebAssembly and run under the pure-Go wazero runtime (CGO_ENABLED=0). It is
// the single source of truth for the engine, the bundled grammar set, the
// capture->CSS-class map, and the served stylesheet. Languages without a
// bundled grammar are NOT handled here — callers fall back to Chroma.
package treesitter

import "strings"

// Options controls HTML rendering. LineNumbers emits a Chroma-compatible
// lntable gutter (blob view); off for fenced code in markdown.
type Options struct {
	LineNumbers      bool
	LineAnchorPrefix string // e.g. "L" for #L1 anchors; only used with LineNumbers
}

// langAliases maps Chroma lexer Config().Name values AND markdown fence
// info-strings (lowercased) to a bundled grammar id. Extend as grammars land.
var langAliases = map[string]string{
	"typescript": "typescript", "ts": "typescript", "tsx": "tsx",
	"javascript": "javascript", "js": "javascript", "jsx": "javascript",
	"python": "python", "py": "python",
	// Starlark (policy.star, Bazel, Tilt) is a Python dialect; Python's
	// grammar reads it.
	"starlark": "python", "star": "python", "bzl": "python",
	"go": "go", "golang": "go",
	"rust": "rust", "rs": "rust",
	"json": "json",
	"yaml": "yaml", "yml": "yaml",
	"bash": "bash", "sh": "bash", "shell": "bash",
	"markdown": "markdown", "md": "markdown",
	"html":  "html",
	"css":   "css",
	"templ": "templ",
	"gsx":   "gsx",
}

// LangID normalizes any of the given hints (Chroma lang name, fence
// info-string, extension) to a candidate bundled-grammar id, or "" if none
// match. It does NOT check whether the grammar is actually bundled — use
// Supports for that.
func LangID(hints ...string) string {
	for _, h := range hints {
		if id, ok := langAliases[strings.ToLower(strings.TrimSpace(h))]; ok {
			return id
		}
	}
	return ""
}

// Supports reports whether a grammar for langID is bundled and usable.
func Supports(langID string) bool {
	if langID == "" {
		return false
	}
	_, ok := registry[langID]
	return ok
}

type bundle struct {
	wasm  []byte
	query []byte
}
