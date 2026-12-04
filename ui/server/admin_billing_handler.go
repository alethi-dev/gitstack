package server

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/adminhealth"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/ui/views"
)

// handleAdminBilling serves GET /admin/billing: who pays through Stripe,
// who is past due, and who an admin comped. Read only; plan changes stay
// in gsadmin. A server with billing off has no billing page, so it 404s
// as it does for a non-admin.
func (s *Server) handleAdminBilling(w http.ResponseWriter, r *http.Request) {
	if s.opts.AdminBillingList == nil {
		s.renderNotFound(w, r)
		return
	}
	_, csrf, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	data := views.AdminBillingData{Unavailable: true}
	if list, err := s.opts.AdminBillingList(ctx); err != nil {
		log.ErrorContext(ctx, "admin billing: list", "err", err)
	} else {
		data = adminBillingData(list, time.Now())
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.AdminBillingPage(s.adminPageHeader(r, csrf), data).Render(ctx, w)
}

// adminBillingData is the billing page's view of the list. A nil list
// (no billing stores) lists nothing.
func adminBillingData(list *adminstate.BillingList, now time.Time) views.AdminBillingData {
	var d views.AdminBillingData
	if list == nil {
		return d
	}
	for _, p := range list.PastDue {
		d.PastDue = append(d.PastDue, views.AdminBillingPastDue{
			Namespace: p.Namespace,
			Org:       p.Org,
			Sub:       adminBillingPastDueSub(p, now),
			StripeURL: p.StripeURL,
		})
	}
	for _, p := range list.Paying {
		row := views.AdminBillingPaying{
			Namespace:   p.Namespace,
			Org:         p.Org,
			Tier:        p.Tier,
			Seats:       adminBillingSeats(p),
			Status:      p.Status,
			StatusLabel: strings.ReplaceAll(p.Status, "_", " "),
			Renews:      "-",
			StripeURL:   p.StripeURL,
		}
		if !p.PeriodEnd.IsZero() {
			row.Renews = adminGraceDate(p.PeriodEnd, now)
			row.RenewsTitle = p.PeriodEnd.UTC().Format("January 2, 2006")
		}
		d.Paying = append(d.Paying, row)
	}
	for _, c := range list.Comped {
		d.Comped = append(d.Comped, views.AdminBillingComped{Namespace: c.Namespace, Org: c.Org, Tier: c.Tier})
	}
	d.PastDueAside = fmt.Sprintf("%d past due", len(d.PastDue))
	d.PayingAside = fmt.Sprintf("%d paying", len(d.Paying))
	d.CompedAside = fmt.Sprintf("%d comped", len(d.Comped))
	return d
}

// adminBillingPastDueSub is a past-due row's line: the plan, the seats it
// pays for and when its grace ends ("Pro, 4 seats. Grace ends Dec 6.").
func adminBillingPastDueSub(p adminstate.PayingNamespace, now time.Time) string {
	plan := views.PlanTierLabel(p.Tier)
	if p.Seats > 0 {
		plan += ", " + pluralCount(p.Seats, "seat", "seats")
	}
	if p.GraceEnds.IsZero() {
		return plan + "."
	}
	return plan + ". Grace ends " + adminGraceDate(p.GraceEnds, now) + "."
}

// adminBillingSeats is the Paying table's seats cell: used of paid, the
// paid count alone when the members could not be counted.
func adminBillingSeats(p adminstate.PayingNamespace) string {
	switch {
	case p.Seats > 0 && p.SeatsUsed > 0:
		return fmt.Sprintf("%d of %d", p.SeatsUsed, p.Seats)
	case p.Seats > 0:
		return fmt.Sprint(p.Seats)
	default:
		return "-"
	}
}

// adminRailWithBilling adds the Billing item to the rail, after Repos,
// when billing is on. Its line comes from the health snapshot's billing
// facts, never the billing list, so every admin page stays cheap.
func (s *Server) adminRailWithBilling(rail []views.SettingsRailItem, b *adminhealth.Billing) []views.SettingsRailItem {
	if s.opts.AdminBillingList == nil {
		return rail
	}
	item := views.SettingsRailItem{Key: "billing", Label: "Billing", Href: "/admin/billing", Tone: views.ToneGray}
	item = railLine(item, railWords("Status unavailable"))
	if b != nil {
		item = railLine(item, railWords("all current"))
		if n := len(b.PastDue); n > 0 {
			item.Tone = views.ToneRed
			item = railLine(item, railNum(n), railWords("past due"))
		}
		item.Count = strconv.Itoa(b.Paying)
	}
	at := slices.IndexFunc(rail, func(it views.SettingsRailItem) bool { return it.Key == "repos" }) + 1
	if at == 0 {
		at = len(rail)
	}
	return slices.Insert(rail, at, item)
}
