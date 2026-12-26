package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// handleUsersCreate mints a new user with a fresh token. Returns the
// plaintext token exactly once. A cookie caller needs a recent sign-in, as
// the other admin writes do (adminWriteRecent); the handle takes the
// signup's checks, reserved names included; and the account is audited as
// user.create, with is_admin, so a new site admin stands out.
func (s *Server) handleUsersCreate(w http.ResponseWriter, r *http.Request) {
	if !s.adminWriteRecent(w, r, "/admin/users") {
		return
	}
	var req struct {
		Handle      string `json:"handle"`
		DisplayName string `json:"display_name"`
		Email       string `json:"email"`
		IsAdmin     bool   `json:"is_admin"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", err.Error())
		return
	}
	if !users.ValidHandle(req.Handle) {
		writeErr(w, 400, "invalid_handle", req.Handle)
		return
	}
	if err := registry.ValidateNewHandle(strings.ToLower(req.Handle)); err != nil {
		writeErr(w, 400, "reserved_handle", req.Handle)
		return
	}
	if req.DisplayName == "" {
		writeErr(w, 400, "bad_request", "display_name required")
		return
	}
	tok, err := auth.NewDeviceToken()
	if err != nil {
		writeInternalErr(r.Context(), w, "mint_token", err)
		return
	}
	uid, err := ulid.New()
	if err != nil {
		writeInternalErr(r.Context(), w, "mint_ulid", err)
		return
	}
	u := users.User{
		ULID:        uid,
		Handle:      req.Handle,
		DisplayName: req.DisplayName,
		Email:       req.Email,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
		IsAdmin:     req.IsAdmin,
	}
	if err := s.users.Add(r.Context(), u); err != nil {
		writeErr(w, 409, "store", err.Error())
		return
	}
	s.recordAudit(r.Context(), "user.create", "user", strings.ToLower(req.Handle), map[string]any{"is_admin": req.IsAdmin})
	// Store the minted token as a device row; Bearer/Basic auth resolves it
	// through devices.Store.ByTokenHash.
	devULID, err := ulid.New()
	if err != nil {
		writeInternalErr(r.Context(), w, "mint_ulid", err)
		return
	}
	if err := s.devices.Create(r.Context(), devices.Device{
		ULID:      devULID,
		UserULID:  uid,
		Name:      "admin-created",
		TokenHash: auth.HashToken(tok),
		CreatedAt: u.CreatedAt,
	}); err != nil {
		writeInternalErr(r.Context(), w, "store", err)
		return
	}
	writeJSON(w, 200, map[string]any{
		"ulid":   uid,
		"handle": req.Handle,
		"token":  tok,
	})
}
