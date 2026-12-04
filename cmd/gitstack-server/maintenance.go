package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/config"
)

// Maintenance mode (docs/design/2026-10-20-review-data-in-postgres.md,
// Cutover, "Restore and rollback"): the production image's entrypoint
// always runs serve, so a changed start command cannot stop the server.
// GITSTACK_MAINTENANCE=1 makes serve idle instead, so `railway ssh` reaches
// a container where nothing allocates a review or push number while an
// operator runs gitstack-server reviews raise-counters.

// maintenanceEnv is the variable that makes serve idle.
const maintenanceEnv = "GITSTACK_MAINTENANCE"

// maintenanceMode reports whether GITSTACK_MAINTENANCE asks serve to idle:
// "1" or "true". Anything else non-empty is an error, so a typo never
// starts a server that serves.
func maintenanceMode() (bool, error) {
	switch v := strings.TrimSpace(os.Getenv(maintenanceEnv)); strings.ToLower(v) {
	case "":
		return false, nil
	case "1", "true":
		return true, nil
	case "0", "false":
		return false, nil
	default:
		return false, fmt.Errorf("%s=%q: want 1 or unset", maintenanceEnv, v)
	}
}

// maintenanceHandler answers every request while serve idles: the health
// and ready checks (so the platform takes the deploy live and stops the old
// server) say so, everything else is refused.
func maintenanceHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "60")
		if r.URL.Path == "/api/v1/health" || r.URL.Path == "/api/v1/ready" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "maintenance"})
			return
		}
		http.Error(w, "GitStack is down for maintenance; try again shortly.", http.StatusServiceUnavailable)
	})
}

// serveMaintenance is serve with GITSTACK_MAINTENANCE=1: it touches nothing
// (no database, no repo, no job, no hook socket, not even the instance
// lock, which the reviews subcommands take) and answers every request with
// maintenanceHandler until it is stopped, so `railway ssh` reaches a
// container where nothing allocates a review or push number.
func serveMaintenance(ctx context.Context, cfg *config.Config) error {
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	srv := &http.Server{Handler: maintenanceHandler(), ReadHeaderTimeout: 10 * time.Second}
	errCh := make(chan error, 1)
	go func() {
		if err := serveHTTP(srv, ln, cfg.TLS); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	log.Warn(maintenanceEnv+" is set: serving nothing, running no job; every request but the health check is refused", "addr", cfg.Listen)
	select {
	case <-ctx.Done():
	case err := <-errCh:
		return fmt.Errorf("listen: %w", err)
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}
