package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// apiReviewRow is one row of the review list: the review as apiReview
// carries it everywhere, plus what only the list adds. StackSize is the
// number of open reviews in the row's stack, 0 once the whole stack has
// closed. Additions, Deletions and ChangedFiles size the latest
// patchset's own diff, as GET .../reviews/{id} does; nil when the size
// could not be read.
type apiReviewRow struct {
	apiReview
	UpdatedAt    string           `json:"updated_at"`
	ActivityAt   string           `json:"activity_at"` // store.Review.ActivityAt: ops and record edits included
	StackSize    int              `json:"stack_size"`
	Stack        *aggregate.Stack `json:"stack,omitempty"`
	Additions    *int             `json:"additions,omitempty"`
	Deletions    *int             `json:"deletions,omitempty"`
	ChangedFiles *int             `json:"changed_files,omitempty"`
}

// apiReviewSummaryRow is a row of ?fields=summary: Patchsets holds the
// latest patchset alone, without its commit list.
type apiReviewSummaryRow struct {
	apiReviewRow
	Patchsets []apiPatchsetSummary `json:"patchsets"`
}

// apiPatchsetSummary is apiPatchset without CommitSHAs.
type apiPatchsetSummary struct {
	Num          int                `json:"num"`
	Kind         string             `json:"kind"`
	TipSHA       string             `json:"tip_sha"`
	TipTreeSHA   string             `json:"tip_tree_sha"`
	BaseSHA      string             `json:"base_sha"`
	BaseTreeSHA  string             `json:"base_tree_sha"`
	OldTipSHA    string             `json:"old_tip_sha,omitempty"`
	Predecessor  *apiPredecessor    `json:"predecessor,omitempty"`
	BranchPushID string             `json:"branch_push_id"`
	CreatedAt    string             `json:"created_at"`
	PushedBy     aggregate.Identity `json:"pushed_by"`
}

// reviewListResponse is the list's body. NextCursor is set on a page
// with more reviews after it; an unpaged list never has one, so its body
// is {"reviews": [...]} as it always was.
type reviewListResponse struct {
	Reviews    []any  `json:"reviews"`
	NextCursor string `json:"next_cursor,omitempty"`
}

// handleReviewsList serves GET .../repos/{ns}/{name}/reviews
// (docs/api/reviews.md). Without limit, cursor or sort it lists every
// matching review by id, as it always has; with any of them it pages
// newest first by updated_at, or by activity_at with sort=activity
// (reviewListPage).
func (s *Server) handleReviewsList(w http.ResponseWriter, r *http.Request) {
	repoRec := ctxRepo(r)
	q, ok := s.parseReviewListQuery(r.Context(), w, r.URL.Query())
	if !ok {
		return
	}
	// The author filter takes a handle or a ULID; a value that names no
	// user is compared with the author's ULID as given, which is all it
	// ever matched.
	authorULID := q.authorULID
	if authorULID == "" {
		authorULID = q.author
	}
	// The reviewer filter is the store's when it names a user: reviewer
	// entries are ULIDs. A value that names no user is matched below
	// against the entries as written.
	f := store.Filter{
		Repo:         repoRec.QualifiedName(),
		Branch:       q.branch,
		Status:       q.status,
		AuthorULID:   authorULID,
		ReviewerULID: q.reviewerULID,
	}
	recs, err := s.reviews.ListReviews(r.Context(), repoRec.RepoID(), f)
	if errors.Is(err, gitserver.ErrRepoNotFound) {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "list_reviews", err)
		return
	}
	read := make([]*store.Review, len(recs))
	for i := range recs {
		read[i] = &recs[i].Review
	}
	matched := make([]*store.Review, 0, len(read))
	for _, rv := range read {
		if q.matchesReviewer(rv) {
			matched = append(matched, rv)
		}
	}

	// The op logs are read once: for every matched review when the order
	// or the involves filter needs them, else for the page's rows alone.
	var activity map[string]store.OpActivity
	if q.sort == reviewListSortActivity || q.involves != "" {
		if activity, err = s.reviews.ReviewActivity(r.Context(), repoRec.RepoID(), reviewIDs(matched)); err != nil {
			writeInternalErr(r.Context(), w, "review_activity", err)
			return
		}
	}
	if q.involves != "" {
		kept := matched[:0]
		for _, rv := range matched {
			if q.matchesInvolves(rv, activity[rv.ReviewID]) {
				kept = append(kept, rv)
			}
		}
		matched = kept
	}

	page, next := matched, ""
	if q.paged {
		key := func(rv *store.Review) string { return rv.UpdatedAt() }
		if q.sort == reviewListSortActivity {
			key = func(rv *store.Review) string { return rv.ActivityAt(activity[rv.ReviewID].LastAt) }
		}
		page, next, err = reviewListPage(matched, q, key)
		if err != nil {
			writeErr(w, 400, "invalid_cursor", err.Error())
			return
		}
	}
	stackIDs, openInStack, err := s.listStacks(r.Context(), repoRec, f, read, page)
	if err != nil {
		writeInternalErr(r.Context(), w, "list_reviews", err)
		return
	}
	if activity == nil {
		if activity, err = s.reviews.ReviewActivity(r.Context(), repoRec.RepoID(), reviewIDs(page)); err != nil {
			writeInternalErr(r.Context(), w, "review_activity", err)
			return
		}
	}

	rows := make([]apiReviewRow, len(page))
	ids := s.identitiesFor(r.Context(), page...)
	for i, rv := range page {
		id := stackIDs[rv.ReviewID]
		rows[i] = apiReviewRow{
			apiReview:  toAPIReviewWith(r.Context(), rv, ids),
			UpdatedAt:  rv.UpdatedAt(),
			ActivityAt: rv.ActivityAt(activity[rv.ReviewID].LastAt),
			StackSize:  openInStack[id],
			Stack:      s.stackRef(repoRec, rv, id),
		}
	}
	s.addListSizes(r.Context(), repoRec, page, rows)
	if q.signals {
		if err := s.addListSignals(r, repoRec, page, rows); err != nil {
			writeInternalErr(r.Context(), w, "checks_state", err)
			return
		}
	}
	out := reviewListResponse{Reviews: make([]any, len(rows)), NextCursor: next}
	for i := range rows {
		if q.summary {
			out.Reviews[i] = summaryRow(rows[i])
		} else {
			out.Reviews[i] = rows[i]
		}
	}
	writeJSONETag(w, r, out)
}

// listStacks gives the stack fields of rows: each review's stack id and
// the number of open reviews in each stack. Both need every review of
// each row's branch, closed ones included. read, the reviews f read,
// already holds them when f filters by nothing but repo and branch;
// otherwise the branches of rows are read again.
func (s *Server) listStacks(ctx context.Context, rec *registry.Repo, f store.Filter, read []*store.Review, rows []*store.Review) (stackIDs map[string]string, openInStack map[string]int, err error) {
	scope := read
	if f.Status != "" || f.AuthorULID != "" || f.ReviewerULID != "" {
		seen := map[string]bool{}
		var branches []string
		for _, rv := range rows {
			if !seen[rv.BranchName] {
				seen[rv.BranchName] = true
				branches = append(branches, rv.BranchName)
			}
		}
		if len(branches) == 0 {
			return map[string]string{}, map[string]int{}, nil
		}
		recs, err := s.reviews.ListReviews(ctx, rec.RepoID(), store.Filter{Repo: f.Repo, Branches: branches})
		if err != nil {
			return nil, nil, err
		}
		scope = make([]*store.Review, len(recs))
		for i := range recs {
			scope[i] = &recs[i].Review
		}
	}
	stackIDs = store.StackIDs(scope)
	openInStack = map[string]int{}
	for _, rv := range scope {
		if rv.Status == store.StatusOpen {
			openInStack[stackIDs[rv.ReviewID]]++
		}
	}
	return stackIDs, openInStack, nil
}

// addListSizes sets each row's additions, deletions and changed_files
// from the git side's sizes of the page's latest patchsets. A size the git
// side could not read leaves its row without them, and a failed read
// leaves every row without them rather than fail the list.
func (s *Server) addListSizes(ctx context.Context, rec *registry.Repo, page []*store.Review, rows []apiReviewRow) {
	sizes, err := s.diffs.ReviewSizes(ctx, rec.RepoID(), page)
	if err != nil {
		if ctx.Err() == nil {
			log.WarnContext(ctx, "review list: sizes unknown", "repo", rec.QualifiedName(), "err", err)
		}
		return
	}
	for i, rv := range page {
		if st, ok := sizes[rv.ReviewID]; ok {
			added, removed, files := st.Added, st.Removed, st.Files
			rows[i].Additions, rows[i].Deletions, rows[i].ChangedFiles = &added, &removed, &files
		}
	}
}

// reviewIDs lists the ids of revs, in order.
func reviewIDs(revs []*store.Review) []string {
	ids := make([]string, len(revs))
	for i, rv := range revs {
		ids[i] = rv.ReviewID
	}
	return ids
}

// summaryRow trims a row to ?fields=summary: its latest patchset alone,
// without the commit list.
func summaryRow(row apiReviewRow) apiReviewSummaryRow {
	out := apiReviewSummaryRow{apiReviewRow: row, Patchsets: []apiPatchsetSummary{}}
	if n := len(row.Patchsets); n > 0 {
		p := row.Patchsets[n-1]
		out.Patchsets = append(out.Patchsets, apiPatchsetSummary{
			Num: p.Num, Kind: p.Kind, TipSHA: p.TipSHA, TipTreeSHA: p.TipTreeSHA,
			BaseSHA: p.BaseSHA, BaseTreeSHA: p.BaseTreeSHA, OldTipSHA: p.OldTipSHA,
			Predecessor: p.Predecessor, BranchPushID: p.BranchPushID,
			CreatedAt: p.CreatedAt, PushedBy: p.PushedBy,
		})
	}
	return out
}

// reviewListQuery is the list's parsed query string.
type reviewListQuery struct {
	branch, status string
	// author, reviewer and involves are the people filters as given;
	// authorULID, reviewerULID and involvesULID are the users they name
	// ("" when they name no user).
	author, authorULID     string
	reviewer, reviewerULID string
	involves, involvesULID string
	// involvesGitHubID and involvesGitHubLogin are the GitHub account
	// linked to the user involves names, so a review mirrored from their
	// pull request involves them.
	involvesGitHubID    int64
	involvesGitHubLogin string
	resolve             func(string) (string, string, bool)

	paged   bool
	limit   int
	cursor  string
	sort    string
	summary bool
	signals bool
}

const (
	reviewListDefaultLimit = 50
	reviewListMaxLimit     = 200
)

// The paged list's orders: by updated_at (the default) or by activity_at.
const (
	reviewListSortUpdated  = "updated"
	reviewListSortActivity = "activity"
)

func (s *Server) parseReviewListQuery(ctx context.Context, w http.ResponseWriter, v url.Values) (reviewListQuery, bool) {
	q := reviewListQuery{
		branch:   v.Get("branch"),
		status:   v.Get("status"),
		author:   v.Get("author"),
		reviewer: v.Get("reviewer"),
		involves: v.Get("involves"),
		cursor:   v.Get("cursor"),
		signals:  v.Get("signals") == "1",
	}
	// One list resolves the same reviewer entries again and again; each
	// is looked up once.
	type resolved struct {
		ulid, handle string
		ok           bool
	}
	base := reviewpolicy.UserResolver(ctx, s.users)
	memo := map[string]resolved{}
	q.resolve = func(entry string) (string, string, bool) {
		if m, hit := memo[entry]; hit {
			return m.ulid, m.handle, m.ok
		}
		ulid, handle, ok := base(entry)
		memo[entry] = resolved{ulid, handle, ok}
		return ulid, handle, ok
	}
	switch f := v.Get("fields"); f {
	case "", "full":
	case "summary":
		q.summary = true
	default:
		writeErr(w, http.StatusBadRequest, "bad_request", "fields must be summary or full")
		return q, false
	}
	if q.author != "" {
		q.authorULID, _, _ = q.resolve(q.author)
	}
	if q.reviewer != "" {
		q.reviewerULID, _, _ = q.resolve(q.reviewer)
	}
	if q.involves != "" {
		q.involvesULID, _, _ = q.resolve(q.involves)
		if q.involvesULID != "" && s.users != nil {
			if u, ok := s.users.ByULID(ctx, q.involvesULID); ok && u != nil {
				q.involvesGitHubID, q.involvesGitHubLogin = u.GitHubID, u.GitHubLogin
			}
		}
	}
	switch order := v.Get("sort"); order {
	case "":
	case reviewListSortUpdated, reviewListSortActivity:
		q.sort = order
	default:
		writeErr(w, http.StatusBadRequest, "bad_request", "sort must be updated or activity")
		return q, false
	}
	q.paged = v.Get("limit") != "" || q.cursor != "" || q.sort != ""
	if q.paged {
		limit, ok := readLimit(w, v.Get("limit"), reviewListDefaultLimit)
		if !ok {
			return q, false
		}
		q.limit = min(limit, reviewListMaxLimit)
	}
	return q, true
}

// matchesReviewer applies the reviewer filter when it names no user (the
// store applied it otherwise): it keeps reviews whose reviewer list holds
// the value as written. People who only approved or commented are not
// reviewers here.
func (q reviewListQuery) matchesReviewer(rv *store.Review) bool {
	return q.reviewer == "" || q.reviewerULID != "" || q.requests(rv, q.reviewer, "")
}

// requests reports whether rv's reviewer list names the user given as
// value, which names the user ulid ("" for none): an entry spelled as
// value, or one that resolves to ulid.
func (q reviewListQuery) requests(rv *store.Review, value, ulid string) bool {
	for _, entry := range rv.ReviewerULIDs {
		if entry == value {
			return true
		}
		if ulid != "" {
			if u, _, ok := q.resolve(entry); ok && u == ulid {
				return true
			}
		}
	}
	return false
}

// matchesInvolves applies the involves filter to rv, whose op log says
// act: its author (for a review mirrored from a GitHub pull request, the
// user whose linked GitHub login wrote the PR), a requested reviewer, or
// someone who commented, replied or gave an LGTM (act.Participants). Like
// author, a value that names no user is compared with the ULIDs as given.
func (q reviewListQuery) matchesInvolves(rv *store.Review, act store.OpActivity) bool {
	who := q.involvesULID
	if who == "" {
		who = q.involves
	}
	return rv.AuthorULID == who || reviewpolicy.IsPRAuthor(rv, q.involvesGitHubID, q.involvesGitHubLogin) ||
		q.requests(rv, q.involves, q.involvesULID) || slices.Contains(act.Participants, who)
}

// filterKey fingerprints the filters that decide which reviews a walk
// lists, and its order, so a cursor cannot be carried to another walk.
// The default order adds nothing, so a cursor issued before sort existed
// still continues its walk.
func (q reviewListQuery) filterKey() string {
	parts := []string{q.branch, q.status, q.author, q.reviewer}
	if q.sort == reviewListSortActivity {
		parts = append(parts, "\x01sort="+q.sort)
	}
	if q.involves != "" {
		parts = append(parts, "\x01involves="+q.involves)
	}
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:8])
}
