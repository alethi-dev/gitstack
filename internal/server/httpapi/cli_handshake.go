package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/protocol"
	"github.com/alethi-dev/gitstack/internal/server/identity/clihandshake"
)

// loginCodeMinClient is the first gs that prints a login's user code. An
// older gs begins a code-optional login (clihandshake.Pending.CodeOptional)
// until the server's release check sees a gs >= loginCodeMinClient, then
// gets the 426. It must not be above the release that ships the code (the
// next release after 0.18.0, whatever its number), or that release could
// not sign in. Delete the gate and this constant when buildinfo.MinClient
// reaches it.
const loginCodeMinClient = "0.18.1"

// loginCodeEnforced reports whether latest, the newest gs the server's
// release check knows, prints the login code.
func loginCodeEnforced(latest string) bool {
	return protocol.Valid(latest) && protocol.Compare(latest, loginCodeMinClient) >= 0
}

// latestRelease is the newest gs the server's release check knows, ""
// when it has none.
func (s *Server) latestRelease() string {
	if s.release == nil {
		return ""
	}
	return s.release.Latest()
}

// handleCLIBegin is POST /api/v1/auth/cli/begin. The CLI calls this
// with {code_challenge, device_name, agent}; agent asks for an agent's
// token (gs login --agent), and is false when left out. The response is
// {handshake_id, browser_url, user_code}. gs prints user_code, and the
// person approving types it on the confirm page. Public — no auth
// required.
//
// A gs older than loginCodeMinClient never prints the code. It begins a
// code-optional login until the server's release check sees a gs >=
// loginCodeMinClient, then gets the 426 every gs reads as "upgrade gs",
// naming loginCodeMinClient as the floor: the person learns it in the
// terminal, before a browser opens on a page they cannot finish. A
// request without a gs version (not gs) begins as usual and gets the code
// like gs. Delete the gate when buildinfo.MinClient reaches
// loginCodeMinClient.
func (s *Server) handleCLIBegin(w http.ResponseWriter, r *http.Request) {
	if s.cliHandshakes == nil {
		writeErr(w, http.StatusServiceUnavailable, "cli_handshake_disabled",
			"CLI handshake is not configured on this server.")
		return
	}
	cv := r.Header.Get(protocol.HeaderClient)
	old := cv != "" && protocol.Compare(cv, loginCodeMinClient) < 0
	if old && loginCodeEnforced(s.latestRelease()) {
		w.Header().Set(protocol.HeaderMinClient, loginCodeMinClient)
		writeErrDetails(w, http.StatusUpgradeRequired, "client_upgrade_required",
			"gs login needs gs "+loginCodeMinClient+" or newer; upgrade gs",
			map[string]any{"min": loginCodeMinClient})
		return
	}
	var body struct {
		CodeChallenge string `json:"code_challenge"`
		DeviceName    string `json:"device_name"`
		Agent         bool   `json:"agent"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "malformed JSON body")
		return
	}
	id, userCode, err := s.cliHandshakes.Begin(r.Context(), body.CodeChallenge, body.DeviceName, clientIP(r),
		clihandshake.BeginOptions{CodeOptional: old, Agent: body.Agent})
	if errors.Is(err, clihandshake.ErrStoreFull) {
		// Explicit overload response (#135): the pending map is at its
		// global cap. Rows expire on the janitor's TTL sweep, so the
		// condition self-heals; tell the CLI when to come back.
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, "handshake_overloaded",
			"too many sign-ins in progress; retry shortly")
		return
	}
	if errors.Is(err, clihandshake.ErrStoreUnavailable) {
		log.ErrorContext(r.Context(), "cli handshake begin", "err", err)
		w.Header().Set("Retry-After", "5")
		writeErr(w, http.StatusServiceUnavailable, "handshake_unavailable",
			"the server could not start the sign-in; retry shortly")
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	browserURL := cliBrowserURL(r, id)
	writeJSON(w, http.StatusOK, map[string]string{
		"handshake_id": id,
		"browser_url":  browserURL,
		"user_code":    userCode,
	})
}

// handleCLIClaim is POST /api/v1/auth/cli/claim. The CLI polls this
// with {handshake_id, code_verifier}. Status codes per the spec's
// failure table:
//   - 425 Too Early + Retry-After: 2 — Begin done, MarkReady not yet.
//   - 401 — sha256(verifier) != stored challenge (row also deleted).
//   - 404 — handshake_id unknown / expired / already claimed.
//   - 410 — the login was denied in the browser, or locked by too many
//     wrong codes there (row also deleted).
//   - 200 — {token, user: {ulid, handle, display_name}}.
//
// Public — no auth required.
func (s *Server) handleCLIClaim(w http.ResponseWriter, r *http.Request) {
	if s.cliHandshakes == nil {
		writeErr(w, http.StatusServiceUnavailable, "cli_handshake_disabled", "")
		return
	}
	var body struct {
		HandshakeID  string `json:"handshake_id"`
		CodeVerifier string `json:"code_verifier"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "malformed JSON body")
		return
	}
	userULID, plaintext, err := s.cliHandshakes.Claim(r.Context(), body.HandshakeID, body.CodeVerifier)
	switch {
	case err == nil:
		// fallthrough to the success branch below
	case errors.Is(err, clihandshake.ErrPending):
		w.Header().Set("Retry-After", "2")
		writeErr(w, http.StatusTooEarly, "handshake_pending",
			"complete the browser sign-in, then retry")
		return
	case errors.Is(err, clihandshake.ErrProofMismatch):
		writeErr(w, http.StatusUnauthorized, "handshake_proof_mismatch",
			"code_verifier did not match the stored challenge")
		return
	case errors.Is(err, clihandshake.ErrCancelled):
		// Denied on the confirm page. Any status but 200, 425 and 401
		// stops every gs's polling, older ones included; 410 says the
		// handshake is over for good.
		writeErr(w, http.StatusGone, "handshake_cancelled",
			"the login was denied in the browser")
		return
	case errors.Is(err, clihandshake.ErrLocked):
		// Too many wrong codes on the confirm page. 410 stops every gs;
		// a gs that knows the code says why.
		writeErr(w, http.StatusGone, "handshake_locked",
			"too many wrong codes were typed in the browser")
		return
	case errors.Is(err, clihandshake.ErrStoreUnavailable):
		// The handshake may still be there. 425 keeps every gs polling
		// (any status but 200, 425 and 401 stops it), so the next poll
		// tries again.
		log.WarnContext(r.Context(), "cli handshake claim", "err", err)
		w.Header().Set("Retry-After", "2")
		writeErr(w, http.StatusTooEarly, "handshake_unavailable",
			"the server could not read the sign-in; retrying")
		return
	case errors.Is(err, clihandshake.ErrNotFound):
		writeErr(w, http.StatusNotFound, "handshake_expired",
			"handshake unknown, expired, or already claimed")
		return
	default:
		log.ErrorContext(r.Context(), "cli handshake claim", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "")
		return
	}

	u, ok := s.users.ByULID(r.Context(), userULID)
	if !ok {
		// MarkReady stored a user_ulid that no longer resolves — the
		// account was deleted between MarkReady and Claim. Treat as
		// 404 from the caller's perspective.
		writeErr(w, http.StatusNotFound, "user_missing", "")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token": plaintext,
		"user": map[string]string{
			"ulid":         u.ULID,
			"handle":       u.Handle,
			"display_name": u.DisplayName,
		},
	})
}

// cliConfirmPath is the confirm page a gs login sends the browser to
// (ui/server handlers_cli_login.go). The handshake id rides in ?h=.
const cliConfirmPath = "/login/cli"

// cliConfirmURL is the confirm page's path for handshake id.
func cliConfirmURL(handshakeID string) string {
	return cliConfirmPath + "?h=" + url.QueryEscape(handshakeID)
}

// cliBrowserURL builds the URL the CLI tells the user to open: the
// confirm page, where the signed-in person approves or denies the login.
// Mirrors the request's own scheme + host so the value works behind
// reverse proxies and in dev_auth mode without a config field.
func cliBrowserURL(r *http.Request, handshakeID string) string {
	scheme := "http"
	if isSecureRequest(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host + cliConfirmURL(handshakeID)
}
