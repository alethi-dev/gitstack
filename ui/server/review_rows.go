package server

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/components"
	"github.com/alethi-dev/gitstack/ui/views"
)

// This file owns the pure aggregate→view-model projections for the review
// page: stack-rail rows, patchset rows, the comment shortcut rail (flat links
// and per-review groups), and the identity/LGTM/re-review row builders. No
// HTTP handling lives here — handlers in review_handler.go call these to
// assemble views.ReviewPageData.

func buildReviewStackRows(ctx context.Context, reviews gitserver.ReviewReads, diffs gitserver.Diffs, repo gitserver.RepoID, agg *aggregate.Aggregate) ([]views.OpenReviewRow, views.UncoveredCommitSegment, error) {
	if agg.Manifest == nil {
		if agg.Status != store.StatusLanded {
			return nil, views.UncoveredCommitSegment{}, nil
		}
		rows, err := landedStackRows(ctx, reviews, diffs, repo, agg)
		return rows, views.UncoveredCommitSegment{}, err
	}
	recs, err := reviews.ListReviews(ctx, repo, store.Filter{
		Repo:   agg.Repo,
		Branch: agg.BranchName,
	})
	if err != nil {
		return nil, views.UncoveredCommitSegment{}, err
	}
	revs := reviewsOf(recs)
	byID := make(map[string]*store.Review, len(revs))
	for _, r := range revs {
		byID[r.ReviewID] = r
	}
	rows := make([]views.OpenReviewRow, 0, len(agg.Manifest.Reviews))
	baseSHA := ""
	for _, manifestRow := range agg.Manifest.Reviews {
		r, ok := byID[manifestRow.ReviewID]
		if !ok {
			baseSHA = manifestRow.TipSHA
			continue
		}
		row := openRowFrom(r)
		attachStackDiffSummary(ctx, diffs, repo, baseSHA, manifestRow.TipSHA, agg.BaseBranch, &row)
		rows = append(rows, row)
		baseSHA = manifestRow.TipSHA
	}
	for i := range rows {
		rows[i].StackSize = len(rows)
	}
	markApprovedStackRows(rows, agg.StackApproved, agg.StackLGTMs)
	markReadyStackRows(rows, agg.StackReady)
	// Prepend landed reviews on this branch that the manifest no longer lists:
	// once a review lands it merges into the base and gs drops it from the
	// manifest, so without this, navigating to a landed review shows only the
	// open stack and not the review you clicked. They sit above the open stack
	// (more-base) and render compact + distinct in the rail — reviewStackItem-
	// Class keys off Status == "landed". revs is ordered by ReviewID, so the
	// landed entries come out base-most first.
	inManifest := make(map[string]bool, len(agg.Manifest.Reviews))
	for _, manifestRow := range agg.Manifest.Reviews {
		inManifest[manifestRow.ReviewID] = true
	}
	var landed []views.OpenReviewRow
	for _, r := range revs {
		if r.Status == store.StatusLanded && !inManifest[r.ReviewID] {
			landed = append(landed, openRowFrom(r))
		}
	}
	if len(landed) > 0 {
		rows = append(landed, rows...)
	}
	uncovered, err := loadUncoveredCommitSegment(ctx, diffs, repo, agg.BranchName, agg.Manifest)
	if err != nil {
		return nil, views.UncoveredCommitSegment{}, err
	}
	return rows, uncovered, nil
}

// landedStackRows is the rail for a landed review whose branch has no
// manifest: cleaning up a fully landed stack deletes its branch and the
// manifest with it. The rows are the landed reviews of the same stack, base
// first, each sized by its latest patchset.
func landedStackRows(ctx context.Context, reviews gitserver.ReviewReads, diffs gitserver.Diffs, repo gitserver.RepoID, agg *aggregate.Aggregate) ([]views.OpenReviewRow, error) {
	recs, err := reviews.ListReviews(ctx, repo, store.Filter{
		Repo:   agg.Repo,
		Branch: agg.BranchName,
		Status: store.StatusLanded,
	})
	if err != nil {
		return nil, err
	}
	stack := store.LandedStack(reviewsOf(recs), agg.ReviewID)
	rows := make([]views.OpenReviewRow, 0, len(stack))
	for _, r := range stack {
		row := openRowFrom(r)
		if ps := latestPatchset(r); ps != nil {
			attachStackDiffSummary(ctx, diffs, repo, ps.BaseSHA, ps.TipSHA, agg.BaseBranch, &row)
		}
		row.StackSize = len(stack)
		rows = append(rows, row)
	}
	return rows, nil
}

func latestPatchset(r *store.Review) *store.Patchset {
	var out *store.Patchset
	for i := range r.Patchsets {
		if out == nil || r.Patchsets[i].Num > out.Num {
			out = &r.Patchsets[i]
		}
	}
	return out
}

// markApprovedStackRows flags each open stack row that meets the repo's
// approval policy (the aggregate's StackApproved, judged the same for every
// viewer) and holds at least one LGTM (StackLGTMs), for the rail's per-row
// LGTM marker. The policy alone is not enough: with no policy file it needs
// no LGTM, so every review meets it, and the marker would claim approvals
// nobody gave. A judged open row that does not meet the policy needs an
// LGTM, which the header's stack ribbon marks.
func markApprovedStackRows(rows []views.OpenReviewRow, approved map[string]bool, lgtms map[string]int) {
	for i := range rows {
		id := rows[i].ReviewID
		rows[i].Approved = rows[i].Status == store.StatusOpen && approved[id] && lgtms[id] > 0
		if ok, judged := approved[id]; judged {
			rows[i].NeedsLGTM = rows[i].Status == store.StatusOpen && !ok
		}
	}
}

// markReadyStackRows sets Ready on the open rows the aggregate says are at
// or below their stack's ready line (StackReady, nil when it did not read
// the line).
func markReadyStackRows(rows []views.OpenReviewRow, ready map[string]bool) {
	for i := range rows {
		rows[i].Ready = rows[i].Status == store.StatusOpen && ready[rows[i].ReviewID]
	}
}

// reviewStackReadyLine reports whether the rail can draw agg's stack's
// ready line: the aggregate read it (StackReady), for an open review.
func reviewStackReadyLine(agg *aggregate.Aggregate) bool {
	return agg.StackReady != nil && agg.Status == store.StatusOpen
}

// reviewApproved is whether the review page shows the review as LGTM'd:
// for an open review, the approval policy is met and at least one LGTM
// counts toward it (a policy that needs none approves an unreviewed
// review); for a closed one, it holds any active LGTM.
func reviewApproved(agg *aggregate.Aggregate) bool {
	if agg.Approval != nil {
		return agg.Approval.Approved && agg.Approval.LGTMs > 0
	}
	for _, l := range agg.LGTMs {
		if l.Status == "active" && !l.Withdrawn {
			return true
		}
	}
	return false
}

// reviewLandStackCount is how many open reviews a land of reviewID would take:
// it plus every open review below it in the stack. The Land button uses it
// for its label while the server reports the land blocked (land_review_count
// is only set when landing is allowed). Zero when the review is not an open
// row of the stack.
func reviewLandStackCount(rows []views.OpenReviewRow, reviewID string) int {
	n := 0
	for _, row := range rows {
		if row.Status != store.StatusOpen {
			continue
		}
		n++
		if row.ReviewID == reviewID {
			return n
		}
	}
	return 0
}

func reviewThreadCounts(comments []aggregate.Comment) (int, int) {
	threads, unresolved := 0, 0
	for _, c := range comments {
		if c.ParentID != "" {
			continue
		}
		threads++
		if !c.Thread.Resolved {
			unresolved++
		}
	}
	return threads, unresolved
}

func reviewPatchsetRows(patchsets []aggregate.Patchset, current int) []views.ReviewPatchsetRow {
	rows := make([]views.ReviewPatchsetRow, 0, len(patchsets))
	for _, ps := range patchsets {
		rows = append(rows, views.ReviewPatchsetRow{
			Num:            ps.Num,
			Kind:           ps.Kind,
			TipSHA:         ps.TipSHA,
			CommitCount:    len(ps.CommitSHAs),
			CreatedAt:      ps.CreatedAt,
			PushedByHandle: ps.PushedBy.Handle,
			IsCurrent:      ps.Num == current,
			Age:            relativeAgo(ps.CreatedAt),
		})
	}
	return rows
}

func reviewPatchsetNums(patchsets []aggregate.Patchset) []int {
	nums := make([]int, 0, len(patchsets))
	for _, ps := range patchsets {
		nums = append(nums, ps.Num)
	}
	return nums
}

func reviewCommentLinks(comments []aggregate.Comment, files []components.FileListRow) []views.ReviewCommentLink {
	visibleFiles := make(map[string]struct{}, len(files))
	for _, file := range files {
		visibleFiles[file.Path] = struct{}{}
	}
	rows := make([]views.ReviewCommentLink, 0, len(comments))
	for _, c := range comments {
		if c.ParentID != "" {
			continue
		}
		path := ""
		// Anchor every thread to its own comment so the rail link jumps to that
		// specific thread rather than a shared anchor (review-wide links used to
		// share #review-comments and inline links shared #file-<path>, so both
		// landed on the first thread / file top). The diff viewer renders each
		// thread root with data-root-id=<comment_id> and scrolls the matching
		// element to the top of the viewport (see view.tsx).
		href := "#comment-" + c.CommentID
		status := ""
		line, endLine := 0, 0
		old := false
		switch c.Anchor.Kind {
		case "review", "change":
			// Review-wide threads render in the diff viewer's review comments
			// section, so they remain available in the shortcut list.
		default:
			if c.Display == nil || string(c.Display.Status) != "active" || c.Display.File == "" {
				continue
			}
			if _, ok := visibleFiles[c.Display.File]; !ok {
				continue
			}
			status = string(c.Display.Status)
			path = c.Display.File
			line = c.Display.StartLine
			endLine = c.Display.EndLine
			old = c.Display.Side == string(ops.SideOld)
		}
		// Resolved threads dim like sibling rows in the grouped rail; an
		// outdated/stale display status keeps precedence over "resolved".
		if c.Thread.Resolved && (status == "" || status == "active") {
			status = "resolved"
		}
		label := commentWhereLabel(path, line, endLine)
		if old {
			label += oldSideLabel
		}
		snippet := commentSnippet(c.Body)
		if c.Hidden {
			// Even a maintainer, who is served the body, sees the rail
			// say it is hidden.
			snippet = "Hidden"
		}
		rows = append(rows, views.ReviewCommentLink{
			Label:   label,
			Path:    path,
			Line:    line,
			Author:  commentAuthorLabel(c.Author),
			Snippet: snippet,
			Href:    href,
			Status:  status,
		})
	}
	return rows
}

// sortCommentLinks orders the rail's thread links the way the diff shows
// them: review-wide threads first, then by file in the diff's file order, then
// by line. The diff viewer's open-thread jump walks threads in this same
// order (ui/widgets/diff-viewer/threadNav.tsx openThreadOrder). Stable, so
// threads on the same line keep their aggregate order.
func sortCommentLinks(links []views.ReviewCommentLink, files []components.FileListRow) {
	fileIndex := make(map[string]int, len(files))
	for i, f := range files {
		fileIndex[f.Path] = i
	}
	rank := func(l views.ReviewCommentLink) (int, int) {
		if l.Path == "" {
			return -1, 0
		}
		i, ok := fileIndex[l.Path]
		if !ok {
			i = len(files)
		}
		return i, l.Line
	}
	sort.SliceStable(links, func(a, b int) bool {
		fa, la := rank(links[a])
		fb, lb := rank(links[b])
		if fa != fb {
			return fa < fb
		}
		return la < lb
	})
}

// reviewCommentGroups arranges the comment rail by review, in stack-nav
// order, when the stack carries discussion beyond the current review. The
// current review keeps its in-page #comment- anchors; sibling threads link
// to their own review page — the fragment survives the latest-patchset
// redirect and the diff viewer scrolls to the thread on load. Returns nil
// when no sibling has threads, keeping the flat single-review rail.
func reviewCommentGroups(ns, name string, agg *aggregate.Aggregate, stackRows []views.OpenReviewRow, currentLinks []views.ReviewCommentLink) []views.ReviewCommentGroup {
	if len(agg.StackThreads) == 0 {
		return nil
	}
	bySibling := map[string][]views.ReviewCommentLink{}
	titles := map[string]string{}
	var siblingOrder []string
	for _, st := range agg.StackThreads {
		if _, ok := bySibling[st.ReviewID]; !ok {
			siblingOrder = append(siblingOrder, st.ReviewID)
			titles[st.ReviewID] = st.ReviewTitle
		}
		bySibling[st.ReviewID] = append(bySibling[st.ReviewID], stackThreadLink(ns, name, st))
	}

	groups := make([]views.ReviewCommentGroup, 0, len(bySibling)+1)
	seen := map[string]bool{}
	appendGroup := func(reviewID, title string, isCurrent bool, links []views.ReviewCommentLink) {
		seen[reviewID] = true
		if len(links) == 0 {
			return
		}
		g := views.ReviewCommentGroup{ReviewID: reviewID, Title: title, IsCurrent: isCurrent, Links: links}
		if !isCurrent {
			g.Href = reviewPageHref(ns, name, reviewID)
		}
		groups = append(groups, g)
	}
	for _, row := range stackRows {
		if row.ReviewID == agg.ReviewID {
			appendGroup(agg.ReviewID, agg.Title, true, currentLinks)
			continue
		}
		appendGroup(row.ReviewID, row.Title, false, bySibling[row.ReviewID])
	}
	// Reviews the stack nav doesn't list (missing manifest rows) still get
	// their discussion surfaced, after the ordered stack.
	if !seen[agg.ReviewID] {
		appendGroup(agg.ReviewID, agg.Title, true, currentLinks)
	}
	for _, reviewID := range siblingOrder {
		if !seen[reviewID] {
			appendGroup(reviewID, titles[reviewID], false, bySibling[reviewID])
		}
	}
	return groups
}

func reviewPageHref(ns, name, reviewID string) string {
	return "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/reviews/" + url.PathEscape(reviewID)
}

// stackThreadLink renders a sibling review's thread root as a rail link.
// The rail shows these as one compact line each ("R1 · a.go:7" + state), so
// no snippet is carried; resolved threads get a "resolved" status.
func stackThreadLink(ns, name string, st aggregate.StackThread) views.ReviewCommentLink {
	status := ""
	if st.Resolved {
		status = "resolved"
	}
	label := commentWhereLabel(st.Anchor.File, st.Anchor.StartLine, st.Anchor.EndLine)
	if st.Anchor.IsOld() {
		label += oldSideLabel
	}
	return views.ReviewCommentLink{
		Label:    label,
		Path:     st.Anchor.File,
		Author:   commentAuthorLabel(st.Author),
		Href:     reviewPageHref(ns, name, st.ReviewID) + "#comment-" + st.CommentID,
		Status:   status,
		ReviewID: st.ReviewID,
	}
}

// oldSideLabel follows the location of a thread on the diff's old side (a
// removed line), whose line number counts lines of the base.
const oldSideLabel = " (old)"

// commentWhereLabel is a thread's short location for the rail: the file's
// basename and line ("repo.templ:142") or line range ("repo.templ:142-150"),
// just the basename when there is no line, or "Review" for review-wide
// threads.
func commentWhereLabel(path string, line, endLine int) string {
	if path == "" {
		return "Review"
	}
	base := path
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		base = path[i+1:]
	}
	if line > 0 && endLine > line {
		return fmt.Sprintf("%s:%d-%d", base, line, endLine)
	}
	if line > 0 {
		return fmt.Sprintf("%s:%d", base, line)
	}
	return base
}

func commentAuthorLabel(id aggregate.Identity) string {
	if id.Handle != "" {
		return id.Handle
	}
	return id.Name
}

// commentSnippetMaxRunes caps the rail snippet; the rail truncates visually
// with a CSS ellipsis, so this only bounds the HTML size.
const commentSnippetMaxRunes = 160

var (
	snippetLinkRe   = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	snippetPrefixRe = regexp.MustCompile(`^(?:#{1,6}\s+|>\s*|[-*+]\s+|\d+[.)]\s+|\[[ xX]\]\s+)+`)
	snippetMarkRe   = regexp.MustCompile("[`*_~]+")
)

// commentSnippet reduces a comment's markdown body to its first non-empty
// line as plain text for the rail: link text kept, list/quote/heading
// markers and emphasis marks dropped, fenced code skipped.
func commentSnippet(body string) string {
	inFence := false
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence || line == "" {
			continue
		}
		line = snippetLinkRe.ReplaceAllString(line, "$1")
		line = snippetPrefixRe.ReplaceAllString(line, "")
		line = strings.TrimSpace(snippetMarkRe.ReplaceAllString(line, ""))
		if line == "" {
			continue
		}
		if r := []rune(line); len(r) > commentSnippetMaxRunes {
			line = string(r[:commentSnippetMaxRunes]) + "..."
		}
		return line
	}
	return ""
}

func reviewBaseRows(in []ReviewDiffBase) []views.ReviewBaseOption {
	rows := make([]views.ReviewBaseOption, 0, len(in))
	for _, row := range in {
		rows = append(rows, views.ReviewBaseOption{
			Key:        row.Key,
			Label:      row.Label,
			Detail:     row.Detail,
			IsSelected: row.IsSelected,
			IsDefault:  row.IsDefault,
		})
	}
	return rows
}

func reviewIdentityRows(in []aggregate.Identity) []views.ReviewIdentityRow {
	rows := make([]views.ReviewIdentityRow, 0, len(in))
	for _, p := range in {
		rows = append(rows, reviewIdentityRow(p))
	}
	return rows
}

func reviewIdentityRow(in aggregate.Identity) views.ReviewIdentityRow {
	return views.ReviewIdentityRow{
		Handle:    in.Handle,
		Name:      in.Name,
		ULID:      in.ULID,
		AvatarURL: in.AvatarURL,
	}
}

func reviewLGTMRows(in []aggregate.LGTM) []views.ReviewLGTMRow {
	rows := make([]views.ReviewLGTMRow, 0, len(in))
	for _, l := range in {
		if l.Withdrawn || l.Status != "active" {
			continue
		}
		rows = append(rows, views.ReviewLGTMRow{
			Reviewer:          reviewIdentityRow(l.Reviewer),
			GrantedAtPatchset: l.GrantedAtPatchset,
			CreatedAt:         l.LatestCreatedAt,
		})
	}
	return rows
}

func reviewReReviewRows(in []aggregate.ReReview) []views.ReviewReReviewRow {
	rows := make([]views.ReviewReReviewRow, 0, len(in))
	for _, rr := range in {
		rows = append(rows, views.ReviewReReviewRow{
			Addressee: reviewIdentityRow(rr.Addressee),
			Author:    reviewIdentityRow(rr.Author),
			Message:   rr.Message,
			CreatedAt: rr.CreatedAt,
		})
	}
	return rows
}

// relativeAgo renders an RFC3339 timestamp as a short relative label for the
// review header and patchset list ("5m ago", "2d ago", "just now", or a date
// past 30 days). Unparseable or empty input yields "".
func relativeAgo(rfc3339 string) string {
	t, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		return ""
	}
	label := relativeTimeShort(t)
	if label == "just now" || time.Since(t) >= 30*24*time.Hour {
		return label
	}
	return label + " ago"
}
