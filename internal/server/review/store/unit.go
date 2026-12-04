package store

import (
	"context"
	"errors"
	"time"
)

// A unit of work's deadline. Postgres runs each unit under a deadline
// (reviewdb.ApplyTimeout, 5 seconds) so a hung database refuses fast
// rather than hold the repo lock or a client's push; a unit that runs past
// it fails with ErrUnitDeadline. Most units are a handful of statements;
// a caller whose unit grows with its input (a catch-up writes a patchset
// per manifest row) asks for more with WithUnitTimeout.

// ErrUnitDeadline is a unit of work that began (it had a connection and
// sent its first statement) and then ran past its deadline: the unit was
// too slow, not the database unreachable. It is also ErrUnavailable, so
// callers that only ask "is review storage there" answer as before; a
// caller that counts failures (the catch-up's strikes) tells the two apart
// by asking for ErrUnitDeadline first.
var ErrUnitDeadline = errors.New("reviewstore: the unit of work ran past its deadline")

// MaxUnitTimeout is the longest deadline a unit may ask for.
const MaxUnitTimeout = 30 * time.Second

type unitTimeoutKey struct{}

// WithUnitTimeout returns ctx under which an Apply's unit of work runs
// under d instead of the backend's own deadline, capped at MaxUnitTimeout.
// Git applies each write as it is made and has no unit deadline.
func WithUnitTimeout(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, unitTimeoutKey{}, min(d, MaxUnitTimeout))
}

// UnitTimeout is the deadline WithUnitTimeout put on ctx; ok is false when
// none was.
func UnitTimeout(ctx context.Context) (d time.Duration, ok bool) {
	d, ok = ctx.Value(unitTimeoutKey{}).(time.Duration)
	return d, ok
}
