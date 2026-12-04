package server

import (
	"net/http"
	"strconv"

	"github.com/alethi-dev/gitstack/ui/views"
)

// The dashboard's one table shows the repositories or the reviews. Every
// link the page builds names its view, so a URL means the same for anyone;
// a bare namespace URL opens Repositories.

// dashboardViewOf picks the view for r: the URL's view, else Repositories.
// A product tour link with no view opens Reviews, where its first steps
// point.
func dashboardViewOf(r *http.Request) string {
	q := r.URL.Query()
	switch v := q.Get("view"); v {
	case views.DashboardViewRepos, views.DashboardViewReviews:
		return v
	}
	if q.Get("tour") != "" {
		return views.DashboardViewReviews
	}
	return views.DashboardViewRepos
}

// dashboardSwitch is the table heading for the page at base: each view's
// default state, with the repo count and what needs the viewer.
func dashboardSwitch(base, view string, repos views.DashboardRepoList, reviews views.DashboardReviewList) views.DashboardViewSwitch {
	return views.DashboardViewSwitch{
		View:        view,
		RepoCount:   repos.RepoCount,
		ReviewCount: dashboardNeedsYou(reviews),
		ReposURL: dashboardListURL(base, dashboardRepoQuery{
			Scope: views.DashboardScopeAll, Page: 1, Sort: views.DashboardSortPush, View: views.DashboardViewRepos,
		}),
		ReviewsURL: dashboardReviewsURL(base, dashboardReviewQuery{}),
	}
}

// writeDashboardTable answers a view switch: the table section, plus the
// side column's view-dependent part out of band.
func writeDashboardTable(w http.ResponseWriter, r *http.Request, t views.DashboardTable) {
	_ = views.DashboardTableSection(t).Render(r.Context(), w)
	_ = views.DashboardSideView(t, true).Render(r.Context(), w)
}

// dashboardNeedsYou is the Needs you chip's count: the stacks with
// something waiting on the viewer.
func dashboardNeedsYou(l views.DashboardReviewList) int {
	for _, f := range l.Filters {
		if f.Key == views.DashboardReviewsNeedsYou {
			return f.Count
		}
	}
	return 0
}

// dashboardTarget is the element an htmx navigation swaps, "" for a full
// page (including htmx's history restore, which names no target).
func dashboardTarget(r *http.Request) string {
	if r.Header.Get("HX-Request") != "true" {
		return ""
	}
	return r.Header.Get("HX-Target")
}

// writeDashboardReviews answers a Reviews navigation. The toolbar form
// submits every field, defaults included; the address bar gets the view's
// short URL instead. Chip and pager links are already short and push a
// history entry, which the header would turn into a replace.
func writeDashboardReviews(w http.ResponseWriter, r *http.Request, l views.DashboardReviewList) {
	canonical := dashboardReviewsURL(l.BaseURL, dashboardReviewQuery{Filter: l.Filter, Query: l.Query, Sort: l.Sort, Page: l.Page})
	if r.URL.Path+"?"+r.URL.Query().Encode() != canonical {
		w.Header().Set("HX-Replace-Url", canonical)
	}
	_ = views.DashboardReviewsFragment(l).Render(r.Context(), w)
}

// dashboardPageSize is how many rows rowPx tall fit the height the viewer's
// window last had for the table (views.DashboardFitCookie, which
// dashboard-fit.js keeps current), within the page size bounds. Without
// the cookie it is the minimum.
func dashboardPageSize(r *http.Request, rowPx int) int {
	c, err := r.Cookie(views.DashboardFitCookie)
	if err != nil {
		return views.DashboardMinPageSize
	}
	px, err := strconv.Atoi(c.Value)
	if err != nil {
		return views.DashboardMinPageSize
	}
	return pageSizeOr(px / rowPx)
}

// pageSizeOr clamps n into the page size bounds; 0 (unset) is the minimum.
func pageSizeOr(n int) int {
	return min(max(n, views.DashboardMinPageSize), views.DashboardMaxPageSize)
}
