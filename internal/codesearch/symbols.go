package codesearch

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sync/singleflight"
)

// Symbol kinds.
const (
	SymbolFunc  = "func"
	SymbolType  = "type"
	SymbolConst = "const"
	SymbolVar   = "var"
)

const (
	// maxSymbols caps one (repo, commit) symbol index; declarations past
	// it are not indexed and the index is marked truncated.
	maxSymbols = 200_000
	// maxSymbolLine skips longer lines when indexing: minified or
	// generated code, where a "declaration" is noise.
	maxSymbolLine = 1000
	// symbolCacheBytes bounds the symbol indexes cached across all repos.
	symbolCacheBytes = 32 << 20
	// symbolBuildTimeout bounds building one index. A build cut short is
	// cached as it stands, marked truncated: the commit never changes,
	// and rebuilding on every keystroke would cost more than it finds.
	symbolBuildTimeout = 10 * time.Second
	// MaxSymbolResults is the most symbols one query may ask for.
	MaxSymbolResults = 100
)

// Symbol is one declaration in a commit's tree.
type Symbol struct {
	Name string `json:"name"`
	// Kind is one of the Symbol* kinds.
	Kind string `json:"kind"`
	Path string `json:"path"`
	// Line is the 1-based line of the declaration.
	Line int `json:"line"`
}

// Symbols is a symbol query's answer: the best matches, ranked, and how
// many matched in all.
type Symbols struct {
	SHA     string   `json:"sha"`
	Symbols []Symbol `json:"symbols"`
	// Total counts every indexed symbol that matched.
	Total int `json:"total"`
	// Truncated is set when the index does not hold every declaration at
	// the commit (a cap or its build deadline was hit).
	Truncated bool `json:"truncated"`
}

// symbolIndex is every declaration at one commit, in path then line order.
type symbolIndex struct {
	syms []Symbol
	// lower holds each name lowercased (sharing the name's memory when
	// there was nothing to lower).
	lower     []string
	truncated bool
}

type symbolCache struct {
	lru    *lru[listingKey, *symbolIndex]
	flight singleflight.Group
}

func newSymbolCache() *symbolCache {
	return &symbolCache{lru: newLRU[listingKey, *symbolIndex](symbolCacheBytes)}
}

// symbolKind maps a declaration keyword onto a symbol kind. Variables and
// constants count only when declared at the start of the line (top level
// in most languages): indented ones are locals.
func symbolKind(d Decl, indented bool) (string, bool) {
	switch d.Keyword {
	case KeywordShellFunc:
		// "name() {" also opens a JS method, and a control statement
		// written without a space; those keywords are not names.
		return SymbolFunc, !notShellFuncName[d.Name]
	case "func", "function", "function*", "def", "fn", "fun":
		return SymbolFunc, true
	case "type", "class", "struct", "interface", "enum", "trait":
		return SymbolType, true
	case "const":
		return SymbolConst, !indented
	case "let", "var", "mut":
		return SymbolVar, !indented
	}
	return "", false
}

// fileSymbols extracts the declarations in content, a text file at path.
func fileSymbols(content []byte, path string) []Symbol {
	var out []Symbol
	for no, rest := 1, content; len(rest) > 0; no++ {
		line := rest
		if i := bytes.IndexByte(rest, '\n'); i >= 0 {
			line, rest = rest[:i], rest[i+1:]
		} else {
			rest = nil
		}
		// Every declaration opens with a letter, an underscore or
		// indentation; most lines fail this before the regexp runs.
		if len(line) == 0 || len(line) > maxSymbolLine || !mayDeclare(line[0]) {
			continue
		}
		d, ok := HeadDeclaration(line)
		if !ok {
			continue
		}
		kind, ok := symbolKind(d, line[0] == ' ' || line[0] == '\t')
		if !ok || !utf8.ValidString(d.Name) {
			continue
		}
		out = append(out, Symbol{Name: d.Name, Kind: kind, Path: path, Line: no})
	}
	return out
}

var notShellFuncName = map[string]bool{
	"if": true, "for": true, "while": true, "switch": true, "catch": true,
	"with": true, "return": true, "function": true, "constructor": true,
}

func mayDeclare(c byte) bool {
	return c == ' ' || c == '\t' || c == '_' || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || c >= utf8.RuneSelf
}

// SymbolSearch finds the declarations at commit sha (a full commit id) in
// the bare repo at gitDir whose name contains query, case-insensitively:
// exact names first, then prefixes, then the rest, shorter names first
// within each. It returns at most limit (1..MaxSymbolResults) of them.
// The first query at a commit builds its symbol index from every text
// file, the way a search reads them; later ones are served from the
// cache.
func (e *Engine) SymbolSearch(ctx context.Context, gitDir, sha, query string, limit int) (*Symbols, error) {
	if !ValidSHA(sha) {
		return nil, ErrBadRevision
	}
	switch {
	case query == "":
		return nil, badPattern("empty")
	case len(query) > MaxPatternBytes:
		return nil, badPattern("longer than %d bytes", MaxPatternBytes)
	case !utf8.ValidString(query):
		return nil, badPattern("not valid UTF-8")
	}
	limit = clampLimit(limit, 10, MaxSymbolResults)
	idx, err := e.symbolIndex(ctx, gitDir, sha)
	if err != nil {
		return nil, err
	}
	return idx.query(sha, strings.ToLower(query), limit), nil
}

func (idx *symbolIndex) query(sha, q string, limit int) *Symbols {
	type hit struct {
		i, rank int
	}
	better := func(a, b hit) bool {
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		sa, sb := idx.syms[a.i], idx.syms[b.i]
		if len(sa.Name) != len(sb.Name) {
			return len(sa.Name) < len(sb.Name)
		}
		// Index order (path, then line) breaks the rest of the ties.
		return a.i < b.i
	}
	out := &Symbols{SHA: sha, Symbols: []Symbol{}, Truncated: idx.truncated}
	var top []hit
	for i, name := range idx.lower {
		at := strings.Index(name, q)
		if at < 0 {
			continue
		}
		out.Total++
		h := hit{i: i, rank: 2}
		switch {
		case len(name) == len(q):
			h.rank = 0
		case at == 0:
			h.rank = 1
		}
		if len(top) == limit && !better(h, top[len(top)-1]) {
			continue
		}
		pos := sort.Search(len(top), func(k int) bool { return better(h, top[k]) })
		if len(top) < limit {
			top = append(top, hit{})
		}
		copy(top[pos+1:], top[pos:])
		top[pos] = h
	}
	for _, h := range top {
		out.Symbols = append(out.Symbols, idx.syms[h.i])
	}
	return out
}

// symbolIndex returns the cached index for (gitDir, sha), building it on a
// miss. Concurrent misses share one build, which runs detached from any
// one caller's cancellation (bounded by symbolBuildTimeout instead) and
// holds one of the engine's search slots while it reads.
func (e *Engine) symbolIndex(ctx context.Context, gitDir, sha string) (*symbolIndex, error) {
	key := listingKey{gitDir: gitDir, sha: sha}
	if idx, ok := e.symbols.lru.get(key); ok {
		return idx, nil
	}
	ch := e.symbols.flight.DoChan(gitDir+"\x00"+sha, func() (any, error) {
		bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), symbolBuildTimeout)
		defer cancel()
		idx, err := e.buildSymbolIndex(bctx, gitDir, sha)
		if err != nil {
			return nil, err
		}
		e.symbols.lru.put(key, idx, idx.cost(gitDir))
		return idx, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.(*symbolIndex), nil
	}
}

// cost approximates the index's bytes: each symbol's name and fields, its
// path once per file (the symbols of a file share it).
func (idx *symbolIndex) cost(gitDir string) int64 {
	n := int64(len(gitDir) + 128)
	last := ""
	for i, s := range idx.syms {
		n += int64(len(s.Name)) + 72
		if idx.lower[i] != s.Name {
			n += int64(len(s.Name))
		}
		if s.Path != last {
			n += int64(len(s.Path))
			last = s.Path
		}
	}
	return n
}

func (e *Engine) buildSymbolIndex(ctx context.Context, gitDir, sha string) (*symbolIndex, error) {
	release, err := e.acquireSearch(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	l, err := e.Listing(ctx, gitDir, sha)
	if err != nil {
		return nil, err
	}
	idx := &symbolIndex{truncated: l.Truncated}
	cands := make([]Entry, 0, len(l.Entries))
	for _, ent := range l.Entries {
		if !ent.IsSymlink() && ent.Size <= e.opts.MaxBlobBytes {
			cands = append(cands, ent)
		}
	}
	// Blobs stream in path order into a few extracting workers, as in a
	// search; each file's symbols land in its own slot, so the index is
	// in path order whichever worker finished first.
	perFile := make([][]Symbol, len(cands))
	type job struct {
		i    int
		data []byte
	}
	jobs := make(chan job, maxSearchWorkers*2)
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), maxSearchWorkers) {
		wg.Go(func() {
			for j := range jobs {
				perFile[j.i] = fileSymbols(j.data, cands[j.i].Path)
			}
		})
	}
	walkErr := e.readBlobs(ctx, gitDir, cands, func(i int, b blob) error {
		if b.binary {
			return nil
		}
		select {
		case jobs <- job{i: i, data: b.data}:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	close(jobs)
	wg.Wait()
	switch {
	case walkErr == nil:
	case errors.Is(walkErr, context.DeadlineExceeded):
		idx.truncated = true
	default:
		return nil, walkErr
	}
	for _, syms := range perFile {
		if room := maxSymbols - len(idx.syms); len(syms) > room {
			syms, idx.truncated = syms[:room], true
		}
		idx.syms = append(idx.syms, syms...)
	}
	idx.lower = make([]string, len(idx.syms))
	for i, s := range idx.syms {
		idx.lower[i] = strings.ToLower(s.Name)
	}
	return idx, nil
}
