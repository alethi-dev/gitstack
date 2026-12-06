package server

import (
	"context"
	"strconv"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// Stack chips for the dashboard repo table: each visible repo's open stacks
// as square status chips, from the same per-stack evaluation the queue uses.

// dashboardStackChips turns a repo's evaluated stacks (already in chip order)
// into its first chips plus the count of the rest.
func dashboardStackChips(ctx context.Context, stacks []stackView) ([]views.DashboardStackChip, int) {
	var chips []views.DashboardStackChip
	for _, st := range stacks {
		if len(chips) == views.DashboardStackChipCap {
			break
		}
		chips = append(chips, views.DashboardStackChip{
			Branch: st.Branch,
			URL:    st.URL,
			Status: st.Status,
			Tooltip: st.Title + " · " + views.DashboardStackLabel(st.Status) + " · " +
				strconv.Itoa(st.LGTMd) + " of " + strconv.Itoa(st.Reviews) + " approved · " + views.StackLabel(ctx, st.Branch),
			Tips: stackTips(st),
		})
	}
	return chips, len(stacks) - len(chips)
}

// stackTips are the tip commits of st's reviews.
func stackTips(st stackView) []string {
	var out []string
	for _, e := range st.Entries {
		if e.TipSHA != "" {
			out = append(out, e.TipSHA)
		}
	}
	return out
}

// attachDashboardStackChips fills list's visible rows with each repo's stack
// chips, from its evaluated stacks in ev.
func attachDashboardStackChips(ctx context.Context, list *views.DashboardRepoList, ev dashboardEvaluation) {
	for i := range list.Rows {
		row := &list.Rows[i]
		name := row.Namespace + "/" + row.Name
		row.Stacks, row.MoreStacks = dashboardStackChips(ctx, ev.Stacks[name])
		if row.MoreStacks > 0 {
			row.MoreURL = views.RepoStacksURL(row.Namespace, row.Name)
		}
	}
}

// dashboardPageRepos picks the registry records behind list's visible rows,
// so a table-only render evaluates just the repos it shows.
func dashboardPageRepos(list views.DashboardRepoList, home []registry.Repo) []registry.Repo {
	visible := map[string]bool{}
	for _, row := range list.Rows {
		visible[row.Namespace+"/"+row.Name] = true
	}
	var out []registry.Repo
	for _, rec := range home {
		if visible[rec.QualifiedName()] {
			out = append(out, rec)
		}
	}
	return out
}

// dashboardTableStacks evaluates only the visible rows' repos and attaches
// their chips and Needs you counts.
func (s *Server) dashboardTableStacks(ctx context.Context, viewer *users.User, list *views.DashboardRepoList, home []registry.Repo) {
	ev := s.evaluateDashboard(ctx, viewer, dashboardPageRepos(*list, home))
	attachDashboardStackChips(ctx, list, ev)
	s.dashboardTableChecks(ctx, list, home)
}
