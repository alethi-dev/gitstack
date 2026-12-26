package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/scopedtokens"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
)

// A lane contributor works their own lane through the API as a writer works a
// branch: carve, retitle, split, fold, reorder, abandon, rebase, describe and
// commit. requireWriteOrOwnLane admits a writer to such a route as
// requirePerm(PermWrite) did, and a lane contributor (authz.PermLanePush)
// only when the stack the request names is their own lane.

// laneBodyLimit bounds how much of a stack operation's JSON body the gate
// reads for the stack it names.
const laneBodyLimit = 64 << 10

// stackOfRequest names the stack (by key) a request acts on. ok false
// answers 400 with msg.
type stackOfRequest func(s *Server, r *http.Request) (key string, ok bool, msg string)

// requireWriteOrOwnLane is the route gate described above.
func (s *Server) requireWriteOrOwnLane(stackOf stackOfRequest) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if sp, ok := scopedOf(r); ok {
				s.scopedStackOp(w, r, sp, stackOf, next)
				return
			}
			u, rec := ctxUser(r), ctxRepo(r)
			if authz.CanWrite(u, rec) {
				next.ServeHTTP(w, r)
				return
			}
			if !authz.CanLanePush(u, rec) {
				if u == nil {
					s.deny(w, r)
					return
				}
				writeErr(w, 403, "forbidden", "")
				return
			}
			key, ok, msg := stackOf(s, r)
			if !ok {
				writeErr(w, 400, "bad_request", msg)
				return
			}
			if !ownLane(key, u) {
				writeErr(w, 403, "lane_only", "without write on "+rec.QualifiedName()+" you can change only your own lane's stacks")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// scopedStackOp is requireWriteOrOwnLane for a request made with a scoped
// token. Only the stack operations the token's push scope covers
// (isScopedStackOp: create a review, describe a branch, abandon or retitle
// a review) are let through, and only when the token has push, its user
// can still write the repo, and the stack the request acts on is a branch
// one of the token's patterns matches, never the base branch or a lane.
func (s *Server) scopedStackOp(w http.ResponseWriter, r *http.Request, sp scopedPrincipal, stackOf stackOfRequest, next http.Handler) {
	u, rec, tok := ctxUser(r), ctxRepo(r), sp.Token
	ctx := r.Context()
	if !isScopedStackOp(r) || !tok.Has(scopedtokens.ScopePush) {
		writeErr(w, 403, "token_scope", s.scopedRefusal(ctx, tok, "it cannot be used for "+r.Method+" "+r.URL.Path))
		return
	}
	if !authz.CanWrite(u, rec) {
		writeErr(w, 403, "forbidden", "the token's user no longer has write access to "+rec.QualifiedName())
		return
	}
	key, ok, msg := stackOf(s, r)
	if !ok {
		writeErr(w, 400, "bad_request", msg)
		return
	}
	switch {
	case key == "":
		writeErr(w, 403, "token_scope", s.scopedRefusal(ctx, tok, "the request names no branch it may change"))
	case key == rec.BaseBranch():
		writeErr(w, 403, "token_scope", s.scopedRefusal(ctx, tok, "it may not change "+key+", the base branch"))
	case !tok.MatchesBranch(key):
		writeErr(w, 403, "token_scope", s.scopedRefusal(ctx, tok, "it may not change "+key))
	default:
		next.ServeHTTP(w, r)
	}
}

// reviewStack is the stack of the review in the URL's {review_id}.
func reviewStack(s *Server, r *http.Request) (string, bool, string) {
	return stackOfReview(s, r, chi.URLParam(r, "review_id"))
}

func stackOfReview(s *Server, r *http.Request, id string) (string, bool, string) {
	if !reviewid.Valid(id) {
		return "", false, "review_id must match ^R[0-9]+$"
	}
	loaded, err := s.reviews.Review(r.Context(), repoID(ctxRepo(r)), id)
	if err != nil {
		// The handler answers an unknown review its own way; nobody owns
		// a lane here, so the gate refuses as for any other stack.
		return "", true, ""
	}
	return loaded.Review.BranchName, true, ""
}

// urlBranchStack is the stack in the URL's {branch}.
func urlBranchStack(_ *Server, r *http.Request) (string, bool, string) {
	branch, err := url.PathUnescape(chi.URLParam(r, "branch"))
	if err != nil {
		return "", false, "malformed branch name"
	}
	return branch, true, ""
}

// bodyStack is the stack named by the JSON body's field, read without
// consuming the body (at most limit bytes). A review-id field names the
// review's stack.
func bodyStack(field string, isReview bool, limit int64) stackOfRequest {
	return func(s *Server, r *http.Request) (string, bool, string) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, limit))
		if err != nil {
			return "", false, "unreadable body"
		}
		r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(raw), r.Body))
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			return "", false, "invalid JSON"
		}
		// The handler decodes keys without case, so a second spelling of
		// field would let it act on a stack the gate never read.
		for k := range body {
			if k != field && strings.EqualFold(k, field) {
				return "", false, "name " + field + " once, in lower case"
			}
		}
		v, _ := body[field].(string)
		if isReview {
			return stackOfReview(s, r, v)
		}
		return v, true, ""
	}
}

// laneJSON is one lane in GET /lanes.
type laneJSON struct {
	Key         string             `json:"key"`
	Name        string             `json:"name"`
	Owner       aggregate.Identity `json:"owner"`
	Branch      string             `json:"branch"`
	TipSHA      string             `json:"tip_sha,omitempty"`
	HasManifest bool               `json:"has_manifest"`
}

// handleLanesList serves GET /api/v1/repos/{ns}/{name}/lanes: the repo's
// contributor lanes with their owners, shown as @handle/branch. ?owner=
// (a handle or ULID) narrows it to one contributor. Readable by anyone
// who can read the repo: lanes are on public repos, and review data is
// public there.
func (s *Server) handleLanesList(w http.ResponseWriter, r *http.Request) {
	rec := ctxRepo(r)
	ctx := r.Context()
	owner := ""
	if q := r.URL.Query().Get("owner"); q != "" {
		u, ok := s.userRef(ctx, q)
		if !ok || u == nil {
			writeJSON(w, 200, map[string]any{"lanes": []laneJSON{}})
			return
		}
		owner = u.ULID
	}
	lanes, err := s.reviews.Lanes(r.Context(), repoID(rec))
	if err != nil {
		writeInternalErr(r.Context(), w, "lanes", err)
		return
	}
	out := []laneJSON{}
	for _, l := range lanes {
		if owner != "" && l.OwnerULID != owner {
			continue
		}
		id := s.resolveIdentity(ctx, l.OwnerULID)
		out = append(out, laneJSON{Key: l.Key, Name: "@" + id.Handle + "/" + l.Branch, Owner: id,
			Branch: l.Branch, TipSHA: l.TipSHA, HasManifest: l.HasManifest})
	}
	writeJSON(w, 200, map[string]any{"lanes": out})
}
