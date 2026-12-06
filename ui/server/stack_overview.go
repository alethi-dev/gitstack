package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"golang.org/x/sync/errgroup"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/render/markdown"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

// stackOverviewAggregates is how many review aggregates the overview loads
// at once: a stack's reviews load side by side, but a long stack does not
// start them all together.
const stackOverviewAggregates = 4

// handleStackOverview serves GET /:ns/:name/branches/:branch, the stack
// overview: the stack's description and every review in it with the
// status chip its own page shows. Auth and read permission mirror the repo
// home; writers may edit the description.
func (s *Server) handleStackOverview(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	branch := urlPathParam(r, "branch")
	rec, _ := s.opts.Repos.Get(r.Context(), ns, name)
	user, csrf, ok := s.gateRepoRead(w, r, rec)
	if !ok {
		return
	}
	if err := gsrepo.Validate(ns, name); err != nil {
		s.renderNotFound(w, r)
		return
	}
	data, err := s.loadStackOverview(r.Context(), rec.RepoID(), branch, user)
	if err != nil {
		if isRequestCanceled(err) {
			writeClientClosed(w)
			return
		}
		s.serverError(w, r, "ui stack overview", err, "ns", ns, "name", name, "branch", branch)
		return
	}
	data.CSRFToken = csrf
	// gateRepoRead hydrated rec's access rules, so CanWrite sees the
	// effective collaborator set. Anonymous viewers get a read-only page.
	data.CanEditDescription = authz.CanWrite(user, rec)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := views.StackOverview(data).Render(r.Context(), w); err != nil && !isRequestCanceled(err) {
		log.WarnContext(r.Context(), "ui stack overview render", "ns", ns, "name", name, "branch", branch, "err", err)
	}
}

// loadStackOverview builds the overview of branch's stack as user sees it.
func (s *Server) loadStackOverview(
	ctx context.Context, repo gitserver.RepoID, branch string, user *users.User,
) (views.StackOverviewData, error) {
	ns, name := repo.Namespace, repo.Name
	data := views.StackOverviewData{Namespace: ns, Name: name, BranchName: branch}
	sv, err := s.reviews().Stack(ctx, repo, branch)
	if err != nil {
		return data, err
	}
	data.BaseBranch = sv.BaseBranch
	s.fillStackOverviewDescription(ctx, repo, branch, sv.Description, &data)
	data.BootstrapSrc = s.bootstrapSrc()
	data.ModulePreloads = s.modulePreloads(data.BootstrapSrc)
	if sv.Manifest == nil {
		return data, nil
	}
	data.HasManifest = true

	// The open reviews, bottom first: each one's aggregate decides its chip
	// by the chain its own page uses.
	records := make(map[string]*store.Review, len(sv.Reviews))
	for i := range sv.Reviews {
		records[sv.Reviews[i].Review.ReviewID] = &sv.Reviews[i].Review
	}
	var open []string
	for _, m := range sv.Manifest.Reviews {
		if r, ok := records[m.ReviewID]; ok && r.Status == store.StatusOpen {
			open = append(open, m.ReviewID)
		}
	}
	aggs, err := s.loadStackAggregates(ctx, ns, name, open, reviewCallerULID(user))
	if err != nil {
		return data, err
	}

	var rows []views.OpenReviewRow
	if len(open) > 0 {
		// The review page's rail rows, landed reviews included, from the top
		// review's aggregate.
		rows, data.Uncovered, err = buildReviewStackRows(ctx, s.reviews(), s.diffs(), repo, aggs[open[len(open)-1]])
		if err != nil {
			return data, err
		}
	} else {
		stack, err := LoadBranchStack(ctx, s.reviews(), s.diffs(), repo, branch)
		if err != nil {
			return data, err
		}
		rows, data.Uncovered = stack.Reviews, stack.Uncovered
	}

	summaries := s.stackOverviewSummaries(ctx, repo, open, aggs)
	newest := ""
	for _, row := range rows {
		item := views.StackOverviewReview{Row: row, Chip: row.Status}
		if agg := aggs[row.ReviewID]; agg != nil {
			item.Chip = reviewChipState(agg)
			item.ChipWord = reviewChipWord(agg, item.Chip)
			item.Patchset = latestPatchsetNum(agg)
			_, item.OpenThreads = reviewThreadCounts(agg.Comments)
			item.Summary = summaries[row.ReviewID]
			if ps := findPatchset(agg, item.Patchset); ps != nil && ps.CreatedAt > newest {
				newest = ps.CreatedAt
			}
			data.StackOverviewProps.Reviews = append(data.StackOverviewProps.Reviews,
				views.StackOverviewIslandEntry{ReviewID: row.ReviewID, Patchset: item.Patchset})
		}
		data.Reviews = append(data.Reviews, item)
	}
	if newest != "" {
		data.PushedAge = strings.TrimSuffix(relativeAgo(newest), " ago")
	}
	if len(open) > 0 {
		// The top review's aggregate reads the stack's ready line, and
		// whether this viewer may move it.
		top := aggs[open[len(open)-1]]
		data.ReadyLine = reviewStackReadyLine(top)
		data.CanSetReady = top.Capabilities.CanSetReady
		bottom := aggs[open[0]]
		data.AuthorHandle, data.AuthorAvatarURL = bottom.Author.Handle, bottom.Author.AvatarURL
		s.fillStackOverviewSize(ctx, repo, bottom, aggs[open[len(open)-1]], &data)
	}
	data.Next, data.NextLabel = stackOverviewNext(data.Reviews)

	data.StackOverviewSrc = s.widgetSrc("stack-overview")
	data.StackOverviewProps.Repo = ns + "/" + name
	data.StackOverviewProps.Branch = branch
	data.ModulePreloads = s.modulePreloads(data.BootstrapSrc, data.StackOverviewSrc)
	return data, nil
}

// fillStackOverviewDescription renders the stack description: its heading
// titles the page, the rest sits under the title. A description that does
// not render degrades to "not shown" with a warning, as on the review page.
func (s *Server) fillStackOverviewDescription(
	ctx context.Context, repo gitserver.RepoID, branch, raw string, data *views.StackOverviewData,
) {
	if raw == "" {
		return
	}
	html, err := markdown.Render("stack:"+repo.Namespace+"/"+repo.Name+"/"+branch, raw)
	if err == nil {
		var view stackDescriptionView
		if view, err = splitStackDescription(repo, branch, raw, html); err == nil {
			data.Description, data.HeadlineHTML, data.DescriptionHTML = raw, view.HeadHTML, view.HTML
			data.Headline = htmlText(view.HeadHTML)
			return
		}
	}
	log.WarnContext(ctx, "ui stack overview description", "branch", branch, "err", fmt.Errorf("render stack description: %w", err))
}

// loadStackAggregates loads each review's aggregate at its latest patchset,
// as callerULID sees it, a few at a time.
func (s *Server) loadStackAggregates(
	ctx context.Context, ns, name string, ids []string, callerULID string,
) (map[string]*aggregate.Aggregate, error) {
	out := make([]*aggregate.Aggregate, len(ids))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(stackOverviewAggregates)
	for i, id := range ids {
		g.Go(func() error {
			agg, _, _, err := s.loadReviewAggregate(gctx, ns, name, id, "", callerULID)
			if err != nil {
				return fmt.Errorf("load %s: %w", id, err)
			}
			out[i] = agg
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	byID := make(map[string]*aggregate.Aggregate, len(ids))
	for i, id := range ids {
		byID[id] = out[i]
	}
	return byID, nil
}

// stackOverviewSummaries is each review's first description paragraph (see
// reviewDescriptionText) as plain text: the line the overview shows under
// its title. One read covers every review's commits; a failed read degrades
// to no summaries.
func (s *Server) stackOverviewSummaries(
	ctx context.Context, repo gitserver.RepoID, ids []string, aggs map[string]*aggregate.Aggregate,
) map[string]string {
	var shas []string
	for _, id := range ids {
		if ps := findPatchset(aggs[id], latestPatchsetNum(aggs[id])); ps != nil {
			shas = append(shas, ps.CommitSHAs...)
		}
	}
	if len(shas) == 0 {
		return nil
	}
	msgs, err := s.history().CommitMessages(ctx, repo, shas)
	if err != nil {
		if !isRequestCanceled(err) {
			log.WarnContext(ctx, "ui stack overview summaries", "ns", repo.Namespace, "name", repo.Name, "err", err)
		}
		return nil
	}
	bySHA := make(map[string]gitserver.CommitMessage, len(msgs))
	for _, m := range msgs {
		bySHA[m.SHA] = m
	}
	out := make(map[string]string, len(ids))
	for _, id := range ids {
		num := latestPatchsetNum(aggs[id])
		ps := findPatchset(aggs[id], num)
		if ps == nil {
			continue
		}
		var own []gitserver.CommitMessage
		for _, sha := range ps.CommitSHAs {
			if m, ok := bySHA[sha]; ok {
				own = append(own, m)
			}
		}
		first, _, _ := strings.Cut(reviewDescriptionText(own), "\n\n")
		if first = strings.TrimSpace(first); first == "" {
			continue
		}
		key := fmt.Sprintf("review-summary:%s/%s/%s/%d", repo.Namespace, repo.Name, id, num)
		if html, err := markdown.Render(key, first); err == nil {
			out[id] = htmlText(html)
		}
	}
	return out
}

// fillStackOverviewSize sets the whole stack's file count and code lines,
// from the bottom review's base to the top review's tip. Auxiliary: a failed
// diff leaves the size out.
func (s *Server) fillStackOverviewSize(
	ctx context.Context, repo gitserver.RepoID, bottom, top *aggregate.Aggregate, data *views.StackOverviewData,
) {
	base := findPatchset(bottom, latestPatchsetNum(bottom))
	tip := findPatchset(top, latestPatchsetNum(top))
	if base == nil || tip == nil {
		return
	}
	rows, err := computeFileList(ctx, s.diffs(), repo, base.BaseSHA, tip.TipSHA, data.BaseBranch, nil)
	if err != nil {
		if !isRequestCanceled(err) {
			log.WarnContext(ctx, "ui stack overview size", "ns", repo.Namespace, "name", repo.Name, "err", err)
		}
		return
	}
	data.FileCount = len(rows)
	data.Delta = codeReviewLineSummary(rows)
}

// stackOverviewNext is the review the overview's primary button opens: the
// lowest open review that is not ready ("Review R5"), else the lowest open
// one ("Start with R3"). ("", "") when none is open.
func stackOverviewNext(reviews []views.StackOverviewReview) (id, label string) {
	first := ""
	for _, r := range reviews {
		if r.Row.Status != store.StatusOpen {
			continue
		}
		if first == "" {
			first = r.Row.ReviewID
		}
		if r.Chip != "ready" {
			return r.Row.ReviewID, "Review " + r.Row.ReviewID
		}
	}
	if first == "" {
		return "", ""
	}
	return first, "Start with " + first
}
