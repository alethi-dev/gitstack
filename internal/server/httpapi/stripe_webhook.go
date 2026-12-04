package httpapi

import (
	"io"
	"net/http"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
)

// stripeWebhookMaxBody caps the request body read for POST /hooks/stripe.
// Stripe events are far smaller than this (a few KB typically); 1 MiB is
// generous headroom, mirroring webhookMaxBody's role in github_webhook.go.
const stripeWebhookMaxBody = 1 << 20 // 1 MiB

// handleStripeWebhook serves POST /hooks/stripe: the ONLY code path that
// flips a namespace's plan from payment activity. Verifies the delivery's
// signature, persists it to billing_events for idempotency under Stripe's
// retries, and (for a first delivery) applies it via billing.Applier.
//
// Mirrors handleGitHubWebhook's body-limit / signature / response-code
// shape. Unlike GitHub there is no local retry queue here: Stripe retries
// failed deliveries (non-2xx responses) for days on its own, so a processing
// error simply returns 500 and lets Stripe's retry loop cover it.
func (s *Server) handleStripeWebhook(w http.ResponseWriter, r *http.Request) {
	if s.billing == nil || !s.billing.Enabled() || s.billing.WebhookSecret() == "" ||
		s.billingStore == nil || s.billingApplier == nil {
		writeErr(w, http.StatusServiceUnavailable, "stripe_disabled", "")
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, stripeWebhookMaxBody))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "read body")
		return
	}

	event, err := s.billing.VerifyWebhook(body, r.Header.Get("Stripe-Signature"))
	if err != nil {
		writeErr(w, http.StatusUnauthorized, "bad_signature", "")
		return
	}

	ctx := r.Context()
	inserted, err := s.billingStore.InsertEvent(ctx, event.ID, string(event.Type), body, time.Now().UTC())
	if err != nil {
		writeInternalErr(r.Context(), w, "stripe_webhook_insert", err)
		return
	}
	if !inserted {
		// This event id was already recorded by an earlier delivery. That is
		// only a true no-op replay if that earlier attempt actually
		// succeeded -- InsertEvent's insert/no-insert signal alone can't
		// tell a genuine replay apart from Stripe retrying a delivery whose
		// first processing attempt failed (or crashed before recording a
		// result), so check the recorded outcome before deciding.
		succeeded, err := s.billingStore.EventProcessed(ctx, event.ID)
		if err != nil {
			writeInternalErr(r.Context(), w, "stripe_webhook_lookup", err)
			return
		}
		if succeeded {
			w.WriteHeader(http.StatusOK)
			return
		}
		// Fall through: reprocess. Apply is upsert-shaped throughout
		// (customers, subscriptions, grace, plan writes are all idempotent
		// for a repeated input), so re-running it on a retried failure is
		// safe and is the only way that failure ever gets another attempt.
		//
		// Stripe explicitly allows concurrent/out-of-order duplicate
		// deliveries, so two goroutines can both reach this fallthrough for
		// the same event before either finishes. That is accepted as a rare,
		// non-corrupting race: the audit log may double-record a single
		// logical tier transition (writePlan's SetManaged call is idempotent,
		// but the audit callback beside it is not upsert-shaped). What is
		// guarded against is MarkEventProcessed's failure path clobbering a
		// concurrent success and reopening the reprocessing loop -- see its
		// doc comment in billing/store.go.
	}

	now := time.Now().UTC()
	if applyErr := s.billingApplier.Apply(ctx, event); applyErr != nil {
		log.ErrorContext(ctx, "stripe webhook: apply event failed",
			"event", event.ID, "type", event.Type, "err", applyErr)
		if markErr := s.billingStore.MarkEventProcessed(ctx, event.ID, now, applyErr.Error()); markErr != nil {
			log.ErrorContext(ctx, "stripe webhook: mark event processed (failure) failed", "event", event.ID, "err", markErr)
		}
		// 500 so Stripe retries.
		writeErr(w, http.StatusInternalServerError, "stripe_apply_failed", "")
		return
	}
	if err := s.billingStore.MarkEventProcessed(ctx, event.ID, now, ""); err != nil {
		log.ErrorContext(ctx, "stripe webhook: mark event processed failed", "event", event.ID, "err", err)
	}
	w.WriteHeader(http.StatusOK)
}
