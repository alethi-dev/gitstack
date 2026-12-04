package server

import (
	"context"
	"html"
	"slices"
	"strings"

	"github.com/alecthomas/chroma/v2"
	"golang.org/x/sync/errgroup"

	"github.com/alethi-dev/gitstack/internal/codesearch"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/syntax/treesitter"
)

// The references answer carries each returned line's syntax tokens, so the
// code browser's References panel and hover card color code the way the
// source view does, from text (never markup) on the client. A tree-sitter
// language's lines come from the file's cached per-line highlight (the one
// the review diff uses); any other language's are lexed line by line with
// Chroma, which needs no file read. The work is capped: only the lines the
// answer returns, and only the first refTokenFiles files and refTokenLines
// lines of it.
const (
	refTokenFiles = 40
	refTokenLines = 300
)

// refTokenWorkers bounds how many files are read and highlighted at once
// for one answer.
const refTokenWorkers = 8

// addReferenceTokens fills Tokens on refs' definitions and, unless
// defsOnly (the hover card, which shows one definition), uses. The files
// the budget covers are loaded (read and highlighted, both cached)
// concurrently first. The uses slices are shared with the engine's cache,
// so each is copied before it is written.
func (s *Server) addReferenceTokens(ctx context.Context, repo gitserver.RepoID, sha string, refs *codesearch.References, defsOnly bool) {
	type slot struct {
		path string
		lm   *codesearch.LineMatch
	}
	var slots []slot
	for i := range refs.Definitions {
		slots = append(slots, slot{refs.Definitions[i].Path, &refs.Definitions[i].LineMatch})
	}
	for i := range refs.OtherDefinitions {
		if defsOnly {
			break
		}
		slots = append(slots, slot{refs.OtherDefinitions[i].Path, &refs.OtherDefinitions[i].LineMatch})
	}
	for i := range refs.Files {
		if defsOnly {
			break
		}
		refs.Files[i].Uses = slices.Clone(refs.Files[i].Uses)
		for j := range refs.Files[i].Uses {
			slots = append(slots, slot{refs.Files[i].Path, &refs.Files[i].Uses[j]})
		}
	}
	if len(slots) > refTokenLines {
		slots = slots[:refTokenLines]
	}
	files := map[string]*refTokenFile{}
	var order []*refTokenFile
	for _, sl := range slots {
		if _, ok := files[sl.path]; !ok && len(order) < refTokenFiles {
			f := &refTokenFile{path: sl.path}
			files[sl.path] = f
			order = append(order, f)
		}
	}
	var g errgroup.Group
	g.SetLimit(refTokenWorkers)
	for _, f := range order {
		g.Go(func() error {
			if ctx.Err() == nil {
				f.load(ctx, s, repo, sha)
			}
			return nil
		})
	}
	_ = g.Wait()
	for _, sl := range slots {
		if f := files[sl.path]; f != nil {
			sl.lm.Tokens = f.tokens(sl.lm)
		}
	}
}

// refTokenFile is one file's highlighter: per-line tree-sitter HTML when
// the language has a grammar, else a Chroma lexer.
type refTokenFile struct {
	path  string
	lines []string // tree-sitter per-line HTML, or nil
	lexer chroma.Lexer
}

func (f *refTokenFile) load(ctx context.Context, s *Server, repo gitserver.RepoID, sha string) {
	lexer := matchFilenameLexer(f.path)
	if lexer == nil {
		return
	}
	lexer = chroma.Coalesce(lexer)
	if treesitter.Supports(treesitter.LangID(lexer.Config().Name)) {
		file, err := s.search().File(ctx, repo, sha, f.path)
		if err != nil {
			return
		}
		if lines, ok := sharedHighlightCache.HighlightLines(file.BlobID, f.path, file.Content); ok {
			f.lines = lines
			return
		}
	}
	// No grammar, or a file the per-line highlighter declines (too big, a
	// minified line): lex each returned line on its own.
	f.lexer = lexer
}

// tokens returns the line's tokens, cut to its text window, or nil when
// they cannot be made to line up with the text exactly.
func (f *refTokenFile) tokens(lm *codesearch.LineMatch) [][2]string {
	var toks [][2]string
	switch {
	case f.lines != nil:
		if lm.Line < 1 || lm.Line > len(f.lines) {
			return nil
		}
		toks = parseHighlightedLine(f.lines[lm.Line-1])
	case f.lexer != nil && lm.Offset == 0:
		it, err := f.lexer.Tokenise(nil, lm.Text)
		if err != nil {
			return nil
		}
		for _, t := range it.Tokens() {
			toks = append(toks, [2]string{chromaClass(t.Type), strings.TrimSuffix(t.Value, "\n")})
		}
	default:
		return nil
	}
	return windowTokens(toks, lm.Offset, lm.Text)
}

// parseHighlightedLine splits one line of the tree-sitter renderer's
// output (escaped text and <span class="ts-...">escaped</span> runs, never
// nested) into [class, text] tokens.
func parseHighlightedLine(h string) [][2]string {
	var out [][2]string
	for h != "" {
		i := strings.Index(h, `<span class="`)
		if i < 0 {
			out = append(out, [2]string{"", html.UnescapeString(h)})
			break
		}
		if i > 0 {
			out = append(out, [2]string{"", html.UnescapeString(h[:i])})
		}
		h = h[i+len(`<span class="`):]
		q := strings.Index(h, `">`)
		e := strings.Index(h, `</span>`)
		if q < 0 || e < q {
			return nil
		}
		out = append(out, [2]string{h[:q], html.UnescapeString(h[q+2 : e])})
		h = h[e+len(`</span>`):]
	}
	return out
}

// windowTokens cuts full-line tokens to the byte window [offset,
// offset+len(text)) and checks they spell text exactly (a line whose
// invalid UTF-8 was replaced in text will not, and gets no tokens).
func windowTokens(toks [][2]string, offset int, text string) [][2]string {
	var out [][2]string
	pos := 0
	end := offset + len(text)
	for _, t := range toks {
		s, e := pos, pos+len(t[1])
		pos = e
		if e <= offset || s >= end {
			continue
		}
		v := t[1][max(offset-s, 0) : len(t[1])-max(e-end, 0)]
		if v == "" {
			continue
		}
		if n := len(out); n > 0 && out[n-1][0] == t[0] {
			out[n-1][1] += v
			continue
		}
		out = append(out, [2]string{t[0], v})
	}
	var b strings.Builder
	for _, t := range out {
		b.WriteString(t[1])
	}
	if b.String() != text {
		return nil
	}
	return out
}
