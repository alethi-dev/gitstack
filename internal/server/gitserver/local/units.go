package local

import (
	"errors"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// Units of work (docs/design/2026-10-20-review-data-in-postgres.md, Writes,
// rule 3): an operation whose record writes are contiguous, with no git
// write between them, makes them in one store.Apply, which Postgres runs as
// one transaction. Split, fold, reorder, carve and a land's record apply
// do; an operation that interleaves git and record writes (create,
// abandon, rebase, revert, settings proposals, the PR paths) keeps each
// record write its own unit, where it always was. Whatever git a grouped
// operation needs (a manifest read, an ancestry check) runs before its
// unit, so the unit is SQL alone and stays well inside its 5-second
// deadline.

// stepError is a failure inside a unit of work, carrying the step's code
// for the refusal the operation has always answered with it.
type stepError struct {
	code string
	err  error
}

func (e *stepError) Error() string { return e.err.Error() }
func (e *stepError) Unwrap() error { return e.err }

// unitStep marks err as the failure of the step code names.
func unitStep(code string, err error) error { return &stepError{code: code, err: err} }

// unitErr is the refusal of a unit of work that failed with err: the code
// of the step that failed, or fallback.
func unitErr(fallback string, err error) *gitserver.StackError {
	var se *stepError
	if errors.As(err, &se) {
		return internalErr(se.code, se.err)
	}
	return internalErr(fallback, err)
}

// errNotAdjacent ends a fold's unit of work when the two reviews are not
// next to each other once the stack's positions are healed.
var errNotAdjacent = errors.New("not_adjacent")
