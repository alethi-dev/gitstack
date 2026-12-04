package server

import (
	"github.com/alethi-dev/gitstack/ui/views"
)

// dashboardQueueReasonName maps a reason to its view constant.
var dashboardQueueReasonName = map[queueReason]string{
	reasonLand:         views.DashboardQueueLand,
	reasonFail:         views.DashboardQueueFail,
	reasonUncovered:    views.DashboardQueueUncovered,
	reasonRequested:    views.DashboardQueueRequested,
	reasonUpdated:      views.DashboardQueueUpdated,
	reasonContribution: views.DashboardQueueContribution,
	reasonUnreviewed:   views.DashboardQueueUnreviewed,
}

// dashboardNeutralTint marks a namespace outside the viewer's own and member
// orgs (a repo shared with them by grant).
const dashboardNeutralTint = -1
