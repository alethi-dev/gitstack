package diffmap

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/server/review/ops"
)

type Anchor = ops.Anchor
type AnchorKind = ops.AnchorKind

const (
	AnchorLine   = ops.AnchorLine
	AnchorRange  = ops.AnchorRange
	AnchorFile   = ops.AnchorFile
	AnchorChange = ops.AnchorChange
)

// GitOps is the minimal git-bare-repo surface Map needs. All three operations
// are pure reads.
type GitOps interface {
	// NameStatus is `git diff -M --name-status -z oldTree newTree`.
	NameStatus(ctx context.Context, oldTree, newTree string) ([]byte, error)
	LsTreeFile(ctx context.Context, tree, path string) (bool, error)
	DiffFile(ctx context.Context, oldTree, newTree, oldPath, newPath string) ([]byte, error)
}

// AnchorLost returns the sentinel DisplayPosition for "anchor's source patchset
// ref is missing." Caller (the projection in reviewread) constructs this when
// it can't resolve the anchor's tree SHA.
func AnchorLost() DisplayPosition {
	return DisplayPosition{Status: StatusAnchorLost}
}

// Map computes the DisplayPosition for an anchor when the change is viewed at
// the patchset whose tree is viewTree. anchorTree is the anchor's source
// patchset tree.
func Map(ctx context.Context, a Anchor, anchorTree, viewTree string, g GitOps) (DisplayPosition, error) {
	if a.Kind == AnchorChange {
		return DisplayPosition{Status: StatusActive}, nil
	}

	rawRenames, err := g.NameStatus(ctx, anchorTree, viewTree)
	if err != nil {
		return DisplayPosition{}, err
	}
	renames, err := ParseRenames(rawRenames)
	if err != nil {
		return DisplayPosition{}, err
	}
	newPath := a.File
	if v, ok := renames[a.File]; ok {
		newPath = v
	}

	exists, err := g.LsTreeFile(ctx, viewTree, newPath)
	if err != nil {
		return DisplayPosition{}, err
	}
	if !exists {
		return DisplayPosition{Status: StatusStale}, nil
	}
	if a.Kind == AnchorFile {
		return DisplayPosition{Status: StatusActive, File: newPath}, nil
	}

	rawDiff, err := g.DiffFile(ctx, anchorTree, viewTree, a.File, newPath)
	if err != nil {
		return DisplayPosition{}, err
	}
	hunks, err := ParseHunks(rawDiff)
	if err != nil {
		return DisplayPosition{}, err
	}
	pos := MapLineRange(hunks, a.StartLine, a.EndLine)
	pos.File = newPath
	if pos.Status == StatusStale {
		pos.File = ""
		pos.StartLine = 0
		pos.EndLine = 0
	}
	return pos, nil
}
