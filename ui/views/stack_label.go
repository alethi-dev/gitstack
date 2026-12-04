package views

import (
	"context"
	"strings"
	"sync"

	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

type laneOwnersKey struct{}

// laneOwners names lane owners for one request, each looked up once.
type laneOwners struct {
	handleOf func(ulid string) string
	mu       sync.Mutex
	handles  map[string]string
}

func (o *laneOwners) handle(ulid string) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	h, ok := o.handles[ulid]
	if !ok {
		h = o.handleOf(ulid)
		o.handles[ulid] = h
	}
	return h
}

// WithLaneOwners gives the request's views a way to name a lane owner by
// handle (StackLabel). The UI server's routes all carry it.
func WithLaneOwners(ctx context.Context, handleOf func(ulid string) string) context.Context {
	return context.WithValue(ctx, laneOwnersKey{}, &laneOwners{handleOf: handleOf, handles: map[string]string{}})
}

// StackLabel is how a stack key reads on a page: an owner branch as its
// name, a contributor's lane ("@<ulid>/<branch>" in review data) as
// "@handle/branch", by the request's WithLaneOwners. A lane whose owner
// is gone, or a request without it, reads by the ULID.
func StackLabel(ctx context.Context, key string) string {
	o, _ := ctx.Value(laneOwnersKey{}).(*laneOwners)
	if o == nil {
		return StackLabelOf(key, nil)
	}
	return StackLabelOf(key, o.handle)
}

// StackLabelOf is StackLabel naming lane owners by handleOf (nil names them
// by ULID).
func StackLabelOf(key string, handleOf func(ulid string) string) string {
	s, err := refs.ParseStackKey(key)
	if err != nil || !s.IsLane() {
		return key
	}
	owner := s.Lane
	if handleOf != nil {
		if h := handleOf(s.Lane); h != "" {
			owner = h
		}
	}
	return "@" + owner + "/" + s.Branch
}

// IsLane reports whether a stack key names a contributor's lane, whose
// stacks have no branch page and no place in the branch switcher.
func IsLane(key string) bool { return refs.IsLaneKey(key) }

// LaneOwner is the "@handle" half of a lane's StackLabel; "" for an owner
// branch.
func LaneOwner(ctx context.Context, key string) string {
	if !IsLane(key) {
		return ""
	}
	owner, _, _ := strings.Cut(StackLabel(ctx, key), "/")
	return owner
}
