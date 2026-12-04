package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
)

// handleAdminSetPlan assigns a billing tier to a namespace's plan account: a
// user namespace is billed to the user, and an org namespace carries its own
// plan row under the org handle (it never rides on the org's creator).
// Admin-only. 404s when the namespace is neither a known user nor a known org.
func (s *Server) handleAdminSetPlan(w http.ResponseWriter, r *http.Request) {
	if s.plans == nil {
		writeErr(w, http.StatusServiceUnavailable, "plans_disabled", "")
		return
	}
	ns := chi.URLParam(r, "ns")
	if ns == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "namespace required")
		return
	}
	var req struct {
		Tier string `json:"tier"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "tier required")
		return
	}
	tier := plans.Tier(req.Tier)
	if !tier.Valid() {
		writeErr(w, http.StatusBadRequest, "bad_tier", req.Tier)
		return
	}
	owner, ok := s.resolvePlanOwner(w, r, ns)
	if !ok {
		return
	}
	if err := s.plans.Set(r.Context(), owner.Handle, tier); err != nil {
		writeInternalErr(r.Context(), w, "set_plan", err)
		return
	}
	// The manual plan-write seam: drop the cached API rate budget so a
	// comped (or fraud-frozen) account runs at its new tier on its next
	// request rather than after the cache TTL (#244).
	s.apiEntCache.Invalidate(owner.Handle)
	s.recordAudit(r.Context(), "plan.set", "namespace", owner.Handle, map[string]any{"tier": req.Tier, "namespace": ns})
	writeJSON(w, http.StatusOK, planPayload(ns, owner, tier))
}

// handleAdminClearPlan serves DELETE /admin/namespaces/{ns}/plan: it hands a
// staff-managed namespace back to self-serve by removing its manual
// account_plans row. A manual row at ANY tier (a comp, or a free fraud-freeze)
// makes the Stripe webhook skip the namespace and /buy refuse checkout, so
// this is the only way out of that state short of setting a tier by hand.
// Afterwards the namespace reads free and unmanaged, and a checkout can drive
// it again.
//
// A Stripe-managed row is refused (409 plan_stripe_managed) rather than
// removed: it follows a live subscription, and deleting it would read a
// paying namespace as free until the next webhook or reconcile rewrote it.
// Clearing a namespace with no row at all is an idempotent no-op. Admin-only.
func (s *Server) handleAdminClearPlan(w http.ResponseWriter, r *http.Request) {
	if s.plans == nil {
		writeErr(w, http.StatusServiceUnavailable, "plans_disabled", "")
		return
	}
	ns := chi.URLParam(r, "ns")
	owner, ok := s.resolvePlanOwner(w, r, ns)
	if !ok {
		return
	}
	removed, err := s.plans.ClearManual(r.Context(), owner.Handle)
	if err != nil {
		writeInternalErr(r.Context(), w, "clear_plan", err)
		return
	}
	if !removed {
		_, managedBy, exists, err := s.plans.Info(r.Context(), owner.Handle)
		if err != nil {
			writeInternalErr(r.Context(), w, "get_plan", err)
			return
		}
		if exists && managedBy == plans.ManagedStripe {
			writeErr(w, http.StatusConflict, "plan_stripe_managed", "plan follows a Stripe subscription; nothing to clear")
			return
		}
		writeJSON(w, http.StatusOK, planPayload(ns, owner, plans.TierFree))
		return
	}
	// Same seam as handleAdminSetPlan: a cleared comp stops raising the
	// account's API budget on its next request, not after the cache TTL.
	s.apiEntCache.Invalidate(owner.Handle)
	s.recordAudit(r.Context(), "plan.clear", "namespace", owner.Handle, map[string]any{"namespace": ns})
	writeJSON(w, http.StatusOK, planPayload(ns, owner, plans.TierFree))
}

// handleAdminGetPlan returns a namespace's current tier, read from its own
// plan account (free if no plan row exists). 404s when the namespace is
// neither a known user nor a known org, so an absent account never reads "free".
func (s *Server) handleAdminGetPlan(w http.ResponseWriter, r *http.Request) {
	if s.plans == nil {
		writeErr(w, http.StatusServiceUnavailable, "plans_disabled", "")
		return
	}
	ns := chi.URLParam(r, "ns")
	owner, ok := s.resolvePlanOwner(w, r, ns)
	if !ok {
		return
	}
	tier, err := s.plans.Tier(r.Context(), owner.Handle)
	if err != nil {
		writeInternalErr(r.Context(), w, "get_plan", err)
		return
	}
	writeJSON(w, http.StatusOK, planPayload(ns, owner, tier))
}

// resolvePlanOwner resolves ns to its plan account, writing the 404
// (unknown namespace) or 500 itself and returning false when it cannot.
func (s *Server) resolvePlanOwner(w http.ResponseWriter, r *http.Request, ns string) (plans.Owner, bool) {
	owner, err := s.plans.ResolveOwner(r.Context(), ns)
	if err != nil {
		if errors.Is(err, plans.ErrNamespaceNotFound) {
			writeErr(w, http.StatusNotFound, "namespace_not_found", "no such user or org")
			return plans.Owner{}, false
		}
		writeInternalErr(r.Context(), w, "resolve_owner", err)
		return plans.Owner{}, false
	}
	return owner, true
}

// planPayload is the JSON shape for a namespace's plan: the requested
// namespace, the plan account it resolved to (the user handle, or the org
// handle itself), and the tier billed to that account.
func planPayload(ns string, owner plans.Owner, tier plans.Tier) map[string]string {
	return map[string]string{
		"namespace":  ns,
		"owner":      owner.Handle,
		"owner_kind": owner.Kind,
		"tier":       string(tier),
	}
}
