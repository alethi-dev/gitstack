package ops

import (
	"context"
	"errors"
	"fmt"
)

// ErrOpIDCollision signals that one of the proposed op IDs already exists on
// the user's ref (or appears twice in the proposed bundle).
var ErrOpIDCollision = errors.New("op_id collision")

// RecentOpIDLookup yields the recent op IDs on the user's ref. Tests pass a fake.
type RecentOpIDLookup interface {
	Recent(ctx context.Context) ([]string, error)
}

// CheckUnique returns ErrOpIDCollision (wrapped with detail) if any incoming
// op_id collides with itself or with a recent op on the user's ref.
func CheckUnique(ctx context.Context, incoming []string, lookup RecentOpIDLookup) error {
	seen := map[string]bool{}
	for _, id := range incoming {
		if seen[id] {
			return fmt.Errorf("%w: duplicate %s in bundle", ErrOpIDCollision, id)
		}
		seen[id] = true
	}
	recent, err := lookup.Recent(ctx)
	if err != nil {
		return err
	}
	for _, id := range recent {
		if seen[id] {
			return fmt.Errorf("%w: %s already exists on ref", ErrOpIDCollision, id)
		}
	}
	return nil
}
