package server

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/ui/components"
)

// computeFileList is the file list between baseSHA..tipSHA (git's
// numstat joined to its name-status by path, cached on the git side),
// with the per-file comment counts folded in (commentsByFile is derived
// from the aggregate's comment anchors). An empty baseSHA is resolved to
// merge-base(tipSHA, baseBranch) (bottom-of-stack sentinel).
func computeFileList(
	ctx context.Context,
	diffs gitserver.Diffs,
	repo gitserver.RepoID,
	baseSHA, tipSHA, baseBranch string,
	commentsByFile map[string]int,
) ([]components.FileListRow, error) {
	fl, err := diffs.FileList(ctx, repo, gitserver.DiffRange{Base: baseSHA, Tip: tipSHA, BaseBranch: baseBranch})
	if err != nil {
		return nil, err
	}
	rows := fileListRows(fl.Files)
	for i := range rows {
		rows[i].CommentCount = commentsByFile[rows[i].Path]
	}
	return rows, nil
}

// fileListRows is the file list's rows: line counts classified by status
// and the noise classification applied.
func fileListRows(files []gitserver.FileChange) []components.FileListRow {
	rows := []components.FileListRow{}
	for _, f := range files {
		stats := classifyLineStats(f.Status, f.Added, f.Removed)
		row := components.FileListRow{
			Path:          f.Path,
			OldPath:       f.OldPath,
			Status:        f.Status,
			AddedLines:    stats.added,
			ModifiedLines: stats.modified,
			RemovedLines:  stats.removed,
		}
		applyDiffRowMetadata(&row)
		rows = append(rows, row)
	}
	return rows
}
