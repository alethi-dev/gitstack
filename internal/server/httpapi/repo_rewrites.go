package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/stackref"
)

// A repo owner's side of a history rewrite (backs `gs repo rewrite-history`;
// docs/design/2026-12-26-rewrite-landed-history.md). Nothing here applies
// one: that takes a person at the confirm page, signed in recently
// (ui/server/repo_rewrite.go).

const (
	// maxRewriteLeaseBytes caps the ref values an upload names: a million
	// refs is about this much.
	maxRewriteLeaseBytes = 128 << 20
	// maxRewriteMapBytes caps the commit map, at 82 bytes a commit.
	maxRewriteMapBytes = 512 << 20
	// rewriteCheckTimeout bounds an upload and its check, which goes on
	// after a client that stopped waiting for the answer.
	rewriteCheckTimeout = time.Hour
)

func (s *Server) registerRewriteRoutes(r chi.Router) {
	r = r.With(s.requireAuthPerm(authz.PermAdmin))
	r.Get("/rewrites", s.handleRewriteList)
	r.Post("/rewrites", s.handleRewriteUpload)
	r.Delete("/rewrites/{id}", s.handleRewriteCancel)
	r.Post("/rewrites/{id}/retry", s.handleRewriteRetry)
}

// rewriteWrite reports whether r may change a rewrite, and has answered
// when not. An agent's token may not, whoever it belongs to.
func (s *Server) rewriteWrite(w http.ResponseWriter, r *http.Request) bool {
	switch {
	case s.rewrites == nil:
		writeErr(w, http.StatusConflict, "rewrites_off", "this server cannot rewrite a repo's history")
	case AgentToken(r.Context()):
		writeErr(w, http.StatusForbidden, "agent_cannot_rewrite", "an agent's token cannot rewrite a repo's history; a person has to")
	case !s.storageWritable():
		writeStorageReadOnlyJSON(w)
	default:
		return true
	}
	return false
}

// repoRewrite is a rewrite with the page that confirms and shows it.
type repoRewrite struct {
	gitserver.Rewrite
	URL string `json:"url,omitempty"`
}

func (s *Server) repoRewrites(r *http.Request, rec *registry.Repo, rws ...gitserver.Rewrite) []repoRewrite {
	out := make([]repoRewrite, len(rws))
	for i, rw := range s.namedRewrites(r, rws...) {
		out[i].Rewrite = rw
		if rw.ID != "" {
			out[i].URL = s.publicBaseURL(r) + "/" + url.PathEscape(rec.Namespace) + "/" + url.PathEscape(rec.Name) + "/settings/rewrites/" + url.PathEscape(rw.ID)
		}
	}
	return out
}

// handleRewriteList serves GET .../rewrites. deletes says whether this
// server ever deletes the files a rewrite replaced.
func (s *Server) handleRewriteList(w http.ResponseWriter, r *http.Request) {
	rec := ctxRepo(r)
	var all []gitserver.Rewrite
	if s.rewrites != nil {
		var err error
		if all, err = s.rewrites.ListRewrites(r.Context(), rec.RepoID()); err != nil {
			writeRewriteErr(w, r, "rewrites", err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"rewrites": s.repoRewrites(r, rec, all...), "deletes": s.cfg.Storage.Deletes})
}

// handleRewriteUpload serves POST .../rewrites, a multipart form whose
// parts come in this order: refs (JSON, each ref's value when the clone was
// made), commit_map (git filter-repo's), bundle (git's). The answer is the
// checked rewrite, with no id when open stacks are in its way.
func (s *Server) handleRewriteUpload(w http.ResponseWriter, r *http.Request) {
	if !s.rewriteWrite(w, r) {
		return
	}
	if !s.rewriteUpload.TryLock() {
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, gitserver.RewriteBusy, "the server is checking another rewrite; try again in a minute")
		return
	}
	defer s.rewriteUpload.Unlock()
	rec := ctxRepo(r)
	// The bundle can hold the whole repo again, so its cap is the repo's
	// size over a push's.
	var limit int64
	if max := s.cfg.Limits.MaxPackBytes; max > 0 {
		limit = max + s.storageCounter().RepoBytesAt(r.Context(), rec.Namespace, rec.Name)
		setBodyLimit(w, r, limit+maxRewriteLeaseBytes+maxRewriteMapBytes)
	} else {
		setBodyLimit(w, r, 0)
	}
	form, err := r.MultipartReader()
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "send a multipart form: refs, commit_map, bundle")
		return
	}
	up := rewriteUpload{form: form}
	req := gitserver.CheckRewriteRequest{Repo: rec.RepoID(), CommitMap: up.part("commit_map", maxRewriteMapBytes), Bundle: up.part("bundle", limit)}
	req.ActorULID, _ = AuthorULID(r.Context())
	if err := json.NewDecoder(up.part("refs", maxRewriteLeaseBytes)).Decode(&req.Lease); err != nil {
		s.writeRewriteUploadErr(w, r, rec, err)
		return
	}
	// A check can outlast what a proxy waits for an answer. It goes on, and
	// the list has the result.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), rewriteCheckTimeout)
	defer cancel()
	rw, err := s.rewrites.CheckRewrite(ctx, req)
	if err != nil {
		s.writeRewriteUploadErr(w, r, rec, err)
		return
	}
	// A contributor's stack goes by their handle, not their id.
	for i, stack := range rw.Report.Blocking {
		if owner, rest, ok := strings.Cut(strings.TrimPrefix(stack, "@"), "/"); ok && stackref.IsLaneKey(stack) {
			rw.Report.Blocking[i] = "@" + s.resolveIdentity(ctx, owner).Handle + "/" + rest
		}
	}
	writeJSON(w, http.StatusOK, s.repoRewrites(r, rec, rw)[0])
}

func (s *Server) writeRewriteUploadErr(w http.ResponseWriter, r *http.Request, rec *registry.Repo, err error) {
	var big *http.MaxBytesError
	var bad *uploadError
	var refused *gitserver.RewriteRefusal
	switch {
	case errors.As(err, &refused):
		if len(refused.Allow) > 0 {
			refused.Items = nil // the address has them
			refused.Message += ". If it belongs in the repo, an owner can allow it: " + strings.TrimRight(s.cfg.PublicURL, "/") + gitserver.AllowFilesPath(rec.RepoID(), refused.Allow)
		}
		writeRewriteErr(w, r, "rewrite_check", err)
	case errors.As(err, &big):
		writeErr(w, http.StatusRequestEntityTooLarge, "rewrite_too_large", "the upload is over this server's size limit")
	case errors.As(err, &bad):
		writeErr(w, http.StatusBadRequest, "bad_request", bad.Error())
	default:
		var syntax *json.SyntaxError
		var typed *json.UnmarshalTypeError
		if errors.As(err, &syntax) || errors.As(err, &typed) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			writeErr(w, http.StatusBadRequest, "bad_request", "the upload is cut short, or its refs are not a JSON object")
			return
		}
		writeRewriteErr(w, r, "rewrite_check", err)
	}
}

// rewriteUpload reads the parts of an upload as they arrive.
type rewriteUpload struct{ form *multipart.Reader }

// uploadError is an upload that is not the form the route takes.
type uploadError struct{ msg string }

func (e *uploadError) Error() string { return e.msg }

// part is the part called name, which has to be the next one once it is
// first read. max caps it; 0 is no cap.
func (u rewriteUpload) part(name string, max int64) io.Reader {
	return &uploadPart{form: u.form, name: name, left: max, capped: max > 0}
}

type uploadPart struct {
	form   *multipart.Reader
	name   string
	part   *multipart.Part
	left   int64
	capped bool
}

func (p *uploadPart) Read(b []byte) (int, error) {
	if p.part == nil {
		part, err := p.form.NextPart()
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, fmt.Errorf("read the upload: %w", err)
		}
		if err != nil || part.FormName() != p.name {
			return 0, &uploadError{"the upload has no " + p.name + " where it belongs: send refs, commit_map, bundle"}
		}
		p.part = part
	}
	n, err := p.part.Read(b)
	if p.left -= int64(n); p.capped && p.left < 0 {
		return 0, &http.MaxBytesError{}
	}
	return n, err
}

// handleRewriteCancel serves DELETE .../rewrites/{id}.
func (s *Server) handleRewriteCancel(w http.ResponseWriter, r *http.Request) {
	if !s.rewriteWrite(w, r) {
		return
	}
	rec, id := ctxRepo(r), chi.URLParam(r, "id")
	if err := s.rewrites.CancelRewrite(r.Context(), rec.RepoID(), id); err != nil {
		writeRewriteErr(w, r, "rewrite_cancel", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleRewriteRetry serves POST .../rewrites/{id}/retry: the steps left of
// an applied rewrite, tried now.
func (s *Server) handleRewriteRetry(w http.ResponseWriter, r *http.Request) {
	if !s.rewriteWrite(w, r) {
		return
	}
	rec := ctxRepo(r)
	rw, err := s.rewrites.ResumeRewrite(r.Context(), gitserver.ResumeRewriteRequest{Repo: rec.RepoID(), ID: chi.URLParam(r, "id")})
	if err != nil {
		writeRewriteErr(w, r, "rewrite_retry", err)
		return
	}
	writeJSON(w, http.StatusOK, s.repoRewrites(r, rec, rw)[0])
}
