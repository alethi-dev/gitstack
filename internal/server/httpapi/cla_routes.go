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

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/reviewid"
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
// callerULID ("" for nobody). reviewID names the review whose land the
// CLA is for, "" for none: with a policy.star the CLA is what the script's
// signed() asks of that review (claPath), so without one there is none.
func (s *Server) CLAState(ctx context.Context, rec *registry.Repo, base, callerULID, reviewID string) (CLA, error) {
	if base == "" {
		base = rec.BaseBranch()
	}
	out := CLA{Base: base}
	ref := "refs/heads/" + base
	var err error
	if out.Path, err = s.claPath(ctx, rec, base, ref, reviewID); err != nil {
		return out, err
	}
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

// claPath is the agreement file a land of review reviewID into base needs:
// policy.toml's cla key, or, when base has a policy.star in force, the
// signed() path the script returns for the review (reviewpolicy.SignedPath,
// as the land gate reads it from the landing reviews). "" for none, and
// for no review (or one on another base) under a script. A script that
// fails on the review asks for none here: its land is refused anyway.
func (s *Server) claPath(ctx context.Context, rec *registry.Repo, base, ref, reviewID string) (string, error) {
	files, err := s.settings.ReadConfig(ctx, repoID(rec), ref, reviewpolicy.ConfigPaths)
	if err != nil {
		return "", err
	}
	if files[policyscript.Path] == nil {
		return reviewpolicy.CLAPath(files[reviewpolicy.PolicyPath]), nil
	}
	f, _ := reviewpolicy.FileFromConfig(files, rec)
	if !f.HasScript() || reviewID == "" {
		return "", nil
	}
	loaded, err := s.reviews.Review(ctx, repoID(rec), reviewID)
	if errors.Is(err, gitserver.ErrReviewNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	rev := &loaded.Review
	if rev.BaseBranch != base {
		return "", nil
	}
	prAuthors := func() []string {
		return reviewpolicy.NewPRAuthors(s.users).WithReviews(s.reviewLoader(repoID(rec))).Of(ctx, rev)
	}
	script := s.reviewScriptFuncs(ctx, rec, f, rev, prAuthors, s.onceTouches(ctx, rec, rev)).Script
	res, err := script()
	switch {
	case errors.Is(err, reviewpolicy.ErrChangeUnavailable) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		return "", err
	case err != nil:
		return "", nil
	}
	return reviewpolicy.SignedPath(res), nil
}

// AgreeCLA records userULID agreeing to rec's CLA as base has it, for
// review reviewID's land ("" for none; CLAState). A non-empty blob must be
// the one base has: what the caller read.
func (s *Server) AgreeCLA(ctx context.Context, rec *registry.Repo, base, userULID, blob, reviewID string) (CLA, error) {
	st, err := s.CLAState(ctx, rec, base, userULID, reviewID)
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

// handleCLAGet serves GET /api/v1/repos/{ns}/{name}/cla[?base=][&review=]:
// the CLA and whether the caller agreed to it. review names the review
// whose land it is for, which a repo with a policy.star needs (CLAState).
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
	reviewID := r.URL.Query().Get("review")
	if reviewID != "" && !reviewid.Valid(reviewID) {
		writeErr(w, 400, "bad_request", "invalid review id")
		return
	}
	st, err := s.CLAState(r.Context(), ctxRepo(r), base, callerULID, reviewID)
	if err != nil {
		writeInternalErr(r.Context(), w, "cla", err)
		return
	}
	writeJSON(w, 200, st)
}

// handleCLAAgree serves POST /api/v1/repos/{ns}/{name}/cla/agree with an
// optional {"base": "<branch>", "blob": "<sha>", "review": "<id>"}: the
// caller agrees to the CLA on base (the repo's base branch by default) for
// review's land (CLAState). Giving blob, the one they read from GET
// .../cla, refuses with cla_changed when the file changed since.
func (s *Server) handleCLAAgree(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Base   string `json:"base"`
		Blob   string `json:"blob"`
		Review string `json:"review"`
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
	if req.Review != "" && !reviewid.Valid(req.Review) {
		writeErr(w, 400, "bad_request", "invalid review id")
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
	st, err := s.AgreeCLA(r.Context(), rec, req.Base, u.ULID, req.Blob, req.Review)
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
