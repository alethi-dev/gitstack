package store

import "context"

// AllocateReviewID hands out the repo's next review number (the n of R<n>)
// through h, as a unit of work of its own.
func AllocateReviewID(ctx context.Context, h *Handle) (int, error) {
	var n int
	err := Apply(ctx, h, func(w Writer) error {
		var err error
		n, err = w.AllocateReviewID(ctx)
		return err
	})
	return n, err
}

// AllocatePushID hands out the repo's next push number (the n of P<n>)
// through h, as a unit of work of its own.
func AllocatePushID(ctx context.Context, h *Handle) (int, error) {
	var n int
	err := Apply(ctx, h, func(w Writer) error {
		var err error
		n, err = w.AllocatePushID(ctx)
		return err
	})
	return n, err
}
