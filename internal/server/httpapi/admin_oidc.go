package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// OIDCRewriteConfirm is the phrase an issuer rewrite must carry: the
// operator says the new issuer is the same provider and gives each person
// the same subject, which nothing here can check. Rewriting identities to
// a provider that reuses subjects for other people would hand their
// accounts to strangers (docs/design/2026-11-01-sign-in.md, open question
// 8).
const OIDCRewriteConfirm = "same provider, same subjects"

// oidcRewriteRequest is POST /api/v1/admin/oidc/rewrite-issuer's body.
type oidcRewriteRequest struct {
	// From is the old issuer, as identities.provider stores it.
	From string `json:"from"`
	// Confirm must be OIDCRewriteConfirm unless DryRun.
	Confirm string `json:"confirm"`
	DryRun  bool   `json:"dry_run"`
}

// oidcRewriteResponse reports what moved, or would.
type oidcRewriteResponse struct {
	From       string `json:"from"`
	To         string `json:"to"`
	DryRun     bool   `json:"dry_run"`
	Identities int64  `json:"identities"`
	Users      int64  `json:"users"`
	Collisions int64  `json:"collisions"`
	Emails     int64  `json:"emails"`
}

// handleAdminOIDCRewriteIssuer serves POST
// /api/v1/admin/oidc/rewrite-issuer (gsadmin oidc rewrite-issuer): move
// every OIDC identity at an old issuer to this server's configured one,
// after a provider changed its issuer string but kept its accounts. The new
// issuer is always the configured one, never the request's. It refuses
// without the confirmation phrase, and moves nothing when a subject would
// collide with an identity at the new issuer. A rewrite is audited as
// auth.oidc_issuer_rewrite.
func (s *Server) handleAdminOIDCRewriteIssuer(w http.ResponseWriter, r *http.Request) {
	if s.oidc == nil {
		writeErr(w, http.StatusConflict, "oidc_not_configured", "this server has no OIDC provider (GITSTACK_OIDC_ISSUER)")
		return
	}
	var body oidcRewriteRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_json", "invalid request body")
		return
	}
	from := strings.TrimSuffix(strings.TrimSpace(body.From), "/")
	to := s.oidc.issuer
	switch {
	case from == "":
		writeErr(w, http.StatusBadRequest, "invalid_request", "name the old issuer")
		return
	case from == to:
		writeErr(w, http.StatusConflict, "same_issuer", "that is the configured issuer")
		return
	case !body.DryRun && body.Confirm != OIDCRewriteConfirm:
		writeErr(w, http.StatusBadRequest, "confirmation_required", "confirm with "+`"`+OIDCRewriteConfirm+`"`)
		return
	}
	res, err := s.users.RewriteOIDCIssuer(r.Context(), from, to, body.DryRun)
	out := oidcRewriteResponse{
		From: from, To: to, DryRun: body.DryRun,
		Identities: res.Identities, Users: res.Users, Collisions: res.Collisions, Emails: res.Emails,
	}
	if errors.Is(err, users.ErrIdentityTaken) {
		writeErrDetails(w, http.StatusConflict, "identity_taken", "some subjects already have an identity at the new issuer; nothing moved",
			map[string]any{"collisions": res.Collisions, "identities": res.Identities})
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "oidc_rewrite_issuer", err)
		return
	}
	if !body.DryRun {
		s.recordAudit(r.Context(), "auth.oidc_issuer_rewrite", "oidc_issuer", to, map[string]any{
			"from": from, "to": to, "identities": res.Identities, "users": res.Users, "emails": res.Emails,
			"confirmed": OIDCRewriteConfirm,
		})
		log.InfoContext(r.Context(), "oidc: identities moved to the configured issuer",
			"from", from, "to", to, "identities", res.Identities)
		// The moved emails count only while the issuer is trusted for them.
		if err := s.PruneOIDCEmails(r.Context()); err != nil {
			log.ErrorContext(r.Context(), "oidc rewrite: prune emails", "err", err)
		}
	}
	writeJSON(w, http.StatusOK, out)
}
