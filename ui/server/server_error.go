package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/requestid"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/ttlstore"
	"github.com/alethi-dev/gitstack/ui/views"
)

// serverError is the 500 path for page and fragment handlers: it logs err
// under msg (the log message is what PostHog groups exceptions by, so keep
// it stable per call site) with the request's ID and any extra slog args,
// then answers with writeServerError.
//
// Review data the server cannot reach (store.ErrUnavailable) is
// transient: it answers 503 with the
// retry message instead, as plain text for every kind of request. A
// write refused because its branch's last push could not be recorded
// (gitserver.CodeReviewCatchupFailed) answers 409 with the refusal, which
// names the operator's way out. Shared sign-in state the server cannot
// reach (ttlstore.ErrUnavailable) answers 503 too.
func (s *Server) serverError(w http.ResponseWriter, r *http.Request, msg string, err error, args ...any) {
	if errors.Is(err, store.ErrUnavailable) {
		log.WarnContext(r.Context(), msg, append(args, "err", err)...)
		w.Header().Set("Retry-After", "5")
		http.Error(w, reviewStorageUnavailableText, http.StatusServiceUnavailable)
		return
	}
	if errors.Is(err, ttlstore.ErrUnavailable) {
		// The shared sign-in state did not answer; nothing was decided.
		log.WarnContext(r.Context(), msg, append(args, "err", err)...)
		w.Header().Set("Retry-After", "5")
		http.Error(w, sharedStateUnavailableText, http.StatusServiceUnavailable)
		return
	}
	var refusal *gitserver.Refusal
	if errors.As(err, &refusal) && refusal.Code == gitserver.CodeReviewCatchupFailed {
		log.WarnContext(r.Context(), msg, append(args, "err", err)...)
		http.Error(w, refusal.Message, http.StatusConflict)
		return
	}
	log.ErrorContext(r.Context(), msg, append(args, "err", err)...)
	s.writeServerError(w, r)
}

// reviewStorageUnavailableText is the 503 body when review data cannot be
// reached.
const reviewStorageUnavailableText = "Review storage is unavailable. Try again in a moment."

// sharedStateUnavailableText is the 503 body when the sign-in state every
// server shares cannot be reached.
const sharedStateUnavailableText = "The server couldn't reach its sign-in state. Try again in a moment."

// writeServerError writes a 500 shaped for whoever asked, always naming the
// request's ID so a report can be matched to its log lines:
//
//   - htmx requests get a short plain-text body, the same shape as the
//     http.Error responses they got before. htmx does not swap error
//     responses; shell.js toasts them and reads the ref from X-Request-Id.
//   - browser page loads (Accept: text/html) get the styled 500 page.
//   - anything else (scripts, fetch calls) gets the plain-text body.
//
// It logs nothing itself: serverError and the panic recoverer log first.
func (s *Server) writeServerError(w http.ResponseWriter, r *http.Request) {
	ref := requestid.From(r.Context())
	if isHTMX(r) || !strings.Contains(r.Header.Get("Accept"), "text/html") {
		http.Error(w, serverErrorText(ref), http.StatusInternalServerError)
		return
	}
	_, csrf, signedIn := s.currentUser(r)
	ctx := views.WithSignedIn(r.Context(), signedIn)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusInternalServerError)
	_ = views.ServerError(views.ServerErrorData{Ref: ref, Build: buildinfo.Version}, csrf).Render(ctx, w)
}

// serverErrorText is the plain-text 500 body.
func serverErrorText(ref string) string {
	if ref == "" {
		return "Something went wrong on our side."
	}
	return "Something went wrong on our side (ref " + ref + ")."
}
