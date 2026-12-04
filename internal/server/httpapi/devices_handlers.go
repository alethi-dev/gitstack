package httpapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// handleDevicesList is GET /api/v1/devices. Returns the caller's
// devices; rendered as a JSON array of {ulid, name, created_at,
// last_seen_at, last_seen_ip}. Empty list on no devices, not 404.
func (s *Server) handleDevicesList(w http.ResponseWriter, r *http.Request) {
	if s.devices == nil {
		writeErr(w, http.StatusServiceUnavailable, "devices_disabled", "")
		return
	}
	u, _ := r.Context().Value(ctxKeyUser).(*users.User)
	if u == nil {
		writeErr(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}
	devs := s.devices.ByUser(r.Context(), u.ULID)
	out := make([]map[string]any, 0, len(devs))
	for _, d := range devs {
		out = append(out, map[string]any{
			"ulid":         d.ULID,
			"name":         d.Name,
			"created_at":   d.CreatedAt,
			"last_seen_at": d.LastSeenAt,
			"last_seen_ip": d.LastSeenIP,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// handleDeviceDelete is DELETE /api/v1/devices/{ulid}. 204 on success,
// 404 if the device is missing, 403 if the caller is neither the owner
// nor an admin.
func (s *Server) handleDeviceDelete(w http.ResponseWriter, r *http.Request) {
	if s.devices == nil {
		writeErr(w, http.StatusServiceUnavailable, "devices_disabled", "")
		return
	}
	u, _ := r.Context().Value(ctxKeyUser).(*users.User)
	if u == nil {
		writeErr(w, http.StatusUnauthorized, "unauthorized", "")
		return
	}
	id := chi.URLParam(r, "ulid")
	d, ok := s.devices.ByULID(r.Context(), id)
	if !ok {
		writeErr(w, http.StatusNotFound, "not_found", "")
		return
	}
	if d.UserULID != u.ULID && !u.IsAdmin {
		writeErr(w, http.StatusForbidden, "forbidden", "")
		return
	}
	if err := s.devices.Delete(r.Context(), id); err != nil {
		writeInternalErr(r.Context(), w, "internal", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
