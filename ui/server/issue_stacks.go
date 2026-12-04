package server

import (
	"context"
	"slices"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

// IssueLinkReader is the stacks that name a repo's issues (issues.Service).
type IssueLinkReader interface {
	RepoLinks(ctx context.Context, repoID string) ([]issues.Link, error)
}

// issueStacks is the IssueStackLinks the server runs with: the stacks
// issue_links says name each of a repo's issues, each shown by one of its
// reviews.
type issueStacks struct {
	repos   repoGetter
	links   IssueLinkReader
	reviews reviewLister
	now     func() time.Time
}

type repoGetter interface {
	Get(ctx context.Context, ns, name string) (*registry.Repo, bool)
}

// NewIssueStacks reads which stacks name a repo's issues from the issue
// links its pushes wrote (an issues.Service), and the stacks' reviews from
// the git side (a gitserver.ReviewReads).
func NewIssueStacks(repos repoGetter, links IssueLinkReader, reviews reviewLister) IssueStackLinks {
	return issueStacks{repos: repos, links: links, reviews: reviews, now: time.Now}
}

// IssueStacks is, for each issue a stack names (keyed by issueLinkKey),
// the stack shown by one review: an open stack by its lowest open review
// (it closes the issue when it lands), a landed one by its last landed
// review. A stack abandoned wholesale names nothing. When several stacks
// name one issue, an open stack wins over a landed one, and the newer
// link over an older.
func (s issueStacks) IssueStacks(ctx context.Context, ns, name string) (map[string]views.IssueLinkedReview, error) {
	out := map[string]views.IssueLinkedReview{}
	rec, ok := s.repos.Get(ctx, ns, name)
	if !ok {
		return out, nil
	}
	links, err := s.links.RepoLinks(ctx, rec.ID)
	if err != nil {
		return nil, err
	}
	var branches []string
	for _, l := range links {
		if !slices.Contains(branches, l.Branch) {
			branches = append(branches, l.Branch)
		}
	}
	if len(links) == 0 {
		return out, nil
	}
	recs, err := s.reviews.ListReviews(ctx, rec.RepoID(), store.Filter{Repo: rec.QualifiedName(), Branches: branches, NoPatchsets: true})
	if err != nil {
		return nil, err
	}
	byBranch := map[string][]store.Review{}
	for _, r := range recs {
		byBranch[r.Review.BranchName] = append(byBranch[r.Review.BranchName], r.Review)
	}
	// Links come oldest first, so a later one replaces an earlier.
	for _, l := range links {
		shown, ok := s.linkedReview(ns, name, issues.StackOf(l, byBranch[l.Branch]))
		if !ok {
			continue
		}
		k := issueLinkKey(l.IntegrationID, l.Key)
		if prev, had := out[k]; had && !prev.Landed && shown.Landed {
			continue
		}
		out[k] = shown
	}
	return out, nil
}

// linkedReview is how a stack shows on its issue; false when nothing of
// it is open or landed.
func (s issueStacks) linkedReview(ns, name string, st issues.LinkedStack) (views.IssueLinkedReview, bool) {
	v := views.IssueLinkedReview{Branch: st.Branch, ReviewID: st.ReviewID, Title: st.Title, URL: "/" + ns + "/" + name + "/reviews/" + st.ReviewID}
	switch st.State {
	case issues.StackOpen:
		v.Note = "closes when the stack lands"
		return v, true
	case issues.StackLanded:
		v.Landed = true
		if t, ok := issueTime(st.LandedAt); ok {
			v.Note = "landed " + issueDay(t, s.now())
		} else {
			v.Note = "landed"
		}
		if st.ClosedAt != "" {
			v.Note += ", closed this issue"
		}
		return v, true
	}
	return views.IssueLinkedReview{}, false
}

// issueStackRows is each open stack of branches as the /stacks page shows
// it to viewer: the same evaluation (evaluateDashboardRepo), so an issue's
// stack reads "Needs your review" or "Checks failing" exactly when the
// stacks page says so. A branch with no open stack is absent; a failed
// read gives none.
func (s *Server) issueStackRows(ctx context.Context, viewer *users.User, rec registry.Repo, branches []string) map[string]views.StacksRow {
	out := map[string]views.StacksRow{}
	if len(branches) == 0 {
		return out
	}
	st, ok := s.loadDashboardStates(ctx, viewer, []registry.Repo{rec})[rec.QualifiedName()]
	if !ok {
		return out
	}
	now := time.Now()
	_, evaluated := evaluateDashboardRepo(viewer, st, s.stateHandles(ctx, st), now)
	for _, e := range openStackEntries(evaluated, st.Facts) {
		if slices.Contains(branches, e.Branch) {
			out[e.Branch] = stacksRow(e, rec.Namespace, rec.Name, now)
		}
	}
	return out
}

// attachIssueStacks gives each row whose open stack the server could
// evaluate (issuePageDeps.StackRows) that stack's /stacks row, in one
// evaluation for the page.
func attachIssueStacks(ctx context.Context, d issuePageDeps, rows []views.IssueRow) {
	if d.StackRows == nil {
		return
	}
	var branches []string
	for _, r := range rows {
		if r.Link != nil && !r.Link.Landed && !slices.Contains(branches, r.Link.Branch) {
			branches = append(branches, r.Link.Branch)
		}
	}
	if len(branches) == 0 {
		return
	}
	stacks := d.StackRows(ctx, branches)
	for i := range rows {
		l := rows[i].Link
		if l == nil || l.Landed {
			continue
		}
		if st, ok := stacks[l.Branch]; ok {
			link := *l
			link.Stack = &st
			rows[i].Link = &link
		}
	}
}
