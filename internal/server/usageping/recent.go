package usageping

import (
	"context"
	"errors"
	"fmt"
)

// Recent is the ping's Errors and Activity groups on their own, for the
// admin overview: errors in the last 24 hours and the last 7 days' use,
// reviews created and landed among it.
type Recent struct {
	// Errors is nil when the group could not be read, or the source has
	// no Errors func.
	Errors *Errors
	// Activity is nil when the group could not be read, or the source
	// has no Activity func (a server without review data).
	Activity *Activity
}

// Recent reads src's Errors and Activity groups with the same funcs Build
// calls, and nothing else: no users or repos count, no ping sent, and it
// reads the same whether the ping is on or off. A group whose read fails
// is nil and its error comes back, joined with the other group's, so a
// caller shows the group it got and logs the rest. The error is nil when
// both groups were read or had no func.
//
// Cheap enough to run on each load of the overview: the Errors group is
// one sum over error_counts' last 24 hours, the Activity group three
// counts, one of them a scan of the reviews table. The counts lag by up
// to errcount.FlushEvery, the time a server holds its counts before it
// writes them.
func (src Source) Recent(ctx context.Context) (*Recent, error) {
	r := &Recent{}
	var errs []error
	if src.Errors != nil {
		e, err := src.Errors(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("errors: %w", err))
		} else {
			r.Errors = &e
		}
	}
	if src.Activity != nil {
		a, err := src.Activity(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("activity: %w", err))
		} else {
			r.Activity = &a
		}
	}
	return r, errors.Join(errs...)
}
