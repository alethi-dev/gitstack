package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/ui/prefetch"
	"github.com/alethi-dev/gitstack/ui/views"
)

// This file owns review page loading: the redirect + view handlers, access
// gating, and load-error mapping. The aggregate→view-model projections live
// in review_rows.go; the PR-synced comment projection in review_pr_comments.go.

// reviews is the git side's review reads: Options.Reviews, or the
// in-process reads over RepoRoot for a Server built without newServer.
func (s *Server) reviews() gitserver.ReviewReads {
	if s.opts.Reviews != nil {
		return s.opts.Reviews
	}
	return local.New(s.opts.RepoRoot)
}

// reviewDeps builds the reviewapi injection bundle from the server's
// stores. reviewapi is a stateless free-function package; Deps carries
// the bare-repo root + the read-only stores it needs.
func (s *Server) reviewDeps() aggregate.Deps {
	deps := aggregate.Deps{
		Repos:   s.opts.Repos,
		Users:   s.opts.Users,
		Reviews: s.reviews(),
	}
	if s.opts.OrgMembers != nil {
		deps.OrgMembershipsFor = s.opts.OrgMembers.MembershipsFor
		deps.OrgMembersOf = s.opts.OrgMembers.ListByOrgChecked
	}
	return deps
}

// handleReviewLatest renders /:ns/:name/reviews/:reviewId, the review at its
// latest patchset. The URL names no patchset, so a reload after a push shows
// the new one; /:reviewId/:patchset pins a patchset instead.
func (s *Server) handleReviewLatest(w http.ResponseWriter, r *http.Request) {
	s.renderReviewView(w, r, 0)
}

// latestPatchsetNum is the highest patchset number in agg, or 0 when the
// review has none yet.
func latestPatchsetNum(agg *aggregate.Aggregate) int {
	latest := 0
	for _, ps := range agg.Patchsets {
		if ps.Num > latest {
			latest = ps.Num
		}
	}
	return latest
}

// redirectToCanonicalReviewID 302s a review URL whose id is a bare number or
// lowercase ("3", "r3") to the canonical R<n> form, matching the CLI's
// case-insensitive r<n>. suffix is the path after the id segment; the query
// string is kept. Reports whether it redirected. Any other malformed id falls
// through to the load, which classifies it as an unknown review (404).
func redirectToCanonicalReviewID(w http.ResponseWriter, r *http.Request, ns, name, reviewID, suffix string) bool {
	if reviewid.Valid(reviewID) {
		return false
	}
	candidate := reviewID
	if _, err := strconv.ParseUint(reviewID, 10, 64); err == nil {
		candidate = "R" + reviewID
	}
	canonical, err := reviewid.ParseID(candidate)
	if err != nil {
		return false
	}
	target := "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/reviews/" + canonical + suffix
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusFound)
	return true
}

// automergeEnabled reads the stack-level automerge flag for the branch, swallowing
// errors (and a nil store) to false so a flag-store hiccup never blocks the
// review page — the checkbox simply renders off.
func (s *Server) automergeEnabled(ctx context.Context, ns, name, branch string) bool {
	if s.opts.Automerge == nil || branch == "" {
		return false
	}
	on, err := s.opts.Automerge.Enabled(ctx, ns, name, branch)
	return err == nil && on
}

// handleReviewView renders /:ns/:name/reviews/:reviewId/:patchset — the
// review viewer shell with the file list and the ActionPanel widget mount,
// pinned to one patchset.
func (s *Server) handleReviewView(w http.ResponseWriter, r *http.Request) {
	patchset, err := strconv.Atoi(chi.URLParam(r, "patchset"))
	if err != nil || patchset <= 0 {
		http.Error(w, "invalid patchset", http.StatusBadRequest)
		return
	}
	s.renderReviewView(w, r, patchset)
}

// renderReviewView renders the review page at the pinned patchset, or at the
// latest one when pinned is 0.
func (s *Server) renderReviewView(w http.ResponseWriter, r *http.Request, pinned int) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	reviewID := chi.URLParam(r, "reviewId")
	patchset := pinned

	user, csrf, ok := s.requireReadableRepo(w, r, ns, name)
	if !ok {
		return
	}
	suffix, viewPatchset := "", ""
	if pinned > 0 {
		suffix = "/" + strconv.Itoa(pinned)
		viewPatchset = strconv.Itoa(pinned)
	}
	if redirectToCanonicalReviewID(w, r, ns, name, reviewID, suffix) {
		return
	}

	started := time.Now()
	outcome := "ok"
	phase := ""
	selectedBaseKey := ""
	fileCount := 0
	commentCount := 0
	patchsetCount := 0
	var aggregateMS, baseMS, stackMS, fileListMS, renderMS int64
	defer func() {
		log.InfoContext(r.Context(), "ui review view timing",
			"ns", ns,
			"name", name,
			"review", reviewID,
			"patchset", patchset,
			"requested_base", r.URL.Query().Get("base"),
			"selected_base", selectedBaseKey,
			"outcome", outcome,
			"phase", phase,
			"files", fileCount,
			"comments", commentCount,
			"patchsets", patchsetCount,
			"aggregate_ms", aggregateMS,
			"base_ms", baseMS,
			"stack_ms", stackMS,
			"file_list_ms", fileListMS,
			"render_ms", renderMS,
			"total_ms", time.Since(started).Milliseconds(),
		)
		// A prefetch is counted, tagged, because the click it answers
		// from the browser's cache never reaches the server. The hovers
		// that never became clicks are the views carrying prefetch: true.
		if outcome == "ok" && user != nil {
			s.opts.Analytics.Capture(user.ULID, "review_viewed", map[string]any{
				"repo":     ns + "/" + name,
				"review":   reviewID,
				"patchset": patchset,
				"prefetch": prefetch.Requested(r),
			})
		}
	}()

	aggregateStart := time.Now()
	agg, reviewETag, _, err := s.loadReviewAggregate(
		r.Context(), ns, name, reviewID, viewPatchset, reviewCallerULID(user),
	)
	aggregateMS = time.Since(aggregateStart).Milliseconds()
	if err != nil {
		if isRequestCanceled(err) {
			outcome = "canceled"
			phase = "aggregate"
			writeClientClosed(w)
			return
		}
		if errors.Is(err, aggregate.ErrUnknownPatchset) {
			phase = "pending_check"
			pendingStart := time.Now()
			pending, _, pendingErr := aggregate.GetReview(
				r.Context(), s.reviewDeps(), ns, name, reviewID, "", "all", reviewCallerULID(user),
			)
			aggregateMS += time.Since(pendingStart).Milliseconds()
			if pendingErr == nil && len(pending.Patchsets) == 0 {
				outcome = "pending_no_patchsets"
				s.renderReviewPendingPush(w, r, ns, name, pending, csrf)
				return
			}
		}
		outcome = "error"
		phase = "aggregate"
		s.writeReviewLoadError(w, r, ns, name, reviewID, err)
		return
	}
	commentCount = len(agg.Comments)
	patchsetCount = len(agg.Patchsets)
	latest := latestPatchsetNum(agg)
	if pinned == 0 {
		if latest == 0 {
			outcome = "pending_no_patchsets"
			s.renderReviewPendingPush(w, r, ns, name, agg, csrf)
			return
		}
		patchset = latest
	}

	ps := findPatchset(agg, patchset)
	if ps == nil {
		outcome = "error"
		phase = "patchset_lookup"
		s.renderNotFound(w, r)
		return
	}

	if err := gsrepo.Validate(ns, name); err != nil {
		s.serverError(w, r, "invalid repo path", err)
		return
	}
	repo := s.repoID(r.Context(), ns, name)
	var diffRefs aggregate.PatchsetRef
	var selectedBase ReviewDiffBase
	var baseOptions []ReviewDiffBase
	var stackRows []views.OpenReviewRow
	var uncovered views.UncoveredCommitSegment
	var baseErr, stackErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		baseStart := time.Now()
		diffRefs, selectedBase, baseOptions, baseErr = ResolveReviewDiffTargetFromAggregate(
			r.Context(), s.diffs(), repo, agg, patchset, r.URL.Query().Get("base"),
		)
		baseMS = time.Since(baseStart).Milliseconds()
	}()
	go func() {
		defer wg.Done()
		stackStart := time.Now()
		stackRows, uncovered, stackErr = buildReviewStackRows(r.Context(), s.reviews(), s.diffs(), repo, agg)
		stackMS = time.Since(stackStart).Milliseconds()
	}()
	wg.Wait()
	if baseErr != nil {
		outcome = "error"
		phase = "base"
		switch {
		case isRequestCanceled(baseErr):
			outcome = "canceled"
			writeClientClosed(w)
		case errors.Is(baseErr, aggregate.ErrUnknownReview), errors.Is(baseErr, aggregate.ErrUnknownPatchset):
			s.renderNotFound(w, r)
		case errors.Is(baseErr, ErrUnknownReviewDiffBase):
			http.Error(w, "unknown review base", http.StatusBadRequest)
		default:
			s.serverError(w, r, "ui review base", baseErr, "ns", ns, "name", name, "review", reviewID)
		}
		return
	}
	selectedBaseKey = selectedBase.Key
	fileListStart := time.Now()
	rows, err := computeFileList(r.Context(), s.diffs(), repo, diffRefs.BaseSHA, diffRefs.TipSHA, diffRefs.BaseBranch, reviewCommentsByFile(agg.Comments))
	fileListMS = time.Since(fileListStart).Milliseconds()
	if err != nil {
		outcome = "error"
		phase = "file_list"
		if isRequestCanceled(err) {
			outcome = "canceled"
			writeClientClosed(w)
			return
		}
		s.serverError(w, r, "ui review file list", err, "ns", ns, "name", name, "review", reviewID)
		return
	}
	fileCount = len(rows)
	if stackErr != nil {
		outcome = "error"
		phase = "stack"
		if isRequestCanceled(stackErr) {
			outcome = "canceled"
			writeClientClosed(w)
			return
		}
		s.serverError(w, r, "ui review stack", stackErr, "ns", ns, "name", name, "review", reviewID)
		return
	}
	// The stack description's headline names the rail's Overview row:
	// auxiliary, so a load failure degrades to "not shown" instead of a 500.
	var stackDesc stackDescriptionView
	if agg.BranchName != "" {
		var descErr error
		if stackDesc, descErr = loadStackDescriptionView(r.Context(), s.reviews(), repo, agg.BranchName); descErr != nil {
			log.WarnContext(r.Context(), "ui review stack description", "ns", ns, "name", name, "review", reviewID, "err", descErr)
		}
	}

	// The review's description, from its commits' bodies: context under the
	// title, so a failed read degrades to "not shown" as above.
	descriptionHTML, descriptionClamp, descErr := reviewDescription(r.Context(), s.history(), repo, agg.ReviewID, ps.Num, ps.CommitSHAs)
	if descErr != nil && !isRequestCanceled(descErr) {
		log.WarnContext(r.Context(), "ui review description", "ns", ns, "name", name, "review", reviewID, "err", descErr)
	}

	data := views.ReviewPageData{
		DemoMode:          demoseed.IsDemo(ns, name),
		Title:             agg.Title,
		Repo:              ns + "/" + name,
		Namespace:         ns,
		Name:              name,
		ReviewID:          agg.ReviewID,
		PatchsetNum:       ps.Num,
		LatestPatchsetNum: latest,
		Pinned:            pinned > 0,
		Status:            agg.Status,
		BranchName:        agg.BranchName,
		BrowseRev:         reviewBrowseRev(agg, ps.TipSHA),
		BaseBranch:        agg.BaseBranch,
		BaseLabel:         selectedBase.Label,
		BaseDetail:        selectedBase.Detail,
		BaseKey:           selectedBase.Key,
		AuthorHandle:      agg.Author.Handle,
		AuthorAvatarURL:   agg.Author.AvatarURL,
		CreatedAt:         agg.CreatedAt,
		CSRFToken:         csrf,
		PositionInStack:   agg.PositionInStack,
		StackSize:         agg.StackSize,
		PatchsetKind:      ps.Kind,
		TipSHA:            ps.TipSHA,
		BaseSHA:           diffRefs.BaseSHA,
		CommitCount:       len(ps.CommitSHAs),
		PushedByHandle:    ps.PushedBy.Handle,
		PatchsetAge:       relativeAgo(ps.CreatedAt),
		DiffSummary:       allReviewLineSummary(rows),
		CodeDiffSummary:   codeReviewLineSummary(rows),
		NoiseFiles:        noiseFiles(rows),
		FileRows:          rows,
		Patchsets:         reviewPatchsetRows(agg.Patchsets, ps.Num),
		BaseOptions:       reviewBaseRows(baseOptions),
		StackRows:         stackRows,
		ReadyLine:         reviewStackReadyLine(agg),
		CanSetReady:       agg.Capabilities.CanSetReady,
		Uncovered:         uncovered,
		StackHeadline:     htmlText(stackDesc.HeadHTML),
		DescriptionHTML:   descriptionHTML,
		DescriptionClamp:  descriptionClamp,
		Reviewers:         reviewIdentityRows(agg.Reviewers),
		ActiveLGTMs:       reviewLGTMRows(agg.LGTMs),
		Approved:          reviewApproved(agg),
		ReReviewRequests:  reviewReReviewRows(agg.ReReviewRequests),
		CanAbandon:        agg.Capabilities.CanAbandon,
		ActionPanelSrc:    s.widgetSrc("action-panel"),
		ActionPanelProps: views.ActionPanelProps{
			ReviewID:                   agg.ReviewID,
			Repo:                       ns + "/" + name,
			Patchset:                   ps.Num,
			Capabilities:               agg.Capabilities,
			ReReviewEligibleAddressees: agg.Capabilities.ReReviewEligibleAddressees,
			InitialAggregate:           agg,
			InitialAggregateEtag:       reviewETag,
			AutomergeEnabled:           s.automergeEnabled(r.Context(), ns, name, agg.BranchName),
			ViewerIsAuthor:             user != nil && user.ULID != "" && user.ULID == agg.Author.ULID,
			ViewerULID:                 reviewCallerULID(user),
			LandStackCount:             reviewLandStackCount(stackRows, agg.ReviewID),
		},
		LivePatchsetsSrc: s.widgetSrc("live-patchsets"),
		LivePatchsetsProps: views.LivePatchsetsProps{
			ReviewID:          agg.ReviewID,
			Repo:              ns + "/" + name,
			CurrentPatchset:   ps.Num,
			Base:              selectedBase.Key,
			ExistingPatchsets: reviewPatchsetNums(agg.Patchsets),
		},
		ReviewSignalsSrc: s.widgetSrc("review-signals"),
		ReviewSignalsProps: views.ReviewSignalsProps{
			ReviewID:        agg.ReviewID,
			Repo:            ns + "/" + name,
			Patchset:        ps.Num,
			Branch:          agg.BranchName,
			InitialApproved: reviewApproved(agg),
		},
		DiffViewerSrc: s.widgetSrc("diff-viewer"),
		DiffViewerProps: views.DiffViewerProps{
			ReviewID:     agg.ReviewID,
			PatchsetNum:  ps.Num,
			Repo:         ns + "/" + name,
			Branch:       agg.BranchName,
			TipSha:       ps.TipSHA,
			Base:         selectedBase.Key,
			OldSideBase:  oldSideBase(selectedBase),
			BaseSha:      diffRefs.BaseSHA,
			DiffVersion:  DiffRenderVersion(),
			Files:        diffViewerFiles(rows),
			Comments:     agg.Comments,
			Capabilities: &agg.Capabilities,
		},
		ReviewLayoutSrc: s.widgetSrc("review-layout"),
		BootstrapSrc:    s.bootstrapSrc(),
		Landed:          s.reviewLanded(r.Context(), ns, name, agg),
	}
	data.ModulePreloads = s.modulePreloads(data.BootstrapSrc, data.DiffViewerSrc, data.ActionPanelSrc,
		data.ReviewSignalsSrc, data.LivePatchsetsSrc, data.ReviewLayoutSrc)
	s.fillReviewCommentRail(r.Context(), ns, name, agg, stackRows, &data)
	data.Abandoned = reviewAbandoned(agg)
	data.Chip = reviewChipStateFor(agg, data.Landed != nil && data.Landed.Reverted != nil)
	data.ChipWord = reviewChipWord(agg, data.Chip)
	data.Blocked = agg.Capabilities.Blocked
	data.CLA = s.reviewCLA(r.Context(), ns, name, agg, reviewCallerULID(user), r.URL.Query().Get("cla") == "changed")
	if rec, ok := s.opts.Repos.Get(r.Context(), ns, name); ok {
		data.ReviewersEdit = reviewersEdit(user, rec, agg, openStackReviews(stackRows))
		data.ReviewerEntries = reviewerEntries(agg, data.ReviewersEdit)
		if data.ReviewersEdit != nil {
			data.ReviewersEdit.NotHere = s.notHereEntries(r.Context(), stackRows, agg.ReviewID)
		}
		data.ActionPanelProps.CanEditReviewers = data.ReviewersEdit != nil && !data.NoPatchsets
		data.Vouch = s.reviewVouch(r.Context(), rec, agg.BranchName, agg.ReviewID, user, r.URL.Query())
		if data.Vouch == nil {
			data.VouchSelf = s.reviewVouchSelf(r.Context(), rec, agg.BranchName, user)
		}
	}
	if agg.Capabilities.CanReviewPR && s.opts.Issues != nil {
		data.ActionPanelProps.ViewerPRReview = s.viewerPRReview(r.Context(), ns, name, agg.ReviewID, user)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	renderStart := time.Now()
	if err := views.Review(data).Render(views.WithPageDescription(r.Context(), reviewPageDescription(data)), w); err != nil {
		renderMS = time.Since(renderStart).Milliseconds()
		outcome = "error"
		phase = "render"
		if isRequestCanceled(err) {
			outcome = "canceled"
			writeClientClosed(w)
			return
		}
		s.serverError(w, r, "ui review render", err, "ns", ns, "name", name, "review", reviewID)
		return
	}
	renderMS = time.Since(renderStart).Milliseconds()
}

// fillReviewCommentRail fills the rail's Comments section on data, whose
// FileRows are already set: the thread counts, a link per thread of the
// review, and the stack's other threads. A PR-synced review also gets its
// mirrored GitHub comments (populatePRSyncedData). The page and the rail
// refresh fragment both build the section here, so the two never drift.
func (s *Server) fillReviewCommentRail(
	ctx context.Context, ns, name string, agg *aggregate.Aggregate, stackRows []views.OpenReviewRow, data *views.ReviewPageData,
) {
	data.CommentCount = len(agg.Comments)
	data.ThreadCount, data.UnresolvedThreadCount = reviewThreadCounts(agg.Comments)
	data.CommentLinks = reviewCommentLinks(agg.Comments, data.FileRows)
	if agg.Capabilities.IsPRSynced && s.opts.Issues != nil {
		s.populatePRSyncedData(ctx, ns, name, agg, data)
	}
	// After the PR-synced decoration, so the current review's group carries
	// any mirrored external links appended to CommentLinks.
	// One order everywhere: the rail lists threads the way the diff shows
	// them, which is also the bar's open-thread jump order.
	sortCommentLinks(data.CommentLinks, data.FileRows)
	data.CommentGroups = reviewCommentGroups(ns, name, agg, stackRows, data.CommentLinks)
}

// handleReviewRail serves GET /:ns/:name/reviews/:reviewId/:patchset/rail,
// the rail refresh fragment (views.ReviewRailRefresh): the Comments
// section's content, plus the Files section's out of band. The Comments
// section asks for it when the review-signals island sees the review's
// threads change, so a comment posted, answered, resolved, edited, or
// deleted in the diff (here or by someone else, over SSE) shows up in the
// rail without a reload. It builds the sections from the same aggregate,
// file list, and stack rows as the page; the file list and the stack rows'
// diff stats come from the git side's diff caches. A plain browser GET is
// sent to the review page.
func (s *Server) handleReviewRail(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	reviewID := chi.URLParam(r, "reviewId")
	patchset, err := strconv.Atoi(chi.URLParam(r, "patchset"))
	if err != nil || patchset <= 0 {
		http.Error(w, "invalid patchset", http.StatusBadRequest)
		return
	}
	user, _, ok := s.requireReadableRepo(w, r, ns, name)
	if !ok {
		return
	}
	if !isHTMX(r) {
		http.Redirect(w, r, "/"+url.PathEscape(ns)+"/"+url.PathEscape(name)+"/reviews/"+url.PathEscape(reviewID)+"/"+strconv.Itoa(patchset), http.StatusFound)
		return
	}
	if err := gsrepo.Validate(ns, name); err != nil {
		s.serverError(w, r, "invalid repo path", err)
		return
	}
	ctx := r.Context()
	agg, _, _, err := s.loadReviewAggregate(ctx, ns, name, reviewID, strconv.Itoa(patchset), reviewCallerULID(user))
	if err != nil {
		s.writeReviewLoadError(w, r, ns, name, reviewID, err)
		return
	}
	if findPatchset(agg, patchset) == nil {
		s.renderNotFound(w, r)
		return
	}
	repo := s.repoID(ctx, ns, name)
	diffRefs, selectedBase, _, err := ResolveReviewDiffTargetFromAggregate(ctx, s.diffs(), repo, agg, patchset, r.URL.Query().Get("base"))
	if err != nil {
		switch {
		case isRequestCanceled(err):
			writeClientClosed(w)
		case errors.Is(err, aggregate.ErrUnknownReview), errors.Is(err, aggregate.ErrUnknownPatchset):
			s.renderNotFound(w, r)
		case errors.Is(err, ErrUnknownReviewDiffBase):
			http.Error(w, "unknown review base", http.StatusBadRequest)
		default:
			s.serverError(w, r, "ui review rail base", err, "ns", ns, "name", name, "review", reviewID)
		}
		return
	}
	rows, err := computeFileList(ctx, s.diffs(), repo, diffRefs.BaseSHA, diffRefs.TipSHA, diffRefs.BaseBranch, reviewCommentsByFile(agg.Comments))
	if err != nil {
		if isRequestCanceled(err) {
			writeClientClosed(w)
			return
		}
		s.serverError(w, r, "ui review rail file list", err, "ns", ns, "name", name, "review", reviewID)
		return
	}
	stackRows, _, err := buildReviewStackRows(ctx, s.reviews(), s.diffs(), repo, agg)
	if err != nil {
		if isRequestCanceled(err) {
			writeClientClosed(w)
			return
		}
		s.serverError(w, r, "ui review rail stack", err, "ns", ns, "name", name, "review", reviewID)
		return
	}
	data := views.ReviewPageData{
		Repo:        ns + "/" + name,
		Namespace:   ns,
		Name:        name,
		ReviewID:    agg.ReviewID,
		PatchsetNum: patchset,
		Status:      agg.Status,
		BaseBranch:  agg.BaseBranch,
		BaseLabel:   selectedBase.Label,
		BaseKey:     selectedBase.Key,
		FileRows:    rows,
	}
	s.fillReviewCommentRail(ctx, ns, name, agg, stackRows, &data)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := views.ReviewRailRefresh(data).Render(ctx, w); err != nil && !isRequestCanceled(err) {
		log.WarnContext(ctx, "ui review rail render", "ns", ns, "name", name, "review", reviewID, "err", err)
	}
}

// findPatchset is the aggregate's patchset num, or nil.
func findPatchset(agg *aggregate.Aggregate, num int) *aggregate.Patchset {
	for i := range agg.Patchsets {
		if agg.Patchsets[i].Num == num {
			return &agg.Patchsets[i]
		}
	}
	return nil
}

// reviewCommentsByFile counts the review's comments per file, for the file
// list's comment pills.
func reviewCommentsByFile(comments []aggregate.Comment) map[string]int {
	byFile := map[string]int{}
	for _, c := range comments {
		f := c.Anchor.File
		if f == "" && c.Display != nil {
			f = c.Display.File
		}
		if f != "" {
			byFile[f]++
		}
	}
	return byFile
}

func (s *Server) renderReviewPendingPush(
	w http.ResponseWriter, r *http.Request, ns, name string, agg *aggregate.Aggregate, csrf string,
) {
	if err := gsrepo.Validate(ns, name); err != nil {
		s.serverError(w, r, "invalid repo path", err)
		return
	}
	stackRows, uncovered, err := buildReviewStackRows(r.Context(), s.reviews(), s.diffs(), s.repoID(r.Context(), ns, name), agg)
	if err != nil {
		if isRequestCanceled(err) {
			writeClientClosed(w)
			return
		}
		s.serverError(w, r, "ui review pending stack", err, "ns", ns, "name", name, "review", agg.ReviewID)
		return
	}
	stackSize := agg.StackSize
	if stackSize == 0 && agg.PositionInStack > 0 {
		stackSize = agg.PositionInStack
	}
	data := views.ReviewPageData{
		NoPatchsets:     true,
		HideComments:    true,
		HideDetails:     true,
		Title:           agg.Title,
		Repo:            ns + "/" + name,
		Namespace:       ns,
		Name:            name,
		ReviewID:        agg.ReviewID,
		Status:          agg.Status,
		BranchName:      agg.BranchName,
		BaseBranch:      agg.BaseBranch,
		AuthorHandle:    agg.Author.Handle,
		AuthorAvatarURL: agg.Author.AvatarURL,
		CreatedAt:       agg.CreatedAt,
		CSRFToken:       csrf,
		PositionInStack: agg.PositionInStack,
		StackSize:       stackSize,
		StackRows:       stackRows,
		ReadyLine:       reviewStackReadyLine(agg),
		CanSetReady:     agg.Capabilities.CanSetReady,
		Uncovered:       uncovered,
		Reviewers:       reviewIdentityRows(agg.Reviewers),
		PublishCommand:  "gs push",
		BootstrapSrc:    s.bootstrapSrc(),
	}
	data.ModulePreloads = s.modulePreloads(data.BootstrapSrc)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := views.Review(data).Render(r.Context(), w); err != nil {
		if isRequestCanceled(err) {
			writeClientClosed(w)
			return
		}
		s.serverError(w, r, "ui review pending render", err, "ns", ns, "name", name, "review", agg.ReviewID)
	}
}

// loadReviewAggregate returns the aggregate the review page renders and
// seeds its islands' shared store with, the ETag to seed alongside it, and
// the review's own required-check result. Through Options.ReviewAggregate
// the body and ETag are the ones the JSON API serves for the islands' own
// GET (live check and CI gates included), so the first revalidation 304s.
// Without that seam, or when it fails reading live state, the page falls
// back to the git aggregate and seeds no ETag: an unconditional first GET
// is correct where a mismatched body/ETag pair would pin stale data.
func (s *Server) loadReviewAggregate(
	ctx context.Context, ns, name, reviewID, viewPatchset, callerULID string,
) (*aggregate.Aggregate, string, checkpolicy.Result, error) {
	if s.opts.ReviewAggregate != nil {
		agg, etag, checks, err := s.opts.ReviewAggregate(ctx, ns, name, reviewID, viewPatchset, "all", callerULID)
		if err == nil || isRequestCanceled(err) || isReviewAggregateSentinel(err) {
			return agg, etag, checks, err
		}
		log.WarnContext(ctx, "ui review live aggregate", "ns", ns, "name", name, "review", reviewID, "err", err)
	}
	agg, _, err := aggregate.GetReview(ctx, s.reviewDeps(), ns, name, reviewID, viewPatchset, "all", callerULID)
	return agg, "", checkpolicy.Result{}, err
}

// isReviewAggregateSentinel reports whether err is one of GetReview's typed
// request errors, which retrying without live state cannot change.
func isReviewAggregateSentinel(err error) bool {
	return errors.Is(err, aggregate.ErrUnknownReview) || errors.Is(err, aggregate.ErrUnknownPatchset) ||
		errors.Is(err, aggregate.ErrInvalidFilter) || errors.Is(err, aggregate.ErrInvalidViewPatchset)
}

// requireReadableRepo delegates to gateRepoRead, returning the (possibly
// nil) user and CSRF token in one lookup. Anonymous callers may proceed
// when the repo is public; private repos send anonymous to /login and
// authed-but-unauthorized to 404.
func (s *Server) requireReadableRepo(
	w http.ResponseWriter, r *http.Request, ns, name string,
) (*users.User, string, bool) {
	rec, _ := s.opts.Repos.Get(r.Context(), ns, name)
	return s.gateRepoRead(w, r, rec)
}

func (s *Server) requireWritableRepo(
	w http.ResponseWriter, r *http.Request, ns, name string,
) (*users.User, string, bool) {
	rec, _ := s.opts.Repos.Get(r.Context(), ns, name)
	return s.gateRepoWrite(w, r, rec)
}

func reviewCallerULID(user *users.User) string {
	if user == nil {
		return ""
	}
	return user.ULID
}

// writeReviewLoadError maps a aggregate.GetReview failure to an HTTP
// response: an unknown review or patchset is a genuine 404, while any
// other error (a git/store fault on an existing, readable repo) is a 500
// and is logged. This keeps "not found" distinct from real failures
// rather than masking the latter as 404s.
func (s *Server) writeReviewLoadError(
	w http.ResponseWriter, r *http.Request, ns, name, reviewID string, err error,
) {
	if errors.Is(err, aggregate.ErrUnknownReview) || errors.Is(err, aggregate.ErrUnknownPatchset) {
		s.renderNotFound(w, r)
		return
	}
	if isRequestCanceled(err) {
		writeClientClosed(w)
		return
	}
	s.serverError(w, r, "ui review aggregate load", err, "ns", ns, "name", name, "review", reviewID)
}

func isRequestCanceled(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func writeClientClosed(w http.ResponseWriter) {
	w.WriteHeader(499)
}

// bootstrapSrc resolves the shared bootstrap entry chunk URL. The vite
// manifest keys it by source path ("widgets/shared/bootstrap.ts"), which
// the generic widgetSrc("<name>") → "widgets/<name>/index.ts" mapping
// can't express, so it's resolved here directly.
func (s *Server) bootstrapSrc() string {
	if s.devProxy != nil {
		return "/static/dist/widgets/shared/bootstrap.ts"
	}
	if s.manifest != nil {
		if e, ok := s.manifest.entries["widgets/shared/bootstrap.ts"]; ok {
			return "/static/dist/" + e.File
		}
	}
	return "/static/dist/bootstrap.js"
}
