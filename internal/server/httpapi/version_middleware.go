package httpapi

import (
	"net/http"
	"strings"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/protocol"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
)

// versionGate advertises the server's version and its floor on gs on every
// response and refuses a gs older than minClient with 426 Upgrade Required,
// code client_upgrade_required, and the floor in the body's details as
// "min".
//
//   - The floor applies only to requests that send X-GS-Client-Version,
//     which only the gs CLI does. A request without it (the web UI's own
//     fetches, curl, other API clients) passes through: it
//     is not a gs client, so "upgrade gs" would be the wrong answer. gs
//     has sent the header on every API call since 0.8.1 and on all but a
//     few (repo delete and prune, the handle lookup) since 0.1.0, so an
//     outdated gs still meets the floor on its first ordinary call.
//   - An unparseable version (a "dev" or "devel" build) compares equal to
//     everything via protocol.Compare, so dev builds always pass.
//   - Any version that compares strictly less than minClient is refused.
//     Released gs reads only the status and the headers, never the body's
//     code, so the code's name is free to change.
//
// The gate is mounted on /api/v1 only. Git smart-HTTP (/{ns}/{name}.git)
// is a separate route tree and is never gated: git sends no gs version.
func (s *Server) versionGate(minClient string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(protocol.HeaderServer, buildinfo.Version)
			if s.release != nil {
				if latest := s.release.Latest(); latest != "" {
					w.Header().Set(protocol.HeaderLatestClient, latest)
				}
			}
			if minClient != "" {
				w.Header().Set(protocol.HeaderMinClient, minClient)
				cv := r.Header.Get(protocol.HeaderClient)
				// No header: not a gs client, so no gs floor applies.
				if cv != "" && protocol.Compare(cv, minClient) < 0 {
					writeErrDetails(w, http.StatusUpgradeRequired, "client_upgrade_required",
						"this server needs gs "+minClient+" or newer; upgrade gs",
						map[string]any{"min": minClient})
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// maxClientVersionLen caps a recorded gs version; real ones are a few
// characters ("0.7.1", "0.8.0-rc.1").
const maxClientVersionLen = 40

// reportedClientVersion is the gs version a request reports in
// X-GS-Client-Version, or "" when there is nothing worth recording: no
// header (git itself, curl), an unstamped "dev" build, or a value that is not
// a plausible version string.
func reportedClientVersion(r *http.Request) string {
	v := strings.TrimSpace(r.Header.Get(protocol.HeaderClient))
	if v == "" || v == "dev" || len(v) > maxClientVersionLen {
		return ""
	}
	for _, c := range v {
		ok := c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
			c == '.' || c == '-' || c == '+' || c == '_'
		if !ok {
			return ""
		}
	}
	return v
}

// recordClientVersion stores the gs version an authenticated device's
// request reports, so the debug info and the admin users page can say which
// gs a user runs. d is the row the auth middleware read for this request, so
// the write happens only when the version changed (once per upgrade), not
// once per request. A failed write is logged and the request goes on.
func (s *Server) recordClientVersion(r *http.Request, d devices.Device) {
	v := reportedClientVersion(r)
	if v == "" || v == d.LastClientVersion {
		return
	}
	if err := s.devices.SetClientVersion(r.Context(), d.ULID, v); err != nil {
		log.InfoContext(r.Context(), "devices.SetClientVersion failed; continuing",
			"device_ulid", d.ULID, "err", err)
	}
}
