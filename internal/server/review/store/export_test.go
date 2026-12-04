package store

// Internals the external tests (package store_test) reach.

// MarshalReview is marshalReview.
var MarshalReview = marshalReview

// Owner is the handle a borrowed view (Lend) reads through; nil for a
// handle of its own.
func (h *Handle) Owner() *Handle { return h.owner }

// DeleteRecords is deleteRecords, the prune's guarded record delete.
var DeleteRecords = deleteRecords
