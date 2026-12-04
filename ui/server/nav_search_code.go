package server

import (
	"context"
	"errors"
	"unicode/utf8"

	"github.com/alethi-dev/gitstack/internal/codesearch"
	"github.com/alethi-dev/gitstack/internal/log"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
)

// The Symbols and Code groups of the bar's search: declarations whose name
// holds the query, and lines that hold it, in the page's repo at the rev
// the page browses. Both run through the code search engine
// (internal/codesearch) and its limits, only on a repo the handler has
// already checked the viewer can read (authz.CanRead), and only under All:
// the chips narrow to groups that have one.

// navSearchCodeMinRunes is the shortest query the Symbols and Code groups
// run for; one letter matches nearly every line.
const navSearchCodeMinRunes = 2

// navSearchCodeRows caps the Code group's rows; its last row opens every
// match.
const navSearchCodeRows = 3

// wantsCode reports whether the search runs the Symbols and Code groups.
func (p navSearchParams) wantsCode() bool {
	return p.Kind == navSearchKindAll && p.Repo != nil && p.SHA != "" &&
		utf8.RuneCountInString(p.Query) >= navSearchCodeMinRunes
}

// navSearchSymbols returns the best symbol matches, nil when the engine
// could not answer (it is logged; the other groups still show).
func (s *Server) navSearchSymbols(ctx context.Context, p navSearchParams) *codesearch.Symbols {
	if err := gsrepo.Validate(p.Repo.Namespace, p.Repo.Name); err != nil {
		return nil
	}
	res, err := s.search().Symbols(ctx, p.Repo.RepoID(), p.SHA, p.Query, p.groupMax(navSearchKindSymbols))
	if err != nil {
		navSearchCodeWarn(ctx, "nav search symbols", p, err)
		return nil
	}
	return res
}

// navSearchCode returns the query's literal, case-insensitive matches with
// the engine's default caps; the group shows the first navSearchCodeRows
// lines and counts the rest. nil when the engine could not answer.
func (s *Server) navSearchCode(ctx context.Context, p navSearchParams) *codesearch.Result {
	if err := gsrepo.Validate(p.Repo.Namespace, p.Repo.Name); err != nil {
		return nil
	}
	res, err := s.search().Search(ctx, p.Repo.RepoID(), p.SHA, codesearch.Query{Pattern: p.Query})
	if err != nil {
		navSearchCodeWarn(ctx, "nav search code", p, err)
		return nil
	}
	return res
}

// navSearchCodeWarn logs an engine failure worth an operator's look: not a
// busy engine, a query the engine refuses, or a viewer who moved on.
func navSearchCodeWarn(ctx context.Context, msg string, p navSearchParams, err error) {
	if errors.Is(err, codesearch.ErrBusy) || errors.Is(err, codesearch.ErrBadPattern) || ctx.Err() != nil {
		return
	}
	log.WarnContext(ctx, msg, "repo", p.Repo.QualifiedName(), "err", err)
}
