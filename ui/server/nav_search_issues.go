package server

import (
	"context"
	"net/url"

	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// navSearchIssueMax caps the bar's Issues group.
const navSearchIssueMax = 5

// navSearchIssueRepos caps how many repos a search from a page with no
// repo looks for issues in.
const navSearchIssueRepos = 8

// navSearchIssues is the bar's Issues group and its New issue action for
// a query: the issues whose title holds it, or that a reference in it
// names ("I12"), from the page's repo, and from a page with no repo (or
// under Everywhere) the repos the viewer works in. Each repo shows only
// the trackers its issues list shows the viewer (visibleIssueSources), so
// the bar never finds an issue the list would hide. The action files a
// new issue in the page's repo, titled with the query, where the viewer
// may file one.
func (s *Server) navSearchIssues(ctx context.Context, viewer *users.User, p navSearchParams) ([]views.NavSearchIssue, []views.NavSearchAction) {
	if s.opts.IssueTrackers == nil || p.Query == "" || p.Kind != navSearchKindAll {
		return nil, nil
	}
	var recs []registry.Repo
	if p.Repo != nil {
		recs = append(recs, *p.Repo)
	}
	if viewer != nil && (p.Repo == nil || p.Everywhere) {
		for _, rec := range s.navSearchWorkingRepos(ctx, viewer) {
			if len(recs) >= navSearchIssueRepos {
				break
			}
			if (p.Repo == nil || rec.QualifiedName() != p.Repo.QualifiedName()) && authz.CanRead(viewer, &rec) {
				recs = append(recs, rec)
			}
		}
	}
	deps := s.issuePageDeps()
	var rows []views.NavSearchIssue
	var actions []views.NavSearchAction
	for i, rec := range recs {
		v := issueViewerOf(viewer, &rec)
		visible, err := visibleIssueSources(ctx, deps, rec, v)
		if err != nil || len(visible) == 0 {
			continue
		}
		if i == 0 && p.Repo != nil {
			if to := newIssueURL(rec, visible, v); to != "" {
				actions = append(actions, views.NavSearchAction{Label: "New issue in " + rec.QualifiedName(),
					URL: to + "?title=" + url.QueryEscape(p.Query)})
			}
		}
		if len(rows) >= navSearchIssueMax {
			continue
		}
		search := parseIssueSearch(p.Query, issues.NewMap(visible))
		lq := issues.ListQuery{Title: search.Title, Label: search.Label, Refs: search.Refs, OnlyRefs: len(search.Refs) > 0, CanWrite: v.CanWrite}
		page, err := issues.ListSources(ctx, visible, lq)
		if err != nil {
			continue
		}
		for _, it := range page.Items {
			if len(rows) >= navSearchIssueMax {
				break
			}
			ref := it.Source.Ref(it.Issue.Key)
			row := views.NavSearchIssue{Ref: ref, Title: it.Issue.Title, State: string(it.Issue.State), StateReason: it.Issue.Reason,
				Status: issueSuggestState(it.Issue), URL: issues.IssuePath(rec, ref)}
			if p.Repo == nil || p.Everywhere || rec.QualifiedName() != p.Repo.QualifiedName() {
				row.Repo = rec.QualifiedName()
			}
			rows = append(rows, row)
		}
	}
	return rows, actions
}
