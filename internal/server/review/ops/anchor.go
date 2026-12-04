package ops

import "fmt"

// AnchorKind enumerates the anchor kinds. AnchorChange (and Anchor.Patchset)
// are legacy kinds retained while the legacy handlers remain.
type AnchorKind string

const (
	AnchorLine   AnchorKind = "line"
	AnchorRange  AnchorKind = "range"
	AnchorFile   AnchorKind = "file"
	AnchorChange AnchorKind = "change"
	AnchorReview AnchorKind = "review"
)

// AnchorSide says which side of the diff a line or range anchor sits on.
// SideNew (or no side at all, every anchor written before sides existed)
// is a line of the review's change; SideOld is a line of the diff's base,
// which is how a comment lands on a removed line.
type AnchorSide string

const (
	SideNew AnchorSide = "new"
	SideOld AnchorSide = "old"
)

// Anchor is the storage position of a comment. CommitSHA is the new
// review-centric coordinate; Patchset is legacy. Validators require exactly
// one of them on line/range/file anchors during the cutover.
//
// The lines are lines of File in CommitSHA's tree on either side. A
// new-side anchor names a commit of the change (the patchset tip the
// reviewer saw); an old-side anchor names the base commit the diff was
// drawn against, so its lines are the left side of that diff.
type Anchor struct {
	Kind      AnchorKind `json:"kind"`
	CommitSHA string     `json:"commit_sha,omitempty"`
	Patchset  int        `json:"patchset,omitempty"`
	File      string     `json:"file,omitempty"`
	StartLine int        `json:"start_line,omitempty"`
	EndLine   int        `json:"end_line,omitempty"`
	Side      AnchorSide `json:"side,omitempty"`
}

// IsOld reports whether the anchor sits on the diff's old (base) side.
func (a Anchor) IsOld() bool {
	return a.Side == SideOld
}

func (a Anchor) Validate() error {
	if err := a.validateSide(); err != nil {
		return err
	}
	switch a.Kind {
	case AnchorLine:
		if !a.hasCoordinate() {
			return fmt.Errorf("line anchor: commit_sha or patchset required")
		}
		if a.File == "" {
			return fmt.Errorf("line anchor: file required")
		}
		if a.StartLine <= 0 || a.EndLine != a.StartLine {
			return fmt.Errorf("line anchor: start_line must equal end_line and be >0")
		}
	case AnchorRange:
		if !a.hasCoordinate() {
			return fmt.Errorf("range anchor: commit_sha or patchset required")
		}
		if a.File == "" {
			return fmt.Errorf("range anchor: file required")
		}
		if a.StartLine <= 0 || a.EndLine <= a.StartLine {
			return fmt.Errorf("range anchor: end_line must be > start_line")
		}
	case AnchorFile:
		if !a.hasCoordinate() {
			return fmt.Errorf("file anchor: commit_sha or patchset required")
		}
		if a.File == "" {
			return fmt.Errorf("file anchor: file required")
		}
	case AnchorChange, AnchorReview:
		// no bounds; review/change-level anchors have no file or coordinate.
	default:
		return fmt.Errorf("unknown anchor kind %q", a.Kind)
	}
	return nil
}

// validateSide checks the side: absent or "new" anywhere, "old" only on a
// line or range anchor that names its base commit (a legacy patchset
// number says nothing about which base the diff was drawn against).
func (a Anchor) validateSide() error {
	switch a.Side {
	case "", SideNew:
		return nil
	case SideOld:
		if a.Kind != AnchorLine && a.Kind != AnchorRange {
			return fmt.Errorf("%s anchor: side %q applies to line and range anchors only", a.Kind, a.Side)
		}
		if a.CommitSHA == "" {
			return fmt.Errorf("%s anchor: side %q requires commit_sha (the diff's base commit)", a.Kind, a.Side)
		}
		return nil
	default:
		return fmt.Errorf("%s anchor: unknown side %q (want \"new\" or \"old\")", a.Kind, a.Side)
	}
}

// hasCoordinate reports whether the anchor identifies a source state — either
// the new review-centric commit_sha or the legacy patchset integer.
func (a Anchor) hasCoordinate() bool {
	return a.CommitSHA != "" || a.Patchset != 0
}
