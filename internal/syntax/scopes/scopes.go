// Package scopes finds a source file's enclosing-scope blocks: the
// language's tree-sitter block query captures (functions, methods, types),
// minus one-line blocks. The code browser's pinned scope bar shows them,
// and code references resolve a click with them (a local or parameter, a
// field), so the web UI and the git side read them the same way. It also
// owns the file-name to Chroma lexer match both sides key languages on.
package scopes

import (
	"bytes"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"

	"github.com/alethi-dev/gitstack/internal/syntax/treesitter"
)

// MaxBytes is the largest file scopes are found for: the code view's
// render cap (ui/server's BlobMaxRenderSize is this value).
const MaxBytes = 256 * 1024

// Chroma has no lexer for templ or gsx (go-tui's component files). These
// give each a name, so Lexer finds them and treesitter.LangID routes them to
// the bundled grammars. Their rules are Go's: the Chroma fallback, should a
// tree-sitter render fail, reads them as Go.
func init() {
	for _, l := range []struct{ name, glob string }{
		{"templ", "*.templ"},
		{"gsx", "*.gsx"},
	} {
		lexers.Register(chroma.MustNewLexer(
			&chroma.Config{Name: l.name, Aliases: []string{l.name}, Filenames: []string{l.glob}},
			func() chroma.Rules { return lexers.Go.(*chroma.RegexLexer).MustRules().Clone() },
		))
	}
}

// Lexer returns the Chroma lexer for a file name, nil for none. A dotfile
// without an extension gets none.
func Lexer(filename string) chroma.Lexer {
	base := path.Base(filename)
	if strings.HasPrefix(base, ".") && path.Ext(base) == "" {
		return nil
	}
	// lexers.Match tries every registered lexer's filename globs (a few
	// milliseconds a call), and it depends only on the base name, so
	// answers are memoized per base name, up to lexerMemoMax of them.
	if l, ok := lexerMemo.Load(base); ok {
		return l.(lexerMemoEntry).lexer
	}
	l := lexers.Match(filename)
	if l == nil {
		if name, ok := extraFilenames[base]; ok {
			l = lexers.Get(name)
		}
	}
	if lexerMemoCount.Load() < lexerMemoMax {
		if _, loaded := lexerMemo.LoadOrStore(base, lexerMemoEntry{l}); !loaded {
			lexerMemoCount.Add(1)
		}
	}
	return l
}

// extraFilenames are file names no Chroma lexer claims, keyed to the lexer
// that reads them. Chroma's Python lexer already takes Starlark's *.star,
// *.bzl, BUILD, BUILD.bazel, WORKSPACE and MODULE.bazel.
var extraFilenames = map[string]string{
	"Tiltfile": "python",
}

// lexerMemoEntry wraps a possibly nil lexer for the sync.Map.
type lexerMemoEntry struct{ lexer chroma.Lexer }

// lexerMemoMax bounds the base names Lexer remembers; past it, new names
// are matched every time.
const lexerMemoMax = 8192

var (
	lexerMemo      sync.Map
	lexerMemoCount atomic.Int64
)

// Eligible reports whether a file's content is worth parsing for scopes:
// not empty, not over MaxBytes, not binary (a NUL byte in the first 8 KiB,
// git's heuristic).
func Eligible(body []byte) bool {
	if len(body) == 0 || len(body) > MaxBytes {
		return false
	}
	return bytes.IndexByte(body[:min(len(body), 8192)], 0) < 0
}

// Language is the Chroma language name of filename when its tree-sitter
// grammar has a block query; ok is false otherwise. Callers key cached
// scopes on it with the blob id.
func Language(filename string) (lang string, ok bool) {
	lexer := Lexer(filename)
	if lexer == nil {
		return "", false
	}
	lang = chroma.Coalesce(lexer).Config().Name
	return lang, treesitter.SupportsBlocks(treesitter.LangID(lang))
}

// Ranges parses body as lang (from Language) and returns its blocks,
// Normalized. ok is false when the parse fails.
func Ranges(lang string, body []byte) ([]treesitter.LineRange, bool) {
	ranges, ok, err := treesitter.BlockRanges(treesitter.LangID(lang), body)
	if err != nil || !ok {
		return nil, false
	}
	return Normalize(ranges), true
}

// Normalize keeps the multi-line blocks (a one-line block can never scroll
// its first line out of view while its body shows), sorted by start line,
// outer block first on a tie, duplicates dropped, so a client can paint
// innermost-wins in one pass.
func Normalize(ranges []treesitter.LineRange) []treesitter.LineRange {
	kept := make([]treesitter.LineRange, 0, len(ranges))
	for _, r := range ranges {
		if r.EndLine > r.StartLine {
			kept = append(kept, r)
		}
	}
	slices.SortFunc(kept, func(a, b treesitter.LineRange) int {
		if a.StartLine != b.StartLine {
			return a.StartLine - b.StartLine
		}
		return b.EndLine - a.EndLine
	})
	return slices.Compact(kept)
}

// Encode serializes ranges as "start-end,start-end" (1-based, inclusive),
// the scope bar's data attribute.
func Encode(ranges []treesitter.LineRange) string {
	var b strings.Builder
	for i, r := range ranges {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Itoa(r.StartLine))
		b.WriteByte('-')
		b.WriteString(strconv.Itoa(r.EndLine))
	}
	return b.String()
}
