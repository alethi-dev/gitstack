package views

import (
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
)

// Widget props are serialized via templ.JSONScript and parsed by the
// matching Props type in each widget's index.ts. JSON field names are the
// wire contract (camelCase, unlike the snake_case aggregate shapes) and
// are pinned by contract_wire_test.go.

type ActionPanelProps struct {
	ReviewID                   string                 `json:"reviewId"`
	Repo                       string                 `json:"repo"`
	Patchset                   int                    `json:"patchset"`
	Capabilities               aggregate.Capabilities `json:"capabilities"`
	ReReviewEligibleAddressees []aggregate.Identity   `json:"reReviewEligibleAddressees"`
	InitialAggregate           *aggregate.Aggregate   `json:"initialAggregate"`
	InitialAggregateEtag       string                 `json:"initialAggregateEtag"`
	// AutomergeEnabled is the current stack-level automerge flag value, read
	// fresh per page render from the database (not from the git-ETag aggregate cache).
	AutomergeEnabled bool `json:"automergeEnabled"`
	// MergeMethods are the repo-allowed GitHub merge methods (squash first),
	// populated only for PR-synced reviews. Drives the "Merge PR" strategy
	// selector; empty for native reviews (which use the Land flow instead).
	MergeMethods []string `json:"mergeMethods,omitempty"`
	// ViewerIsAuthor is true when the signed-in viewer wrote the review: the
	// author's next action is Land, a reviewer's is LGTM.
	ViewerIsAuthor bool `json:"viewerIsAuthor"`
	// ViewerULID is the signed-in viewer ("" when signed out), so the status
	// popover can mark their own row and offer to withdraw their LGTM.
	ViewerULID string `json:"viewerUlid"`
	// CanEditReviewers is set when the viewer may change the reviewers
	// (ReviewPageData.ReviewersEdit): the status popover's reviewers row
	// then offers Edit, which opens the meta row's picker.
	CanEditReviewers bool `json:"canEditReviewers,omitempty"`
	// LandStackCount is how many reviews a land from here takes (this one
	// plus every open review below it), for the Land label while the land
	// is blocked and land_review_count is unset.
	LandStackCount int `json:"landStackCount"`
	// ViewerPRReview is the viewer's standing GitHub review of a PR-synced
	// review's pull request: "approved" (of its current head) or
	// "changes_requested", "" when they have none. Read per page render from
	// the inbound projection, like AutomergeEnabled, not from the
	// git-ETag-cached aggregate.
	ViewerPRReview string `json:"viewerPrReview,omitempty"`
}

// ReviewSignalsProps seeds the review-signals island, which keeps the review
// page's server HTML in step with the live review over SSE: the
// main pane's LGTM, landed and abandoned classes and the header, Stack and
// Comments rail refreshes. The island revalidates the shared aggregate cache
// on review/branch events.
type ReviewSignalsProps struct {
	ReviewID string `json:"reviewId"`
	Repo     string `json:"repo"`
	Patchset int    `json:"patchset"`
	Branch   string `json:"branch"`
	// InitialApproved is the page's approval-policy verdict (ReviewPageData.
	// Approved) until the island has a live aggregate snapshot.
	InitialApproved bool `json:"initialApproved"`
}

type LivePatchsetsProps struct {
	ReviewID          string `json:"reviewId"`
	Repo              string `json:"repo"`
	CurrentPatchset   int    `json:"currentPatchset"`
	Base              string `json:"base"`
	ExistingPatchsets []int  `json:"existingPatchsets"`
}

// DiffViewerFile is the per-file entry the DiffViewer widget consumes in its
// bootstrap props. Snake_case mirrors ui/widgets/diff-viewer/view.ts's
// DiffViewerFile; status is the full word (the file-list rows carry the
// single-letter git code). The file projection logic lives in
// ui/server/diff_viewer_props.go.
type DiffViewerFile struct {
	Path                 string  `json:"path"`
	OldPath              *string `json:"old_path"`
	Status               string  `json:"status"`
	Binary               bool    `json:"binary"`
	AddedLines           int     `json:"added_lines"`
	ModifiedLines        int     `json:"modified_lines"`
	RemovedLines         int     `json:"removed_lines"`
	CommentCount         int     `json:"comment_count"`
	DiscountedForSummary bool    `json:"discounted_for_summary"`
	AutoCollapse         bool    `json:"auto_collapse"`
	AutoCollapseReason   string  `json:"auto_collapse_reason"`
}

// DiffViewerProps covers both the review-patchset and uncovered-commit uses.
// Optional fields (CommentsDisabled, DiffUrl, Capabilities) are omitted when
// zero so the wire shape stays minimal for the common review case.
type DiffViewerProps struct {
	ReviewID    string `json:"reviewId"`
	PatchsetNum int    `json:"patchsetNum"`
	Repo        string `json:"repo"`
	// Branch is the review's branch. The viewer refreshes the review
	// aggregate on its events too, so it reads the same store resource as
	// the action panel and the signals chip.
	Branch string `json:"branch,omitempty"`
	TipSha string `json:"tipSha,omitempty"`
	Base   string `json:"base,omitempty"`
	// OldSideBase is the commit the diff is drawn against when the page
	// shows the patchset's default base, the base old-side comments are
	// placed on (gitserver/local defaultBaseTree). The viewer places
	// old-side threads on removed lines, and opens comments there, only
	// when it is set: against any other base those line numbers count
	// lines of a different file version.
	OldSideBase string `json:"oldSideBase,omitempty"`
	// BaseSha is the commit (or tree) the selected base resolved to, and
	// DiffVersion the server's diff render version
	// (uiserver.DiffRenderVersion). With TipSha they pin each per-file diff
	// URL to its content, which the browser then caches for good.
	BaseSha     string              `json:"baseSha,omitempty"`
	DiffVersion string              `json:"diffVersion,omitempty"`
	Files       []DiffViewerFile    `json:"files"`
	Comments    []aggregate.Comment `json:"comments"`
	// ExternalComments are read-only comments injected by the SSR page that
	// must survive the diff-viewer's SSE refetch of `comments` (which only
	// returns native review comments). PR-synced reviews use this to place
	// mirrored GitHub comments inline + in the review-comments section.
	ExternalComments []aggregate.Comment     `json:"externalComments,omitempty"`
	Capabilities     *aggregate.Capabilities `json:"capabilities,omitempty"`
	CommentsDisabled bool                    `json:"commentsDisabled,omitempty"`
	DiffUrl          string                  `json:"diffUrl,omitempty"`
}
