package components

// BreadcrumbSegment is one hop in a path breadcrumb. Href is empty for the
// final (current) segment, which renders as plain text.
type BreadcrumbSegment struct {
	Label string
	Href  string
}

// FileListRow is one row in the review viewer's file list. The DiffViewer
// (Plan 5) lazy-fetches hunks per row; Plan 4 renders only the summary.
// It lives in components (not server) so filelist.templ can reference it
// without inverting the server → views → components import direction.
type FileListRow struct {
	Path                 string
	OldPath              string // "" when not a rename
	Status               string // "A" | "M" | "D" | "R" | "C" | "T"
	AddedLines           int
	ModifiedLines        int
	RemovedLines         int
	CommentCount         int
	DiscountedForSummary bool
	AutoCollapse         bool
	AutoCollapseReason   string
}
