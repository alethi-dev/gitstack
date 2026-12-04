package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// CLA is a repo's contributor agreement as one caller sees it: the file
// policy.toml's cla key names on a base branch, its blob there, and
// whether the caller agreed to that blob.
type CLA struct {
	// Path is the cla key; "" when the repo asks for no CLA.
	Path string `json:"cla"`
	Base string `json:"base"`
	// Blob is the file's blob on Base; "" when the branch lacks the file.
	Blob string `json:"blob,omitempty"`
	// URL opens the file on Base.
	URL    string `json:"url,omitempty"`
	Agreed bool   `json:"agreed"`
}

// ErrNoCLA: the repo's policy names no CLA, or the base branch lacks it.
var ErrNoCLA = errors.New("this repository asks for no CLA")

// ErrCLAChanged: the caller agreed to a blob the base branch no longer
// has.
var ErrCLAChanged = errors.New("the CLA changed; read it again")

// registerCLARoutes mounts the CLA on the per-repo subtree. Anyone who
// can read the repo reads it; a signed-in user agrees for their own
// account, so an agent with their token can too.
func (s *Server) registerCLARoutes(r chi.Router) {
	r.With(s.requirePerm(authz.PermRead)).Get("/cla", s.handleCLAGet)
	r.With(s.requireAuthPerm(authz.PermRead)).Post("/cla/agree", s.handleCLAAgree)
}

// CLAState reads rec's CLA on base ("" for the repo's base branch) for
// callerULID ("" for nobody).
func (s *Server) CLAState(ctx context.Context, rec *registry.Repo, base, callerULID string) (CLA, error) {
	if base == "" {
		base = rec.BaseBranch()
	}
	out := CLA{Base: base}
	ref := "refs/heads/" + base
	files, err := s.settings.ReadConfig(ctx, repoID(rec), ref, []string{reviewpolicy.PolicyPath})
	if err != nil {
		return out, err
	}
	out.Path = reviewpolicy.CLAPath(files[reviewpolicy.PolicyPath])
	if out.Path == "" {
		return out, nil
	}
	out.URL = "/" + rec.Namespace + "/" + rec.Name + "/blob/" + url.PathEscape(base) + "/" + escapeRepoPath(out.Path)
	rev, err := s.git.ResolveRev(ctx, repoID(rec), ref)
	if errors.Is(err, gitserver.ErrUnknownRev) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	info, err := s.git.StatBlob(ctx, gitserver.BlobRequest{Repo: repoID(rec), Commit: rev.SHA, Path: out.Path})
	if errors.Is(err, gitserver.ErrPathNotFound) || errors.Is(err, gitserver.ErrNotABlob) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.Blob = info.BlobSHA
	out.Agreed, err = s.cla.Agreed(ctx, rec.Namespace, rec.Name, callerULID, out.Blob)
	return out, err
}

// AgreeCLA records userULID agreeing to rec's CLA as base has it. A
// non-empty blob must be the one base has: what the caller read.
func (s *Server) AgreeCLA(ctx context.Context, rec *registry.Repo, base, userULID, blob string) (CLA, error) {
	st, err := s.CLAState(ctx, rec, base, userULID)
	if err != nil {
		return st, err
	}
	if st.Path == "" || st.Blob == "" {
		return st, ErrNoCLA
	}
	if blob != "" && blob != st.Blob {
		return st, ErrCLAChanged
	}
	if err := s.cla.Agree(ctx, rec.Namespace, rec.Name, userULID, st.Blob); err != nil {
		return st, err
	}
	st.Agreed = true
	return st, nil
}

// escapeRepoPath escapes each segment of a repo path for a URL.
func escapeRepoPath(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

// handleCLAGet serves GET /api/v1/repos/{ns}/{name}/cla[?base=]: the CLA
// and whether the caller agreed to it.
func (s *Server) handleCLAGet(w http.ResponseWriter, r *http.Request) {
	callerULID := ""
	if u := ctxUser(r); u != nil {
		callerULID = u.ULID
	}
	base := r.URL.Query().Get("base")
	if base != "" && refs.ValidBranchName(base) != nil {
		writeErr(w, 400, "bad_request", "invalid base branch")
		return
	}
	st, err := s.CLAState(r.Context(), ctxRepo(r), base, callerULID)
	if err != nil {
		writeInternalErr(r.Context(), w, "cla", err)
		return
	}
	writeJSON(w, 200, st)
}

// handleCLAAgree serves POST /api/v1/repos/{ns}/{name}/cla/agree with an
// optional {"base": "<branch>", "blob": "<sha>"}: the caller agrees to the
// CLA on base (the repo's base branch by default). Giving blob, the one
// they read from GET .../cla, refuses with cla_changed when the file
// changed since.
func (s *Server) handleCLAAgree(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Base string `json:"base"`
		Blob string `json:"blob"`
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			writeErr(w, 400, "bad_request", "invalid JSON")
			return
		}
	}
	if req.Base != "" && refs.ValidBranchName(req.Base) != nil {
		writeErr(w, 400, "bad_request", "invalid base branch")
		return
	}
	rec, u := ctxRepo(r), ctxUser(r)
	blocked, err := s.blocks.IsBlocked(r.Context(), rec.Namespace, rec.Name, u.ULID)
	if err != nil {
		writeInternalErr(r.Context(), w, "blocks", err)
		return
	}
	if blocked {
		writeErr(w, 403, "blocked", "the maintainers of "+rec.QualifiedName()+" blocked you")
		return
	}
	st, err := s.AgreeCLA(r.Context(), rec, req.Base, u.ULID, req.Blob)
	switch {
	case errors.Is(err, ErrNoCLA):
		writeErr(w, 409, "no_cla", err.Error())
	case errors.Is(err, ErrCLAChanged):
		writeErrDetails(w, 409, "cla_changed", err.Error(), map[string]any{"blob": st.Blob})
	case err != nil:
		writeInternalErr(r.Context(), w, "cla", err)
	default:
		writeJSON(w, 200, st)
	}
}
