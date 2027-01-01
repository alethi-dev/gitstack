package httpapi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/hooks/unixsock"
	"github.com/alethi-dev/gitstack/internal/server/readygate"
)

// healthUnavailableReason is the only failure detail the unauthenticated
// health endpoint ever returns. Raw driver errors and filesystem/socket
// paths stay in the structured server log (and the authenticated
// /api/v1/admin/status surface) — the public probe is anonymous, so it must
// not leak internal layout.
const healthUnavailableReason = "component unavailable"

// healthPath is the public health check and readyPath the ready check, the
// routes the ready gate lets through while it is closed.
const (
	healthPath = "/api/v1/health"
	readyPath  = "/api/v1/ready"
)

// WithReadyGate wires the server's ready gate, which the health check
// reports.
func (s *Server) WithReadyGate(g *readygate.Gate) { s.ready = g }

// handleReady is the ready check, the one a platform's deploy waits on
// before it moves traffic to a new server (the Railway service's health
// check path).
// It answers 503 while the ready gate is closed or its warm-ups (the repo
// caches' first fill) are running, so the old server keeps serving
// meanwhile, and then answers as the health check does. The health check
// answers 200 through a closed gate, so a platform that restarts on a
// failing probe does not restart a server waiting on its database; the
// ready check is for the deploy, where a 503 keeps the old server up.
func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	if s.ready != nil {
		if st := s.ready.Status(); !st.Ready || !st.Warm {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"version": buildinfo.Version, "app": readyApp(st), "error": "not ready"})
			return
		}
	}
	s.handleHealth(w, r)
}

// readyApp is the ready gate's part of the health and ready checks: whether
// it is open and warm and since when, plus the boot step it waits on while
// closed or the warm-up running while open.
func readyApp(st readygate.Status) map[string]any {
	app := map[string]any{"ready": st.Ready, "warm": st.Warm, "since": st.Since.UTC().Format(time.RFC3339)}
	if !st.Ready {
		app["waiting_on"] = st.WaitingOn
	} else if st.Warming != "" {
		app["warming"] = st.Warming
	}
	return app
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	// Whether this request came through a proxy the server trusts (a
	// listed peer, or the Cloudflare origin secret matched), so the server
	// reads real client IPs from it. The deploy tooling asks production
	// through its public URL and refuses to deploy on false (proddeploy).
	// A yes or no about the asking request alone: no secret, digest, proxy
	// list or address, and a guess at the secret is no more use than the
	// rate limits already made it.
	out := map[string]any{"version": buildinfo.Version, "via_trusted_proxy": clientip.Current().ViaTrustedProxy(r)}
	healthy := true
	// The ready gate (When Postgres is down): while it is closed every other
	// request gets a 503, and this check still answers 200 so the platform
	// keeps the server rather than restart it into the same wait. It says
	// which boot step the gate waits on and since when; the step's error
	// stays in the log, since this probe is public. The database is
	// not probed while the gate waits on it.
	gateClosed := false
	if s.ready != nil {
		st := s.ready.Status()
		gateClosed = !st.Ready
		out["app"] = readyApp(st)
	}
	// Probe the data layer, not just liveness: a mounted-but-broken volume or
	// a locked/corrupt DB is the most likely production failure, and a bare 200
	// would keep the platform from restarting a functionally dead server.
	// Every configured component is probed (no short-circuit) so a degraded
	// response still reports the full component map.
	if s.sqlDB != nil && gateClosed {
		out["db"] = "waiting"
	} else if s.sqlDB != nil {
		if err := s.sqlDB.PingContext(r.Context()); err != nil {
			log.ErrorContext(r.Context(), "health: db ping failed", "err", err)
			out["db"] = "down"
			healthy = false
		} else {
			out["db"] = "ok"
		}
	}
	// What a build must know of to serve every repo here. The deploy tooling
	// refuses a rollback to one from before history rewrites when it is true.
	if s.rewrites != nil && !gateClosed {
		if any, err := s.rewrites.AnyRewritten(r.Context()); err != nil {
			log.WarnContext(r.Context(), "health: ask whether a repo was rewritten", "err", err)
		} else {
			out["rewritten_repos"] = any
		}
	}
	if s.cfg != nil && s.cfg.RepoRoot != "" {
		if fi, err := os.Stat(s.cfg.RepoRoot); err != nil || !fi.IsDir() {
			if err == nil {
				err = errors.New("repo root is not a directory")
			}
			log.ErrorContext(r.Context(), "health: repo root probe failed",
				"repo_root", s.cfg.RepoRoot, "err", err)
			out["repos"] = "down"
			healthy = false
		} else {
			out["repos"] = "ok"
		}
	}
	if s.cfg != nil && s.cfg.Socket != "" {
		if err := probeHookSocket(r.Context(), s.cfg.Socket); err != nil {
			log.ErrorContext(r.Context(), "health: hook socket probe failed",
				"hook_socket", s.cfg.Socket, "err", err)
			out["hooks"] = "down"
			healthy = false
		} else {
			out["hooks"] = "ok"
		}
	}
	// The cache disk's usage: reported on the public probe so an
	// external uptime check or platform alert can fire BEFORE it fills. Bare
	// numbers only, no paths. "low" means the free-space low-water
	// mark tripped and writes are refused; it deliberately does NOT flip the
	// probe to 503, because the server still serves every read and a
	// platform restart cannot free disk space.
	if total, free, err := s.disk.stats(); err == nil && total > 0 {
		out["disk_total_bytes"] = total
		out["disk_free_bytes"] = free
		out["disk_used_pct"] = math.Round(float64(total-free)/float64(total)*1000) / 10
		if s.storageWritable() {
			out["disk"] = "ok"
		} else {
			out["disk"] = "low"
		}
	}
	if !healthy {
		out["error"] = healthUnavailableReason
		writeJSON(w, http.StatusServiceUnavailable, out)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func probeHookSocket(ctx context.Context, socket string) error {
	if !unixsock.Fits(socket) {
		info, err := os.Stat(socket)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("socket path exists but is not a socket")
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return err
	}
	return conn.Close()
}
