package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/alethi-dev/gitstack/internal/server/activity"
)

// handleMeTimeZone serves POST /api/v1/me/time-zone: the caller's IANA time
// zone, inferred by their browser ({"timeZone":"America/New_York"}). It
// decides the local day of their future contribution chart counts. 204 on
// success; 400 for "" or a name time.LoadLocation does not know.
func (s *Server) handleMeTimeZone(w http.ResponseWriter, r *http.Request) {
	u := ctxUser(r)
	if u == nil {
		s.deny(w, r)
		return
	}
	var req struct {
		TimeZone string `json:"timeZone"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "timeZone required")
		return
	}
	switch err := s.activity.SetTimeZone(r.Context(), u.ULID, req.TimeZone); {
	case errors.Is(err, activity.ErrInvalidZone):
		writeErr(w, http.StatusBadRequest, "invalid_time_zone", "timeZone must be an IANA time zone name")
		return
	case errors.Is(err, activity.ErrUnknownUser):
		writeErr(w, http.StatusNotFound, "not_found", "user")
		return
	case err != nil:
		writeInternalErr(r.Context(), w, "set_time_zone", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
