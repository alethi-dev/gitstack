package httpapi

import (
	"io"
	"net/http"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
)

const webhookMaxBody = 5 << 20 // 5 MiB

func (s *Server) handleGitHubWebhook(w http.ResponseWriter, r *http.Request) {
	if s.ghInbound == nil || s.webhookSecret() == "" {
		writeErr(w, http.StatusServiceUnavailable, "github_inbound_disabled", "")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, webhookMaxBody))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "read body")
		return
	}
	event := r.Header.Get("X-GitHub-Event")
	signature := r.Header.Get("X-Hub-Signature-256")

	// Synchronous fallback when no durable queue is wired (tests / minimal
	// setups): verify and apply inline so behavior matches the pre-queue
	// pipeline. The receiver's check-activity hook handles the automerge
	// re-evaluation the handler used to trigger directly.
	if s.webhookQueue == nil {
		status, herr := s.newWebhookReceiver().Handle(r.Context(), event, body, signature)
		if herr != nil {
			code := "webhook_error"
			if status == http.StatusUnauthorized {
				code = "bad_signature"
			}
			writeErr(w, status, code, herr.Error())
			return
		}
		w.WriteHeader(status)
		return
	}

	// Async path: verify cheaply, persist the raw delivery, return 202. The
	// background worker applies it, decoupling GitHub's ~10s delivery timeout
	// from DB and processing latency.
	if !githubinbound.VerifySignature(s.webhookSecret(), body, signature) {
		writeErr(w, http.StatusUnauthorized, "bad_signature", "")
		return
	}
	delivery := r.Header.Get("X-GitHub-Delivery")
	if delivery == "" {
		writeErr(w, http.StatusBadRequest, "missing_delivery_id", "")
		return
	}
	if err := s.webhookQueue.Enqueue(r.Context(), delivery, event, body, time.Now().UnixNano()); err != nil {
		writeErr(w, http.StatusInternalServerError, "enqueue_failed", err.Error())
		return
	}
	s.webhookWorker.Wake()
	w.WriteHeader(http.StatusAccepted)
}
