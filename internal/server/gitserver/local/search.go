package local

import (
	"context"
	"slices"
	"sync"

	lru "github.com/hashicorp/golang-lru/v2"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/codesearch"
	"github.com/alethi-dev/gitstack/internal/gitcaches"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
	"github.com/alethi-dev/gitstack/internal/syntax/scopes"
)

var _ gitserver.Search = (*Server)(nil)

// defaultCodeSearch is the process's code search engine, so its caches,
// cat-file processes and concurrent-search slots are bounded once per
// process however many Servers exist.
var defaultCodeSearch = sync.OnceValue(func() *codesearch.Engine {
	e := codesearch.New(codesearch.Options{})
	gitcaches.Register(e.ClearCaches)
	return e
})

// WithCodeSearch sets the engine search runs on instead of the process
// default (tests pass their own to observe its git invocations).
func WithCodeSearch(e *codesearch.Engine) Option {
	return func(o *options) { o.codeSearch = e }
}

func (s *Server) engine() *codesearch.Engine {
	if s.opts.codeSearch != nil {
		return s.opts.codeSearch
	}
	return defaultCodeSearch()
}

// Search implements gitserver.Search.
func (s *Server) Search(ctx context.Context, repo gitserver.RepoID, commit string, q codesearch.Query) (*codesearch.Result, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.Search", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (*codesearch.Result, error) {
		return s.engine().Search(ctx, bare, commit, q)
	})
}

// Symbols implements gitserver.Search.
func (s *Server) Symbols(ctx context.Context, repo gitserver.RepoID, commit, query string, limit int) (*codesearch.Symbols, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.Symbols", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (*codesearch.Symbols, error) {
		return s.engine().SymbolSearch(ctx, bare, commit, query, limit)
	})
}

// References implements gitserver.Search, resolving the click site with
// each file's block scopes.
func (s *Server) References(ctx context.Context, repo gitserver.RepoID, commit, name, from string, site codesearch.Site) (*codesearch.References, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.References", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (*codesearch.References, error) {
		return s.engine().ReferencesAt(ctx, bare, commit, name, from, site, fileScopes)
	})
}

// Paths implements gitserver.Search from the engine's tree listing, so
// the server parses ls-tree in one place.
func (s *Server) Paths(ctx context.Context, repo gitserver.RepoID, commit string) ([]string, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.Paths", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) ([]string, error) {
		listing, err := s.engine().Listing(ctx, bare, commit)
		if err != nil {
			return nil, err
		}
		out := make([]string, len(listing.Entries))
		for i, ent := range listing.Entries {
			out[i] = ent.Path
		}
		return out, nil
	})
}

// File implements gitserver.Search. Content may be the engine cache's own
// copy; callers must not modify it.
func (s *Server) File(ctx context.Context, repo gitserver.RepoID, commit, path string) (gitserver.SearchFile, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.File", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (gitserver.SearchFile, error) {
		content, blobID, err := s.engine().File(ctx, bare, commit, path)
		if err != nil {
			return gitserver.SearchFile{}, err
		}
		return gitserver.SearchFile{Content: content, BlobID: blobID}, nil
	})
}

// fileScopes is the codesearch.ScopesFunc references resolve clicks with:
// a file's block spans, cached by blob and language.
func fileScopes(path string, content []byte, blobID string) []codesearch.Scope {
	if !scopes.Eligible(content) {
		return nil
	}
	lang, ok := scopes.Language(path)
	if !ok {
		return nil
	}
	key := blobID + "|" + lang
	if cached, ok := scopeCache.Get(key); ok {
		return slices.Clone(cached)
	}
	ranges, ok := scopes.Ranges(lang, content)
	if !ok {
		return nil
	}
	var out []codesearch.Scope
	for _, r := range ranges {
		out = append(out, codesearch.Scope{Start: r.StartLine, End: r.EndLine})
	}
	scopeCache.Add(key, slices.Clone(out))
	return out
}

// scopeCacheSize bounds the files whose scopes stay cached, as many as
// the web UI's highlight cache holds.
const scopeCacheSize = 1000

var scopeCache = func() *lru.Cache[string, []codesearch.Scope] {
	c, err := lru.New[string, []codesearch.Scope](scopeCacheSize)
	if err != nil {
		panic("gitserver/local: scope cache: " + err.Error())
	}
	gitcaches.Register(c.Purge)
	return c
}()
