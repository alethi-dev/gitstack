package server

import (
	"net/http"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/activity"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// contributionCollapsedCookie is the island's record of the viewer's
// choice: "1" folded, "0" unfolded. The island writes it both ways.
const contributionCollapsedCookie = "gs_contrib_collapsed"

// contributionCollapsed reports whether the chart renders folded: always,
// unless the viewer unfolded it ("0"). A viewer who never chose sees it
// folded.
func contributionCollapsed(r *http.Request) bool {
	c, err := r.Cookie(contributionCollapsedCookie)
	return err != nil || c.Value != "0"
}

// contributionChartWidget is the island's name in the vite manifest.
const contributionChartWidget = "contribution-chart"

// contributionChart is owner's contribution chart as viewer (nil for an
// anonymous visitor) sees it, or nil when there is none to show: the
// rollup is not wired, the island is not built, or the rollup cannot be
// read. all is every repo on the server, the list the namespace home
// already loaded, and resolves the rows' repo ids: a repo that no longer
// exists or that viewer cannot read adds nothing.
//
// One indexed query, one CanRead per distinct repo, no git reads. Each
// day carries the commit count Commits mode draws as its sixth entry.
func (s *Server) contributionChart(r *http.Request, owner, viewer *users.User, all []registry.Repo) *views.ContributionChart {
	ctx := r.Context()
	if s.opts.Activity == nil || owner == nil {
		return nil
	}
	src := s.builtWidgetSrc(contributionChartWidget)
	if src == "" {
		return nil
	}
	zone, loc, err := s.opts.Activity.Zone(ctx, owner.ULID)
	if err != nil {
		log.WarnContext(ctx, "contribution chart: owner zone", "user", owner.Handle, "err", err)
		return nil
	}
	mode, err := s.opts.Activity.ChartMode(ctx, owner.ULID)
	if err != nil {
		log.WarnContext(ctx, "contribution chart: owner mode", "user", owner.Handle, "err", err)
		return nil
	}
	now := time.Now()
	// Read from the five-year floor, not the window's start: the window
	// reaches back to the owner's first commit, which only the rows know.
	rows, err := s.opts.Activity.Days(ctx, owner.ULID, activity.Floor(now, loc))
	if err != nil {
		log.WarnContext(ctx, "contribution chart: read", "user", owner.Handle, "err", err)
		return nil
	}
	var byID map[string]*registry.Repo
	canRead := map[string]bool{}
	readable := func(id string) bool {
		if ok, seen := canRead[id]; seen {
			return ok
		}
		if byID == nil {
			byID = make(map[string]*registry.Repo, len(all))
			for i := range all {
				byID[all[i].ID] = &all[i]
			}
		}
		rec, ok := byID[id]
		canRead[id] = ok && authz.CanRead(viewer, rec)
		return canRead[id]
	}
	joined, _ := time.Parse(time.RFC3339, owner.CreatedAt)
	start, today, joinedDate := activity.Window(now, loc, joined, activity.FirstCommitDay(rows, readable))
	self := viewer != nil && viewer.ULID == owner.ULID
	props := views.ContributionChartProps{
		Handle:   owner.Handle,
		Self:     self,
		Start:    start.String(),
		Today:    today.String(),
		Joined:   joinedDate.String(),
		Days:     activity.BuildDays(rows, start, today, readable),
		Mode:     mode,
		TimeZone: zone,
		// The island keeps the viewer's fold in a cookie; rendering that
		// state first keeps the page from jumping when it mounts.
		Collapsed: contributionCollapsed(r),
	}
	if self {
		props.TimeZoneURL = activity.TimeZoneURL
	}
	boot := s.bootstrapSrc()
	return &views.ContributionChart{Src: src, BootstrapSrc: boot, Preloads: s.modulePreloads(boot, src), Props: props}
}
