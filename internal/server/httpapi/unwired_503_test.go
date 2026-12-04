package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
)

// TestUnwiredSubsystemsReturn503 pins that each optional subsystem's handler
// answers 503 with its own error code, rather than panicking on a nil
// dependency, when a server runs without that subsystem wired (no plans
// store, no billing, no webhook queue, no GitHub inbound).
func TestUnwiredSubsystemsReturn503(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		method  string
		path    string
		handler func(s *Server) http.HandlerFunc
		code    string
	}{
		{"admin namespace billing", "GET", "/api/v1/admin/namespaces/acme/billing",
			func(s *Server) http.HandlerFunc { return s.handleAdminGetBilling }, "plans_disabled"},
		{"admin billing events", "GET", "/api/v1/admin/billing/events",
			func(s *Server) http.HandlerFunc { return s.handleAdminBillingEvents }, "billing_disabled"},
		{"admin billing reconcile", "POST", "/api/v1/admin/billing/reconcile",
			func(s *Server) http.HandlerFunc { return s.handleAdminBillingReconcile }, "billing_disabled"},
		{"admin webhook stats", "GET", "/api/v1/admin/webhooks/stats",
			func(s *Server) http.HandlerFunc { return s.handleAdminWebhookStats }, "webhooks_disabled"},
		{"admin repo resync", "POST", "/api/v1/admin/repos/acme/api/resync",
			func(s *Server) http.HandlerFunc { return s.handleAdminRepoResync }, "inbound_disabled"},
		{"stripe webhook", "POST", "/hooks/stripe",
			func(s *Server) http.HandlerFunc { return s.handleStripeWebhook }, "stripe_disabled"},
		{"github webhook", "POST", "/hooks/github",
			func(s *Server) http.HandlerFunc { return s.handleGitHubWebhook }, "github_inbound_disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{cfg: &config.Config{}} // nothing optional wired
			w := httptest.NewRecorder()
			tc.handler(s)(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader("{}")))
			if w.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d; want 503", w.Code)
			}
			var env struct {
				Error struct{ Code string } `json:"error"`
			}
			if err := json.NewDecoder(w.Body).Decode(&env); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if env.Error.Code != tc.code {
				t.Errorf("code = %q; want %s", env.Error.Code, tc.code)
			}
		})
	}
}
