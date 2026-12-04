package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/render/markdown"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
)

// markdownPreviewEnvelope is headroom over ops.MaxBodyBytes for the JSON
// envelope and escaping around the body.
const markdownPreviewEnvelope = 4096

// handleMarkdownPreview serves POST /api/v1/markdown/preview: it renders an
// unsaved comment body ({"body": "..."}) to {"html": "..."} for the comment
// editors' Preview tab. It goes through markdown.RenderPreview, which is the
// posted-comment pipeline (same renderer, same sanitizer) minus the render
// cache, so a preview matches the posted comment exactly and the sanitizer
// stays the security boundary. With "repo" ("ns/name", a repo the caller
// reads) it also links the references the text names there, as an issue's
// page does (issues.RefResolver). Authenticated only (requireAuth; cookie
// callers also pass the global CSRF check); bodies over the comment cap
// (ops.MaxBodyBytes) get 413, like a comment that could never post.
func (s *Server) handleMarkdownPreview(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(ops.MaxBodyBytes)+markdownPreviewEnvelope))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeErr(w, http.StatusRequestEntityTooLarge, ops.ErrCodeBodyTooLarge, "comment body too large")
			return
		}
		writeErr(w, http.StatusBadRequest, "bad_request", "unreadable body")
		return
	}
	var req struct {
		Body string `json:"body"`
		Repo string `json:"repo"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	if len(req.Body) > ops.MaxBodyBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, ops.ErrCodeBodyTooLarge, "comment body too large")
		return
	}
	html, err := markdown.RenderPreview(req.Body)
	if err != nil {
		log.WarnContext(r.Context(), "markdown preview render failed", "err", err)
		writeErr(w, http.StatusUnprocessableEntity, "render_failed", "could not render this markdown")
		return
	}
	if ns, name, ok := strings.Cut(req.Repo, "/"); ok && s.issues != nil {
		rec, ok := s.resolveReadableRepo(w, r, ns, name)
		if !ok {
			return
		}
		if srcs, err := s.issues.VisibleSources(r.Context(), *rec, authz.CanWrite(ctxUser(r), rec)); err == nil {
			html = markdown.LinkRefs(html, issues.RefResolver(*rec, issues.NewMap(srcs), func(h string) bool {
				u, ok := s.users.ByHandle(r.Context(), h)
				return ok && u != nil
			}))
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"html": html})
}
