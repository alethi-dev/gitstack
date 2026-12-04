package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
)

// Operator tooling for money (#189): "what does GitStack think, does it
// match Stripe, and where do I click in Stripe to act". Money mutations
// themselves (refunds, comps, cancellations) never happen here -- they
// happen in the Stripe dashboard, or via `gsadmin plan set` for comps.

// adminBillingEventsDefaultLimit and adminBillingEventsMaxLimit bound
// GET /admin/billing/events' ?limit= query parameter.
const (
	adminBillingEventsDefaultLimit = 50
	adminBillingEventsMaxLimit     = 500
)

// adminBillingSubscription is the wire shape of a namespace's Stripe
// subscription in the admin billing payload. Zero-valued (all empty
// strings, quantity 0) when the namespace has no subscription row.
type adminBillingSubscription struct {
	ID               string `json:"id"`
	Status           string `json:"status"`
	Quantity         int    `json:"quantity"`
	PriceID          string `json:"price_id"`
	CurrentPeriodEnd string `json:"current_period_end"`
	GraceUntil       string `json:"grace_until"`
}

// adminBillingEffective is the resolver's view of a namespace's plan state,
// mirroring billing.Effective plus the NamespaceWritable verdict.
type adminBillingEffective struct {
	Tier     string `json:"tier"`
	InGrace  bool   `json:"in_grace"`
	ReadOnly bool   `json:"read_only"`
}

// adminBillingResponse is GET /admin/namespaces/{ns}/billing's payload: what
// GitStack thinks a namespace's billing state is, and a deep link to look at
// (never mutate) the same state in Stripe.
type adminBillingResponse struct {
	Namespace    string                   `json:"namespace"`
	OwnerKind    string                   `json:"owner_kind"`
	Tier         string                   `json:"tier"`
	ManagedBy    string                   `json:"managed_by"`
	CustomerID   string                   `json:"customer_id,omitempty"`
	DashboardURL string                   `json:"dashboard_url,omitempty"`
	Subscription adminBillingSubscription `json:"subscription"`
	SeatsCurrent int                      `json:"seats_current"`
	Effective    adminBillingEffective    `json:"effective"`
}

// handleAdminGetBilling serves GET /admin/namespaces/{ns}/billing: what
// GitStack thinks (tier, managed_by, seats, effective state) plus what
// Stripe knows about this namespace's customer/subscription, if any. Never
// calls Stripe -- everything here is a local read.
func (s *Server) handleAdminGetBilling(w http.ResponseWriter, r *http.Request) {
	if s.plans == nil {
		writeErr(w, http.StatusServiceUnavailable, "plans_disabled", "")
		return
	}
	ns := chi.URLParam(r, "ns")
	if ns == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "namespace required")
		return
	}
	ctx := r.Context()
	owner, ok := s.resolvePlanOwner(w, r, ns)
	if !ok {
		return
	}
	tier, managedBy, _, err := s.plans.Info(ctx, owner.Handle)
	if err != nil {
		writeInternalErr(r.Context(), w, "plan_info", err)
		return
	}

	seats, err := s.seatsForOwner(ctx, owner)
	if err != nil {
		log.ErrorContext(ctx, "admin billing: count org members", "ns", ns, "err", err)
	}
	resp := adminBillingResponse{
		Namespace:    ns,
		OwnerKind:    owner.Kind,
		Tier:         string(tier),
		ManagedBy:    managedBy,
		SeatsCurrent: seats,
	}

	if s.billingStore != nil {
		if cust, err := s.billingStore.CustomerByNamespace(ctx, owner.Handle); err != nil {
			log.ErrorContext(ctx, "admin billing: customer lookup", "ns", ns, "err", err)
		} else if cust != nil {
			resp.CustomerID = cust.StripeCustomerID
			resp.DashboardURL = billing.DashboardCustomerURL(cust.StripeCustomerID, s.billing.TestMode())
		}
		if sub, err := s.billingStore.SubscriptionByNamespace(ctx, owner.Handle); err != nil {
			log.ErrorContext(ctx, "admin billing: subscription lookup", "ns", ns, "err", err)
		} else if sub != nil {
			resp.Subscription = adminBillingSubscription{
				ID:               sub.ID,
				Status:           sub.Status,
				Quantity:         sub.Quantity,
				PriceID:          sub.PriceID,
				CurrentPeriodEnd: formatAdminBillingTime(sub.CurrentPeriodEnd),
				GraceUntil:       formatAdminBillingTime(sub.GraceUntil),
			}
		}
	}

	effTier := tier
	inGrace := false
	if s.resolver != nil {
		eff := s.resolver.Effective(ctx, owner.Handle)
		effTier = eff.Tier
		inGrace = eff.InGrace
	}
	resp.Effective = adminBillingEffective{
		Tier:     string(effTier),
		InGrace:  inGrace,
		ReadOnly: !s.NamespaceWritable(ctx, owner.Handle),
	}

	writeJSON(w, http.StatusOK, resp)
}

// seatsForOwner is the namespace's current member count: a seat is a
// distinct org member, and a personal namespace is one seat -- same
// convention as BillingState (billing_portal.go). Surfaces CountByOrg's
// error (#203) rather than folding a read failure into a display 0; the
// caller logs and degrades, this being a diagnostic read, not a billing
// write.
func (s *Server) seatsForOwner(ctx context.Context, owner plans.Owner) (int, error) {
	if owner.Kind == "org" && s.orgMembers != nil {
		return s.orgMembers.CountByOrg(ctx, owner.Handle)
	}
	return 1, nil
}

// formatAdminBillingTime renders a time.Time the way the billing store
// persists it (RFC3339, empty string for the zero value) -- billing.Store
// keeps its own formatTime/parseTime pair unexported, so this is a small,
// deliberate duplication rather than widening that package's public surface
// for one call site.
func formatAdminBillingTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// adminBillingEvent is one billing_events row as exposed to admins: the
// payload is omitted by default (it can carry customer emails) and included
// only with ?payload=1.
type adminBillingEvent struct {
	ID          string          `json:"id"`
	Type        string          `json:"type"`
	ReceivedAt  string          `json:"received_at"`
	ProcessedAt string          `json:"processed_at"`
	Error       string          `json:"error"`
	Payload     json.RawMessage `json:"payload,omitempty"`
}

// handleAdminBillingEvents serves GET /admin/billing/events: recent Stripe
// webhook deliveries, newest first. ?limit= caps the result (default 50, max
// 500); ?payload=1 includes the raw event JSON, which is withheld by
// default because it can carry customer emails.
func (s *Server) handleAdminBillingEvents(w http.ResponseWriter, r *http.Request) {
	if s.billingStore == nil {
		writeErr(w, http.StatusServiceUnavailable, "billing_disabled", "")
		return
	}
	limit, err := parseAdminLimit(r.URL.Query().Get("limit"), adminBillingEventsDefaultLimit, adminBillingEventsMaxLimit)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_limit", err.Error())
		return
	}
	includePayload := r.URL.Query().Get("payload") == "1"

	rows, err := s.billingStore.RecentEvents(r.Context(), limit)
	if err != nil {
		writeInternalErr(r.Context(), w, "billing_events", err)
		return
	}
	events := make([]adminBillingEvent, 0, len(rows))
	for _, row := range rows {
		e := adminBillingEvent{
			ID:          row.StripeEventID,
			Type:        row.Type,
			ReceivedAt:  row.ReceivedAt,
			ProcessedAt: row.ProcessedAt,
			Error:       row.Error,
		}
		if includePayload {
			e.Payload = json.RawMessage(row.Payload)
		}
		events = append(events, e)
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

// adminBillingDrift and adminBillingManualConflict mirror billing.Drift and
// billing.ManualConflict for the wire response.
type adminBillingDrift struct {
	Namespace    string `json:"namespace"`
	Subscription string `json:"subscription"`
	Field        string `json:"field"`
	Local        string `json:"local"`
	Stripe       string `json:"stripe"`
}

type adminBillingManualConflict struct {
	Namespace string `json:"namespace"`
	Note      string `json:"note"`
}

// adminBillingReconcileResponse is POST /admin/billing/reconcile's payload.
type adminBillingReconcileResponse struct {
	Checked         int                          `json:"checked"`
	Drift           []adminBillingDrift          `json:"drift"`
	ManualConflicts []adminBillingManualConflict `json:"manual_conflicts"`
	Fixed           int                          `json:"fixed"`
}

// handleAdminBillingReconcile serves POST /admin/billing/reconcile: the
// safety net for missed webhooks. Diffs every locally stored subscription
// against Stripe's live view; with {"fix": true} it corrects local state and
// re-asserts the plan through the same logic the webhook uses (never a
// manual grant, never a write to Stripe itself). Read-only (fix omitted or
// false) is always safe to run.
func (s *Server) handleAdminBillingReconcile(w http.ResponseWriter, r *http.Request) {
	if s.plans == nil || s.billingStore == nil || s.billing == nil || !s.billing.Enabled() {
		writeErr(w, http.StatusServiceUnavailable, "billing_disabled", "")
		return
	}
	var req struct {
		Fix bool `json:"fix"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, http.StatusBadRequest, "bad_request", "invalid body")
			return
		}
	}

	ctx := r.Context()
	fetch := s.billingSubscriptionFetch
	if fetch == nil {
		fetch = s.billing.GetSubscription
	}
	rc := billing.NewReconciler(s.billingStore, s.plans, s.billingApplier, fetch)
	report, err := rc.Run(ctx, req.Fix)
	if err != nil {
		writeInternalErr(r.Context(), w, "billing_reconcile", err)
		return
	}

	s.recordAudit(ctx, "billing.reconcile", "server", "", map[string]any{
		"fix": req.Fix, "drift": len(report.Drift), "fixed": report.Fixed,
	})

	resp := adminBillingReconcileResponse{Checked: report.Checked, Fixed: report.Fixed}
	for _, d := range report.Drift {
		resp.Drift = append(resp.Drift, adminBillingDrift{
			Namespace: d.Namespace, Subscription: d.Subscription, Field: d.Field, Local: d.Local, Stripe: d.Stripe,
		})
	}
	for _, c := range report.ManualConflicts {
		resp.ManualConflicts = append(resp.ManualConflicts, adminBillingManualConflict{Namespace: c.Namespace, Note: c.Note})
	}
	writeJSON(w, http.StatusOK, resp)
}
