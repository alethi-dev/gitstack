// Package diffmap owns the read-time position-mapping algorithm: given an
// anchor (the storage position the comment was written against) and a view
// patchset, produce a DisplayPosition (where the comment renders today, or
// why it can't).
package diffmap

// DisplayStatus is the position-mapping outcome for a single comment.
type DisplayStatus string

const (
	StatusActive     DisplayStatus = "active"
	StatusOutdated   DisplayStatus = "outdated"
	StatusStale      DisplayStatus = "stale"
	StatusAnchorLost DisplayStatus = "anchor_lost"
)

// DisplayPosition is the comment's position in the view patchset. For
// anchor_lost / stale it carries no line numbers (Status alone is meaningful).
// Side is "old" for an old-side anchor, whose lines are then lines of the
// view's default diff base (the left side of the diff); it is absent for
// the new side, as on every display before sides existed.
type DisplayPosition struct {
	Status    DisplayStatus `json:"status"`
	File      string        `json:"file,omitempty"`
	StartLine int           `json:"start_line,omitempty"`
	EndLine   int           `json:"end_line,omitempty"`
	Side      string        `json:"side,omitempty"`
}
