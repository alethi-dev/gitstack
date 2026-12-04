package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/views"
)

// Moderation for a public repo's maintainers: block a user, which drops their
// lanes, hides their comments and refuses their pushes and comments on the
// repo; and hide a comment. Blocking is a repo owner's call (PermAdmin);
// hiding a comment is any maintainer's (PermWrite).

// registerModerationRoutes mounts the block list and comment hiding on the
// per-repo subtree.
func (s *Server) registerModerationRoutes(r chi.Router) {
	r.With(s.requirePerm(authz.PermAdmin)).Get("/blocks", s.handleBlocksList)
	r.With(s.requirePerm(authz.PermAdmin)).Post("/blocks", s.handleBlockUser)
	r.With(s.requirePerm(authz.PermAdmin)).Delete("/blocks/{user}", s.handleUnblockUser)
	r.With(s.requirePerm(authz.PermWrite)).Post("/comments/{comment_id}/hide", s.handleCommentHide(true))
	r.With(s.requirePerm(authz.PermWrite)).Post("/comments/{comment_id}/unhide", s.handleCommentHide(false))
}

// userRef resolves a handle or ULID to a user.
func (s *Server) userRef(ctx context.Context, ref string) (*users.User, bool) {
	if ulid.Valid(ref) {
		return s.users.ByULID(ctx, ref)
	}
	return s.users.ByHandle(ctx, ref)
}

func (s *Server) handleBlocksList(w http.ResponseWriter, r *http.Request) {
	rec := ctxRepo(r)
	list, err := s.blocks.List(r.Context(), rec.Namespace, rec.Name)
	if err != nil {
		writeInternalErr(r.Context(), w, "blocks", err)
		return
	}
	writeJSON(w, 200, map[string]any{"blocks": list})
}

// Refusals of BlockUser and UnblockUser, which the JSON API and the repo
// settings page each word their own way.
var (
	ErrUnknownUser = errors.New("no such user")
	ErrCannotBlock = errors.New("you cannot block yourself or someone with write access; remove their access first")
	ErrNotBlocked  = errors.New("that user is not blocked")
)

// BlockUser blocks the user ref (a handle or ULID) on rec for actor, and
// drops their lanes there. Someone with write cannot be blocked: remove
// their access first. The caller checks actor may (PermAdmin).
func (s *Server) BlockUser(ctx context.Context, rec *registry.Repo, actor *users.User, ref string) (*users.User, gitserver.DropLanesResult, error) {
	target, ok := s.userRef(ctx, ref)
	if !ok || target == nil {
		return nil, gitserver.DropLanesResult{}, ErrUnknownUser
	}
	if target.ULID == actor.ULID || authz.CanWrite(s.withOrgMemberships(ctx, target), rec) {
		return nil, gitserver.DropLanesResult{}, ErrCannotBlock
	}
	if err := s.blocks.Block(ctx, rec.Namespace, rec.Name, target.ULID, actor.ULID); err != nil {
		return nil, gitserver.DropLanesResult{}, err
	}
	dropped, err := s.gitStacks().DropLanes(ctx, gitserver.DropLanesRequest{
		Repo: repoID(rec), OwnerULID: target.ULID, ActorULID: actor.ULID, Reason: "the contributor was blocked"})
	s.publishDroppedLanes(rec, dropped)
	return target, dropped, err
}

// UnblockUser lifts the block of the user ref on rec.
func (s *Server) UnblockUser(ctx context.Context, rec *registry.Repo, ref string) (*users.User, error) {
	target, ok := s.userRef(ctx, ref)
	if !ok || target == nil {
		return nil, ErrUnknownUser
	}
	found, err := s.blocks.Unblock(ctx, rec.Namespace, rec.Name, target.ULID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrNotBlocked
	}
	return target, nil
}

// BlockedUsers lists the users blocked on rec for its settings page, by
// handle (a deleted account by ULID), each with the day of their block.
func (s *Server) BlockedUsers(ctx context.Context, rec *registry.Repo) ([]views.RepoSettingsBlocked, error) {
	list, err := s.blocks.List(ctx, rec.Namespace, rec.Name)
	if err != nil {
		return nil, err
	}
	out := make([]views.RepoSettingsBlocked, 0, len(list))
	for _, b := range list {
		row := views.RepoSettingsBlocked{Handle: b.UserULID, Since: b.CreatedAt}
		if len(row.Since) > len(time.DateOnly) {
			row.Since = row.Since[:len(time.DateOnly)]
		}
		if u, ok := s.users.ByULID(ctx, b.UserULID); ok && u != nil {
			row.Handle = u.Handle
		}
		out = append(out, row)
	}
	return out, nil
}

// handleBlockUser blocks {"user": "<handle or ulid>"} and drops their
// lanes.
func (s *Server) handleBlockUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		User string `json:"user"`
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err := json.Unmarshal(raw, &req); err != nil || req.User == "" {
		writeErr(w, 400, "bad_request", `want {"user": "<handle>"}`)
		return
	}
	target, dropped, err := s.BlockUser(r.Context(), ctxRepo(r), ctxUser(r), req.User)
	switch {
	case errors.Is(err, ErrUnknownUser):
		writeErr(w, 404, "unknown_user", err.Error())
	case errors.Is(err, ErrCannotBlock):
		writeErr(w, 409, "cannot_block", err.Error())
	case target == nil && err != nil:
		writeInternalErr(r.Context(), w, "blocks", err)
	case err != nil:
		writeStackErr(r.Context(), w, "drop_lanes", err)
	default:
		writeJSON(w, 200, map[string]any{"blocked": target.ULID, "lanes_dropped": dropped.Lanes, "reviews_abandoned": dropped.Abandoned})
	}
}

func (s *Server) handleUnblockUser(w http.ResponseWriter, r *http.Request) {
	target, err := s.UnblockUser(r.Context(), ctxRepo(r), chi.URLParam(r, "user"))
	switch {
	case errors.Is(err, ErrUnknownUser):
		writeErr(w, 404, "unknown_user", err.Error())
	case errors.Is(err, ErrNotBlocked):
		writeErr(w, 404, "not_blocked", err.Error())
	case err != nil:
		writeInternalErr(r.Context(), w, "blocks", err)
	default:
		writeJSON(w, 200, map[string]any{"unblocked": target.ULID})
	}
}

// handleCommentHide hides (or shows again) a comment on the review named
// by ?review_id=, and answers with the review's aggregate.
func (s *Server) handleCommentHide(hide bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		rec := ctxRepo(r)
		cmtID := chi.URLParam(r, "comment_id")
		reviewID := r.URL.Query().Get("review_id")
		if !ulid.Valid(cmtID) || !reviewid.Valid(reviewID) {
			writeErr(w, 400, "bad_request", "comment_id and review_id required")
			return
		}
		if _, err := s.reviewWrites.Comment(ctx, repoID(rec), reviewID, cmtID); err != nil {
			if errors.Is(err, gitserver.ErrCommentNotFound) {
				writeErr(w, 404, "unknown_comment", "comment not found")
				return
			}
			writeInternalErr(r.Context(), w, "comment", err)
			return
		}
		var err error
		if hide {
			err = s.blocks.Hide(ctx, rec.Namespace, rec.Name, cmtID, ctxUser(r).ULID)
		} else {
			_, err = s.blocks.Unhide(ctx, rec.Namespace, rec.Name, cmtID)
		}
		if err != nil {
			writeInternalErr(r.Context(), w, "moderation", err)
			return
		}
		writeAggregateResponse(w, r, s, rec.Namespace, rec.Name, reviewID, 200)
	}
}

// dropUserLanes drops userULID's lanes in every repo that has any, and
// forgets their blocks and new-account counts: the clean-up of an account
// deletion. Best-effort: a repo whose lanes cannot be read or dropped is
// logged and skipped, since the account is gone either way. It returns the
// dropped lanes as "ns/name:key".
func (s *Server) dropUserLanes(ctx context.Context, userULID, reason string) []string {
	var dropped []string
	for _, rec := range s.repos.List(ctx) {
		lanes, err := s.reviews.Lanes(ctx, repoID(&rec))
		if err != nil {
			log.WarnContext(ctx, "drop user lanes: list", "repo", rec.QualifiedName(), "err", err)
			continue
		}
		owns := false
		for _, l := range lanes {
			owns = owns || l.OwnerULID == userULID
		}
		if !owns {
			continue
		}
		res, err := s.gitStacks().DropLanes(ctx, gitserver.DropLanesRequest{Repo: repoID(&rec), OwnerULID: userULID, Reason: reason})
		s.publishDroppedLanes(&rec, res)
		if err != nil {
			log.WarnContext(ctx, "drop user lanes", "repo", rec.QualifiedName(), "err", err)
			continue
		}
		for _, k := range res.Lanes {
			dropped = append(dropped, rec.QualifiedName()+":"+k)
		}
	}
	if err := s.blocks.ForgetUser(ctx, userULID); err != nil {
		log.WarnContext(ctx, "drop user lanes: forget blocks", "user", userULID, "err", err)
	}
	if err := s.cla.ForgetUser(ctx, userULID); err != nil {
		log.WarnContext(ctx, "drop user lanes: forget CLA agreements", "user", userULID, "err", err)
	}
	if err := s.newAccounts.Forget(ctx, userULID); err != nil {
		log.WarnContext(ctx, "drop user lanes: forget counts", "user", userULID, "err", err)
	}
	return dropped
}

// dropAllLanes drops every lane of rec (refs and open reviews), for a
// repo made private, and returns how many it dropped.
func (s *Server) dropAllLanes(ctx context.Context, rec *registry.Repo, actorULID string) int {
	res, err := s.gitStacks().DropLanes(ctx, gitserver.DropLanesRequest{Repo: repoID(rec), AllOwners: true, ActorULID: actorULID,
		Reason: "the repository was made private"})
	s.publishDroppedLanes(rec, res)
	if err != nil {
		log.WarnContext(ctx, "private repo: drop lanes", "repo", rec.QualifiedName(), "err", err)
	}
	return len(res.Lanes)
}

// publishDroppedLanes sends the live events an abandon sends for each
// review DropLanes abandoned, so its open pages refresh.
func (s *Server) publishDroppedLanes(rec *registry.Repo, res gitserver.DropLanesResult) {
	for _, id := range res.Abandoned {
		lane := res.AbandonedOn[id]
		s.publishReviewEventOnBranch(rec.RepoID(), lane, id, "review.abandoned", map[string]any{"review_id": id})
		s.publishReviewEventOnBranch(rec.RepoID(), lane, id, "review.stack_changed", map[string]any{"branch": lane, "review_id": id})
	}
}
