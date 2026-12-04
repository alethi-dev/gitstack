package server

import (
	"github.com/alethi-dev/gitstack/ui/components"
	"github.com/alethi-dev/gitstack/ui/views"
)

// diffViewerFiles projects the server-rendered file list into the widget's
// file props. Binary is left false here — the per-file diff endpoint is the
// authoritative source and the widget renders its binary stub from that.
func diffViewerFiles(rows []components.FileListRow) []views.DiffViewerFile {
	out := make([]views.DiffViewerFile, 0, len(rows))
	for _, r := range rows {
		var oldPath *string
		if r.OldPath != "" {
			v := r.OldPath
			oldPath = &v
		}
		out = append(out, views.DiffViewerFile{
			Path:                 r.Path,
			OldPath:              oldPath,
			Status:               diffStatusWord(r.Status),
			AddedLines:           r.AddedLines,
			ModifiedLines:        r.ModifiedLines,
			RemovedLines:         r.RemovedLines,
			CommentCount:         r.CommentCount,
			DiscountedForSummary: r.DiscountedForSummary,
			AutoCollapse:         r.AutoCollapse,
			AutoCollapseReason:   r.AutoCollapseReason,
		})
	}
	return out
}

func diffStatusWord(code string) string {
	switch code {
	case "A":
		return "added"
	case "D":
		return "deleted"
	case "R":
		return "renamed"
	case "C":
		return "added" // copy renders like an addition
	default:
		return "modified" // M, T, and anything unexpected
	}
}
