package server

import (
	"bytes"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/alecthomas/chroma/v2"

	"github.com/alethi-dev/gitstack/internal/codesearch"
	"github.com/alethi-dev/gitstack/internal/log"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/syntax/treesitter"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The search panel's "Code matches" view (views/navbar_code.templ): every
// code match for the query in the page's repo, and a preview around one.
//
//	GET /-/nav/code?repo=&rev=&q=&case=&word=&regex=&paths=
//	GET /-/nav/code/preview?repo=&rev=&q=&case=&word=&regex=&path=&line=
//
// Both answer whoever the bar's search answers (navSearchViewer: a
// signed-in viewer, or a signed-out visitor on the demo repo, within the
// anonSearchLimited budget), gate the repo the way the quick list does
// (navPageRepo: the viewer must be able to read it, else 404), resolve rev
// in-process, and read only through the code search engine and its limits: no request string reaches git. File
// text leaves only through templ's escaping, or through the highlighter,
// which escapes every byte of it.

const (
	// navCodeMaxPaths caps the paths filter.
	navCodeMaxPaths = 1024
	// navCodePreviewContext is how many lines the preview shows either
	// side of the match.
	navCodePreviewContext = 7
)

// navCodeQuery reads the query and its options. paths holds globs split on
// commas and spaces; a leading "-" excludes.
func navCodeQuery(r *http.Request) codesearch.Query {
	v := r.URL.Query()
	q := codesearch.Query{
		Pattern:       strings.TrimSpace(v.Get("q")),
		CaseSensitive: queryFlag(v.Get("case")),
		WholeWord:     queryFlag(v.Get("word")),
		Regex:         queryFlag(v.Get("regex")),
	}
	paths := v.Get("paths")
	if len(paths) > navCodeMaxPaths {
		paths = paths[:navCodeMaxPaths]
	}
	for _, g := range strings.FieldsFunc(paths, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
		if ex, ok := strings.CutPrefix(g, "-"); ok {
			if ex != "" {
				q.ExcludePaths = append(q.ExcludePaths, ex)
			}
			continue
		}
		q.Paths = append(q.Paths, g)
	}
	return q
}

// handleNavCode renders the matches list.
func (s *Server) handleNavCode(w http.ResponseWriter, r *http.Request) {
	viewer, ok := s.navSearchViewer(w, r)
	if !ok {
		return
	}
	rec, rev, sha, ok := s.navPageRepo(w, r, viewer)
	if !ok {
		return
	}
	q := navCodeQuery(r)
	view := views.NavCode{Query: q.Pattern}
	if q.Pattern == "" {
		writeNavFragment(w, r, views.NavCodeResults(view))
		return
	}
	if sha == "" {
		view.Error = "This branch has no commits to search."
		writeNavFragment(w, r, views.NavCodeResults(view))
		return
	}
	if err := gsrepo.Validate(rec.Namespace, rec.Name); err != nil {
		http.NotFound(w, r)
		return
	}
	res, err := s.search().Search(r.Context(), rec.RepoID(), sha, q)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		view.Error = navCodeErrorText(err)
		if view.Error == "" {
			log.WarnContext(r.Context(), "nav code search", "repo", rec.QualifiedName(), "err", err)
			view.Error = "Search failed. Try again."
		}
		writeNavFragment(w, r, views.NavCodeResults(view))
		return
	}
	for _, f := range res.Files {
		file := views.NavCodeFile{Path: f.Path}
		for _, l := range f.Lines {
			file.Lines = append(file.Lines, views.NavCodeLine{
				Line: l.Line,
				URL:  navBlobURL(rec.Namespace, rec.Name, rev, f.Path, l.Line),
				Segs: views.CodeSegs(l.Text, l.Ranges),
			})
		}
		view.Files = append(view.Files, file)
	}
	view.Matches, view.FileCount, view.More = res.MatchCount, res.FileCount, res.Truncated
	writeNavFragment(w, r, views.NavCodeResults(view))
}

// navCodeErrorText words an engine refusal for the viewer: a pattern or
// path filter it will not run, or a busy engine. "" for anything else.
func navCodeErrorText(err error) string {
	reason := func(prefix string) string {
		msg := err.Error()
		if i := strings.Index(msg, ": "); i >= 0 {
			msg = msg[i+2:]
		}
		msg = strings.TrimPrefix(strings.TrimPrefix(msg, "invalid pattern: "), "invalid path glob: ")
		return prefix + msg
	}
	switch {
	case errors.Is(err, codesearch.ErrBadPattern):
		return reason("Invalid pattern: ")
	case errors.Is(err, codesearch.ErrBadGlob):
		return reason("Invalid path filter: ")
	case errors.Is(err, codesearch.ErrBusy):
		return "Search is busy. Try again in a moment."
	}
	return ""
}

// handleNavCodePreview renders the lines around one match, highlighted,
// with the query's matches marked and the enclosing declaration named.
func (s *Server) handleNavCodePreview(w http.ResponseWriter, r *http.Request) {
	viewer, ok := s.navSearchViewer(w, r)
	if !ok {
		return
	}
	rec, rev, sha, ok := s.navPageRepo(w, r, viewer)
	if !ok {
		return
	}
	v := r.URL.Query()
	p := v.Get("path")
	line, err := strconv.Atoi(v.Get("line"))
	if p == "" || len(p) > codeSearchMaxPath || err != nil || line < 1 {
		http.Error(w, "invalid path or line", http.StatusBadRequest)
		return
	}
	view := views.NavCodePreview{
		Path: p,
		Line: line,
		URL:  navBlobURL(rec.Namespace, rec.Name, rev, p, line),
	}
	if err := gsrepo.Validate(rec.Namespace, rec.Name); err != nil || sha == "" {
		http.NotFound(w, r)
		return
	}
	file, err := s.search().File(r.Context(), rec.RepoID(), sha, p)
	content, blobID := file.Content, file.BlobID
	switch {
	case err == nil:
	case errors.Is(err, codesearch.ErrNoFile):
		view.Note = "This file is not on this branch any more."
	case errors.Is(err, codesearch.ErrBinaryFile):
		view.Note = "Binary file."
	case errors.Is(err, codesearch.ErrFileTooLarge):
		view.Note = "This file is too large to preview."
	default:
		if r.Context().Err() != nil {
			return
		}
		log.WarnContext(r.Context(), "nav code preview", "repo", rec.QualifiedName(), "err", err)
		view.Note = "The preview failed to load."
	}
	if view.Note == "" {
		view.Lines, view.Func = navCodePreviewLines(content, blobID, p, line, navCodeQuery(r))
		if len(view.Lines) == 0 {
			view.Note = "This line is past the end of the file."
		}
	}
	writeNavFragment(w, r, views.NavCodePreviewBody(view))
}

// navCodePreviewLines cuts the preview window around line out of content:
// navCodePreviewContext lines either side (more on one side at the file's
// ends), syntax highlighted where the tree-sitter highlighter supports
// the language, with q's matches marked. fn is the name of the innermost
// block around line that the language's block query finds and the
// declaration heuristic names.
func navCodePreviewLines(content []byte, blobID, p string, line int, q codesearch.Query) (lines []views.NavCodePreviewLine, fn string) {
	src := bytes.Split(content, []byte("\n"))
	if n := len(src); n > 0 && len(src[n-1]) == 0 {
		src = src[:n-1]
	}
	if line > len(src) {
		return nil, ""
	}
	first := max(1, line-navCodePreviewContext)
	last := min(len(src), first+2*navCodePreviewContext)
	first = max(1, last-2*navCodePreviewContext)

	var m *codesearch.Matcher
	if q.Pattern != "" {
		m, _ = codesearch.CompileQuery(q)
	}
	hl, ok := SharedHighlightCache().HighlightLines(blobID, p, content)
	if ok && len(hl) != len(src) {
		ok = false
	}
	for no := first; no <= last; no++ {
		text := bytes.TrimSuffix(src[no-1], []byte("\r"))
		if len(text) > codesearch.MaxLineText*4 {
			text = text[:codesearch.MaxLineText*4]
		}
		var ranges [][2]int
		if m != nil {
			ranges = m.LineRanges(text)
		}
		pl := views.NavCodePreviewLine{No: no, Current: no == line}
		if ok && len(text) == len(src[no-1]) {
			pl.HTML = markHighlightedLine(hl[no-1], ranges)
		} else {
			pl.Segs = views.TextSegs(sanitizePreviewText(text), ranges)
		}
		lines = append(lines, pl)
	}
	return lines, enclosingDeclaration(p, content, line)
}

// sanitizePreviewText makes text valid UTF-8 byte for byte, so match
// offsets into it still hold.
func sanitizePreviewText(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	out := []byte(string(b))
	for i := 0; i < len(out); {
		r, size := utf8.DecodeRune(out[i:])
		if r == utf8.RuneError && size == 1 {
			out[i] = '?'
		}
		i += size
	}
	return string(out)
}

// enclosingDeclaration names the innermost block around line (1-based)
// that the language's tree-sitter block query finds and whose first line
// the generic declaration heuristic names: "Highlight" for a line inside
// func (c *Cache) Highlight(...). "" when there is none, or the language
// has no block query.
func enclosingDeclaration(p string, content []byte, line int) string {
	if len(content) > diffHighlightMaxBytes {
		return ""
	}
	lexer := matchFilenameLexer(p)
	if lexer == nil {
		return ""
	}
	ranges, ok, err := treesitter.BlockRanges(treesitter.LangID(chroma.Coalesce(lexer).Config().Name), content)
	if err != nil || !ok {
		return ""
	}
	lines := bytes.Split(content, []byte("\n"))
	best, bestSpan := "", -1
	for _, rg := range ranges {
		if line < rg.StartLine || line > rg.EndLine || rg.StartLine > len(lines) {
			continue
		}
		span := rg.EndLine - rg.StartLine
		if bestSpan >= 0 && span >= bestSpan {
			continue
		}
		if d, ok := codesearch.HeadDeclaration(lines[rg.StartLine-1]); ok {
			best, bestSpan = d.Name, span
		}
	}
	return best
}

// markHighlightedLine wraps the source bytes at ranges (offsets into the
// line's text) in <mark> inside one line of highlighter output. That
// output is escaped text and flat <span class="ts-*">…</span> tokens: a
// tag is copied through, an entity stands for one source byte, and any
// other byte for itself. A mark open at a tag is closed before it and
// reopened after, so the markup stays balanced.
func markHighlightedLine(html string, ranges [][2]int) string {
	if len(ranges) == 0 {
		return html
	}
	const open, closeTag = `<mark class="` + navCodeMarkClass + `">`, `</mark>`
	var b strings.Builder
	src, ri, marking := 0, 0, false
	for i := 0; i < len(html); {
		if html[i] == '<' {
			end := strings.IndexByte(html[i:], '>')
			if end < 0 {
				end = len(html) - i - 1
			}
			if marking {
				b.WriteString(closeTag)
			}
			b.WriteString(html[i : i+end+1])
			if marking {
				b.WriteString(open)
			}
			i += end + 1
			continue
		}
		for ri < len(ranges) && ranges[ri][1] <= src {
			ri++
		}
		inRange := ri < len(ranges) && ranges[ri][0] <= src && src < ranges[ri][1]
		if inRange != marking {
			if inRange {
				b.WriteString(open)
			} else {
				b.WriteString(closeTag)
			}
			marking = inRange
		}
		n := 1
		if html[i] == '&' {
			if semi := strings.IndexByte(html[i:], ';'); semi > 0 {
				n = semi + 1
			}
		}
		b.WriteString(html[i : i+n])
		i += n
		src++
	}
	if marking {
		b.WriteString(closeTag)
	}
	return b.String()
}

// navCodeMarkClass styles a match in the preview, like the quick list's.
const navCodeMarkClass = "rounded-[2px] bg-console-amber/20 text-console-amber-soft in-data-[theme=light]:text-console-amber"
