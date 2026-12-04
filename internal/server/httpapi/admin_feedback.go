package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/feedback"
)

const (
	adminFeedbackDefaultLimit = 50
	adminFeedbackMaxLimit     = 200
)

type adminFeedbackUser struct {
	ULID        string `json:"ulid"`
	Handle      string `json:"handle,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	Email       string `json:"email,omitempty"`
}

type adminFeedbackItem struct {
	ID            string             `json:"id"`
	Kind          string             `json:"kind"`
	Title         string             `json:"title"`
	Details       string             `json:"details,omitempty"`
	CreatedAt     string             `json:"created_at"`
	Page          string             `json:"page,omitempty"`
	Author        *adminFeedbackUser `json:"author"`
	Response      string             `json:"response,omitempty"`
	RespondedAt   string             `json:"responded_at,omitempty"`
	Responder     *adminFeedbackUser `json:"responder,omitempty"`
	Status        string             `json:"status"`
	Visibility    string             `json:"visibility"`
	ArchivedAt    string             `json:"archived_at,omitempty"`
	VoteCount     int                `json:"vote_count"`
	HasScreenshot bool               `json:"has_screenshot"`
	ScreenshotURL string             `json:"screenshot_url,omitempty"`
}

// handleAdminFeedbackList serves GET /api/v1/admin/feedback — every
// feedback item, newest first, filtered by ?kind= and paginated with
// ?limit= / ?offset=. ?archived=1 (or true) serves the archived
// (soft-deleted) items instead of the default active set. Voter identities
// are deliberately omitted here (items can carry hundreds of votes); fetch
// the detail endpoint for them.
func (s *Server) handleAdminFeedbackList(w http.ResponseWriter, r *http.Request) {
	if s.feedback == nil {
		writeErr(w, 503, "feedback_disabled", "")
		return
	}
	q := r.URL.Query()
	var kind feedback.Kind
	if raw := q.Get("kind"); raw != "" {
		normalized, err := feedback.NormalizeKind(raw)
		if err != nil {
			writeErr(w, 400, "invalid_kind", raw)
			return
		}
		kind = normalized
	}
	limit, err := adminQueryInt(q.Get("limit"), adminFeedbackDefaultLimit, 1, adminFeedbackMaxLimit)
	if err != nil {
		writeErr(w, 400, "invalid_limit", q.Get("limit"))
		return
	}
	offset, err := adminQueryInt(q.Get("offset"), 0, 0, 1<<30)
	if err != nil {
		writeErr(w, 400, "invalid_offset", q.Get("offset"))
		return
	}

	// Store order is created_at DESC, id DESC — newest first. The archived
	// list is the recoverable soft-delete set; List (the default) excludes it.
	var all []feedback.Item
	if adminFeedbackQueryBool(q.Get("archived")) {
		all = s.feedback.ListArchived(r.Context())
	} else {
		all = s.feedback.List(r.Context())
	}
	filtered := all[:0:0]
	for _, item := range all {
		if kind == "" || item.Kind == kind {
			filtered = append(filtered, item)
		}
	}
	total := len(filtered)
	items := make([]adminFeedbackItem, 0, limit)
	for i := offset; i < total && i < offset+limit; i++ {
		items = append(items, s.adminFeedbackItemJSON(r.Context(), filtered[i]))
	}
	resp := map[string]any{
		"total":  total,
		"limit":  limit,
		"offset": offset,
		"items":  items,
	}
	if offset+limit < total {
		resp["next_offset"] = offset + limit
	}
	writeJSON(w, 200, resp)
}

// handleAdminFeedbackGet serves GET /api/v1/admin/feedback/{id} — one item
// with the full voter list resolved to handles and emails.
func (s *Server) handleAdminFeedbackGet(w http.ResponseWriter, r *http.Request) {
	if s.feedback == nil {
		writeErr(w, 503, "feedback_disabled", "")
		return
	}
	id := chi.URLParam(r, "id")
	item, ok := s.feedback.Get(r.Context(), id)
	if !ok {
		writeErr(w, 404, "not_found", id)
		return
	}
	voters := make([]adminFeedbackUser, 0, len(item.VoterULIDs))
	for _, voter := range item.VoterULIDs {
		if ref := s.adminFeedbackUserRef(r.Context(), voter); ref != nil {
			voters = append(voters, *ref)
		}
	}
	writeJSON(w, 200, struct {
		adminFeedbackItem
		Voters []adminFeedbackUser `json:"voters"`
	}{s.adminFeedbackItemJSON(r.Context(), item), voters})
}

// handleAdminFeedbackPatch serves PATCH /api/v1/admin/feedback/{id}. The body
// is a partial patch: any of {response, status, archived} may be present and
// each present field is applied. A body carrying only "response" is the
// original respond-only behavior. Every applied field is audited separately.
func (s *Server) handleAdminFeedbackPatch(w http.ResponseWriter, r *http.Request) {
	if s.feedback == nil {
		writeErr(w, http.StatusServiceUnavailable, "feedback_disabled", "")
		return
	}
	// Pointers so an absent field is distinguishable from a zero value: a
	// missing "response" must not be treated as an empty-response clear.
	var body struct {
		Response *string `json:"response"`
		Status   *string `json:"status"`
		Archived *bool   `json:"archived"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, feedback.MaxResponseLen+1024)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "bad_json", "invalid request body")
		return
	}
	if body.Response == nil && body.Status == nil && body.Archived == nil {
		writeErr(w, http.StatusBadRequest, "no_fields", "provide response, status, and/or archived")
		return
	}

	id := chi.URLParam(r, "id")
	// Existence check up front so an unknown id 404s before any partial
	// mutation, and so status/archive audits can carry the item's kind.
	existing, ok := s.feedback.Get(r.Context(), id)
	if !ok {
		writeErr(w, http.StatusNotFound, "not_found", "feedback item not found")
		return
	}
	caller := ctxUser(r)

	if body.Response != nil {
		item, err := s.feedback.Respond(r.Context(), id, feedback.RespondInput{
			Response:      *body.Response,
			ResponderULID: caller.ULID,
		})
		switch {
		case errors.Is(err, feedback.ErrNotFound):
			writeErr(w, http.StatusNotFound, "not_found", "feedback item not found")
			return
		case errors.Is(err, feedback.ErrResponseRequired):
			writeErr(w, http.StatusBadRequest, "response_required", "response is required")
			return
		case errors.Is(err, feedback.ErrResponseTooLong):
			writeErr(w, http.StatusBadRequest, "response_too_long", "response is too long")
			return
		case err != nil:
			writeInternalErr(r.Context(), w, "feedback_respond", err)
			return
		}
		s.recordAudit(r.Context(), "feedback.respond", "feedback", item.ID, map[string]any{
			"kind": item.Kind,
		})
	}

	if body.Status != nil {
		status, err := feedback.NormalizeStatus(*body.Status)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_status", *body.Status)
			return
		}
		if err := s.feedback.SetStatus(r.Context(), id, status); err != nil {
			if errors.Is(err, feedback.ErrNotFound) {
				writeErr(w, http.StatusNotFound, "not_found", "feedback item not found")
				return
			}
			if errors.Is(err, feedback.ErrInvalidStatus) {
				writeErr(w, http.StatusBadRequest, "invalid_status", *body.Status)
				return
			}
			writeInternalErr(r.Context(), w, "feedback_set_status", err)
			return
		}
		action := "feedback.reopen"
		if status == feedback.StatusResolved {
			action = "feedback.resolve"
		}
		s.recordAudit(r.Context(), action, "feedback", id, map[string]any{
			"kind": existing.Kind,
		})
	}

	if body.Archived != nil {
		var err error
		action := "feedback.restore"
		if *body.Archived {
			action = "feedback.archive"
			err = s.feedback.Archive(r.Context(), id)
		} else {
			err = s.feedback.Restore(r.Context(), id)
		}
		if err != nil {
			if errors.Is(err, feedback.ErrNotFound) {
				writeErr(w, http.StatusNotFound, "not_found", "feedback item not found")
				return
			}
			writeInternalErr(r.Context(), w, "feedback_archive", err)
			return
		}
		s.recordAudit(r.Context(), action, "feedback", id, map[string]any{
			"kind": existing.Kind,
		})
	}

	// Re-read so the payload reflects every applied mutation.
	item, ok := s.feedback.Get(r.Context(), id)
	if !ok {
		writeErr(w, http.StatusNotFound, "not_found", "feedback item not found")
		return
	}
	writeJSON(w, http.StatusOK, s.adminFeedbackItemJSON(r.Context(), item))
}

// handleAdminFeedbackDelete serves DELETE /api/v1/admin/feedback/{id}.
func (s *Server) handleAdminFeedbackDelete(w http.ResponseWriter, r *http.Request) {
	if s.feedback == nil {
		writeErr(w, http.StatusServiceUnavailable, "feedback_disabled", "")
		return
	}
	id := chi.URLParam(r, "id")
	item, ok := s.feedback.Get(r.Context(), id)
	if !ok {
		writeErr(w, http.StatusNotFound, "not_found", "feedback item not found")
		return
	}
	if err := s.feedback.Delete(r.Context(), id); err != nil {
		if errors.Is(err, feedback.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", "feedback item not found")
			return
		}
		writeInternalErr(r.Context(), w, "feedback_delete", err)
		return
	}
	s.recordAudit(r.Context(), "feedback.delete", "feedback", id, map[string]any{
		"kind":  item.Kind,
		"title": item.Title,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (s *Server) adminFeedbackItemJSON(ctx context.Context, item feedback.Item) adminFeedbackItem {
	out := adminFeedbackItem{
		ID:            item.ID,
		Kind:          string(item.Kind),
		Title:         item.Title,
		Details:       item.Details,
		CreatedAt:     item.CreatedAt,
		Page:          item.Page,
		Author:        s.adminFeedbackUserRef(ctx, item.AuthorULID),
		Response:      item.Response,
		RespondedAt:   item.RespondedAt,
		Responder:     s.adminFeedbackUserRef(ctx, item.ResponderULID),
		Status:        item.Status,
		Visibility:    item.Visibility,
		ArchivedAt:    item.ArchivedAt,
		VoteCount:     item.VoteCount(),
		HasScreenshot: item.Screenshot != "",
	}
	if out.HasScreenshot {
		out.ScreenshotURL = "/_feedback/" + item.ID + "/screenshot"
	}
	return out
}

// adminFeedbackUserRef resolves a ULID for the admin payload. nil for
// anonymous submitters; bare ULID for since-deleted users.
func (s *Server) adminFeedbackUserRef(ctx context.Context, ulid string) *adminFeedbackUser {
	if ulid == "" {
		return nil
	}
	u, ok := s.users.ByULID(ctx, ulid)
	if !ok {
		return &adminFeedbackUser{ULID: ulid}
	}
	return &adminFeedbackUser{
		ULID: u.ULID, Handle: u.Handle, DisplayName: u.DisplayName, Email: u.Email,
	}
}

// adminFeedbackQueryBool reads a boolean query flag, treating "1" and "true"
// (case-insensitive) as set and everything else (including "") as unset.
func adminFeedbackQueryBool(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true":
		return true
	default:
		return false
	}
}

// adminQueryInt parses an integer query parameter: empty is def, below min
// is an error and above max is clamped down to max.
func adminQueryInt(raw string, def, min, max int) (int, error) {
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, err
	}
	if n < min {
		return 0, strconv.ErrRange
	}
	if n > max {
		n = max
	}
	return n, nil
}
