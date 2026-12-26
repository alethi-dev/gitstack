package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/scopedtokens"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

func (s *Server) handleRepoCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Namespace  string `json:"namespace"`
		Name       string `json:"name"`
		Visibility string `json:"visibility,omitempty"`
		Seed       bool   `json:"seed,omitempty"`
		// FirstReview starts the repo's review numbers there (R5000).
		FirstReview int `json:"first_review,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	if req.Namespace == "" || req.Name == "" {
		writeErr(w, 400, "bad_request", "namespace and name required")
		return
	}
	if _, err := s.CreateRepo(r.Context(), uiserver.RepoCreateRequest{
		Caller: ctxUser(r), Namespace: req.Namespace, Name: req.Name,
		Visibility: req.Visibility, Seed: req.Seed, FirstReview: req.FirstReview,
	}); err != nil {
		writeGitHubRepoError(r.Context(), w, err)
		return
	}
	writeJSON(w, 200, map[string]string{
		// Derive the clone URL from the request host/scheme, not s.cfg.Listen
		// (the bind address, e.g. 0.0.0.0:8080), so the URL we hand back is one
		// the caller can actually clone from.
		"clone_url": cloneURLFor(r, req.Namespace, req.Name),
	})
}

// CreateRepo creates the GitStack-hosted repo req.Namespace/req.Name for
// req.Caller, with no GitHub repository: the one create behind gs repo
// create (POST /api/v1/repos) and the web create card's GitStack-only
// create. The namespace must be the caller's own or an org they belong to
// (validateRepoCreateOwner), and its plan's repo limit applies. A refusal
// is a *uiserver.GitHubRepoError carrying the JSON envelope the API writes.
func (s *Server) CreateRepo(ctx context.Context, req uiserver.RepoCreateRequest) (registry.Repo, error) {
	visibility := registry.VisibilityPrivate
	if req.Visibility != "" {
		v := registry.Visibility(req.Visibility)
		if !registry.ValidVisibility(v) {
			return registry.Repo{}, githubRepoRefusal(http.StatusBadRequest, "invalid_visibility", "visibility must be 'public' or 'private'")
		}
		visibility = v
	}
	if !validFirstReview(req.FirstReview) && req.FirstReview != 0 {
		return registry.Repo{}, githubRepoRefusal(http.StatusBadRequest, "invalid_first_review", firstReviewRange)
	}
	owner, err := s.validateRepoCreateOwner(ctx, req.Namespace, req.Caller)
	if err != nil {
		return registry.Repo{}, ownerRefusal(err)
	}
	if s.repoQuotaExceeded(ctx, req.Namespace) {
		return registry.Repo{}, planRequiredRefusal(req.Namespace, plans.FeatureRepoLimit, repoLimitMsg)
	}
	if visibility == registry.VisibilityPrivate {
		if refusal := s.trialCreateRefusal(ctx, req.Namespace, req.Caller, trialKeepCreate); refusal != nil {
			return registry.Repo{}, refusal
		}
	}
	// Admission gate: the git-subprocess work below (init --bare plus
	// the seeding plumbing) runs inside the bounded create/import pool so a
	// burst of first-repo creates queues and backpressures instead of
	// fork-bombing the host.
	release, refusal := s.admitCreateImport(ctx, req.Namespace, req.Name, userPrincipal(req.Caller.ULID))
	if refusal != nil {
		return registry.Repo{}, refusal
	}
	defer release()
	// A fresh stable id: the git side places the repo by it, so a repo
	// deleted and created again under this name starts from a new folder.
	id, err := registry.NewID()
	if err != nil {
		return registry.Repo{}, githubRepoFailure("repo_id", err)
	}
	rec := registry.Repo{
		ID:            id,
		Namespace:     req.Namespace,
		Name:          req.Name,
		OwnerULID:     owner.ULID,
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		Visibility:    visibility,
		DefaultBranch: "main",
	}
	if err := s.repos.Create(ctx, rec); err != nil {
		switch {
		case errors.Is(err, registry.ErrAlreadyExists):
			return registry.Repo{}, githubRepoRefusal(http.StatusConflict, "already_exists", err.Error())
		case errors.Is(err, registry.ErrInvalidName), errors.Is(err, registry.ErrInvalidNS):
			return registry.Repo{}, githubRepoRefusal(http.StatusBadRequest, "invalid_name", err.Error())
		default:
			return registry.Repo{}, githubRepoFailure("store", err)
		}
	}

	created := false
	defer func() {
		if !created {
			_ = s.repos.Delete(ctx, req.Namespace, req.Name)
		}
	}()
	err = s.lifecycle.CreateRepo(ctx, gitserver.CreateRepoRequest{
		Repo: rec.RepoID(),
		Seed: req.Seed,
	})
	var step *gitserver.StepError
	switch {
	case errors.Is(err, gitserver.ErrRepoExists):
		// Something already sits at the fresh id's place, which only an
		// operator's hand could have put there. Refuse loudly rather than
		// adopt it; the rollback above removes only the registry row we
		// just wrote, never the directory.
		return registry.Repo{}, githubRepoRefusal(http.StatusConflict, "leftover_repo_dir",
			"a leftover repository occupies this name; ask the operator to inspect and remove it")
	case errors.As(err, &step):
		return registry.Repo{}, githubRepoFailure(step.Step, step.Err)
	case errors.Is(err, gitserver.ErrRepoNotFound):
		return registry.Repo{}, githubRepoFailure("path", err)
	case err != nil:
		return registry.Repo{}, githubRepoFailure("git_init", err)
	}
	// The first review number is part of the create: a repo never exists
	// without it, so one that cannot be given it is removed again.
	if err := s.raiseFirstReview(ctx, rec, req.FirstReview); err != nil {
		if derr := s.lifecycle.DeleteRepo(context.WithoutCancel(ctx), rec.RepoID()); derr != nil {
			log.WarnContext(ctx, "repo create: remove the repo whose first review number failed", "repo", rec.QualifiedName(), "err", derr)
		}
		return registry.Repo{}, githubRepoFailure("first_review", err)
	}
	created = true

	s.analytics.Capture(owner.ULID, "repo_created", map[string]any{
		"namespace":  req.Namespace,
		"visibility": string(visibility),
		"seed":       req.Seed,
	})
	return rec, nil
}

// handleRepoList returns repos the caller can read.
func (s *Server) handleRepoList(w http.ResponseWriter, r *http.Request) {
	me := ctxUser(r)
	all := s.repos.List(r.Context())
	type item struct {
		Namespace       string             `json:"namespace"`
		Name            string             `json:"name"`
		QualifiedName   string             `json:"qualified_name"`
		Owner           aggregate.Identity `json:"owner"`
		DefaultBranch   string             `json:"default_branch"`
		MainSHA         string             `json:"main_sha"`
		OpenReviewCount int                `json:"open_review_count"`
	}
	out := []item{}
	for _, rec := range all {
		if err := gsrepo.Validate(rec.Namespace, rec.Name); err != nil {
			continue
		}
		if !authz.CanRead(me, &rec) {
			continue
		}
		defaultBranch := rec.BaseBranch()
		repo := rec.RepoID()
		mainSHA := ""
		if refs, err := s.git.Refs(r.Context(), repo); err == nil {
			for _, b := range refs.Branches {
				if b.Name == defaultBranch {
					mainSHA = b.SHA
					break
				}
			}
		}
		openReviews, err := s.reviews.ListReviews(r.Context(), repo, store.Filter{Status: store.StatusOpen})
		count := 0
		if err == nil {
			count = len(openReviews)
		}
		out = append(out, item{
			Namespace:       rec.Namespace,
			Name:            rec.Name,
			QualifiedName:   rec.QualifiedName(),
			Owner:           s.resolveIdentity(r.Context(), rec.OwnerULID),
			DefaultBranch:   defaultBranch,
			MainSHA:         mainSHA,
			OpenReviewCount: count,
		})
	}
	writeJSON(w, 200, out)
}

// repoReadResponse is what anyone who can read the repo learns from
// GET /api/v1/repos/{ns}/{name}: its name, owner, visibility and default
// branch, all of which the repo's pages already show a reader.
func (s *Server) repoReadResponse(ctx context.Context, rec *registry.Repo) map[string]any {
	return map[string]any{
		"namespace":      rec.Namespace,
		"name":           rec.Name,
		"qualified_name": rec.QualifiedName(),
		"owner":          s.resolveIdentity(ctx, rec.OwnerULID),
		"created_at":     rec.CreatedAt,
		"visibility":     rec.Visibility,
		"default_branch": rec.BaseBranch(),
		"archived":       rec.Archived(),
		"archived_at":    rec.ArchivedAt,
	}
}

// repoResponse is the repo admin's envelope, returned by handleRepoGet to
// an admin and by handleRepoSetVisibility: the reader's fields plus the
// management detail, the GitHub mirror link (with its App installation)
// and the collaborator access list.
func (s *Server) repoResponse(ctx context.Context, rec *registry.Repo) map[string]any {
	type collab struct {
		aggregate.Identity
		Role string `json:"role"`
	}
	collabs := []collab{}
	for _, u := range rec.OwnerCollabs {
		collabs = append(collabs, collab{Identity: s.resolveIdentity(ctx, u), Role: string(registry.RoleOwner)})
	}
	for _, u := range rec.WriteCollabs {
		collabs = append(collabs, collab{Identity: s.resolveIdentity(ctx, u), Role: string(registry.RoleWrite)})
	}
	for _, u := range rec.ReadCollabs {
		collabs = append(collabs, collab{Identity: s.resolveIdentity(ctx, u), Role: string(registry.RoleRead)})
	}
	out := s.repoReadResponse(ctx, rec)
	out["github_mirror"] = githubMirrorResponse(rec.GitHubLink)
	out["collaborators"] = collabs
	// Whether this repo took over a renamed repo's name: while it has,
	// pushes of unrelated history are refused (gitcallbacks). Where that
	// repo went is not said here: its admins may not be this repo's.
	names, err := s.repos.TakenOver(ctx, rec.ID)
	out["unrelated_history_check"] = err == nil && len(names) > 0
	return out
}

// handleRepoGet serves GET /api/v1/repos/{ns}/{name} to anyone who can read
// the repo (repoCtx answers anyone else as if it did not exist). A repo
// admin gets the full envelope (repoResponse); every other reader gets
// repoReadResponse, with no github_mirror or collaborators key.
//
// Both carry the caller's permission: admin, write, lane (signed in,
// without write, on a public repo: they push stacks into their own lane,
// refs/lanes/<their ulid>/*) or read.
//
// A scoped token gets the reader's envelope whatever its user may do, and
// its own permission: write for a token with push whose user can write,
// read otherwise.
func (s *Server) handleRepoGet(w http.ResponseWriter, r *http.Request) {
	rec := ctxRepo(r)
	u := ctxUser(r)
	out := s.repoReadResponse(r.Context(), rec)
	if sp, ok := scopedOf(r); ok {
		out["permission"] = "read"
		if sp.Token.Has(scopedtokens.ScopePush) && authz.CanWrite(u, rec) {
			out["permission"] = "write"
		}
		writeJSON(w, 200, out)
		return
	}
	if authz.CanAdmin(u, rec) {
		out = s.repoResponse(r.Context(), rec)
	}
	out["permission"] = callerPermission(u, rec)
	writeJSON(w, 200, out)
}

// callerPermission is u's role on rec, for the repo envelope.
func callerPermission(u *users.User, rec *registry.Repo) string {
	switch {
	case authz.CanAdmin(u, rec):
		return "admin"
	case authz.CanWrite(u, rec):
		return "write"
	case authz.CanLanePush(u, rec):
		return "lane"
	}
	return "read"
}

// handleRepoSetVisibility flips Repo.Visibility (PATCH with "visibility",
// handleRepoPatch). Requires admin permission on the repo, which
// authz.CanAdmin grants to site admins and to the repo owner.
// Body: { "visibility": "public" | "private" }. On success, returns the same
// envelope as handleRepoGet.
func (s *Server) handleRepoSetVisibility(w http.ResponseWriter, r *http.Request, req repoPatch) {
	rec := ctxRepo(r)
	v := registry.Visibility(*req.Visibility)
	if !registry.ValidVisibility(v) {
		writeErr(w, 400, "invalid_visibility", "visibility must be 'public' or 'private'")
		return
	}
	// Going private would otherwise sidestep the collaborator gate (build a
	// public repo with many collaborators, then flip it private). The check is
	// namespace-wide, on the union of this repo's users with the namespace's
	// existing members — flipping a repo private both adds its collaborators
	// and, for an org whose repos were all public until now, starts counting
	// the org's members. An already-private namespace over the cap is not gated
	// here because the gate is on the transition; the read-only check
	// (billing.Resolver.ReadOnly) is what catches it.
	if s.planEnforced() && v == registry.VisibilityPrivate && rec.Visibility != registry.VisibilityPrivate {
		flipping := *rec
		flipping.Visibility = registry.VisibilityPrivate
		set, counted := s.namespaceMemberSet(r.Context(), rec.Namespace, &flipping)
		ent := s.entitlementsForNamespace(r.Context(), rec.Namespace)
		if counted && !ent.AllowsMemberCount(len(set)) {
			writePlanRequired(w, rec.Namespace, plans.FeaturePrivateCollaborators,
				"Making this repo private would put more members on your private repos than your plan allows (Free 3, Pro 10). Move to Pro for 10, or email dev@alethi.dev about the Enterprise plan for a larger team.")
			return
		}
	}
	if v == registry.VisibilityPrivate && rec.Visibility != registry.VisibilityPrivate {
		if refusal := s.trialCreateRefusal(r.Context(), rec.Namespace, ctxUser(r), trialKeepFlip); refusal != nil {
			writeErrDetails(w, refusal.Status, refusal.Code, refusal.Message, refusal.Details)
			return
		}
	}
	var lanes []gitserver.Lane
	if v == registry.VisibilityPrivate && rec.Visibility != registry.VisibilityPrivate {
		var err error
		if lanes, err = s.reviews.Lanes(r.Context(), repoID(rec)); err != nil {
			writeInternalErr(r.Context(), w, "lanes", err)
			return
		}
		if len(lanes) > 0 && !req.DropLanes {
			writeErrDetails(w, 409, "lanes_open", "making the repo private drops its contributors' lanes; confirm with drop_lanes",
				map[string]any{"lanes": len(lanes), "required_action": "send drop_lanes: true"})
			return
		}
	}
	if err := s.repos.SetVisibility(r.Context(), rec.Namespace, rec.Name, v); err != nil {
		switch {
		case errors.Is(err, registry.ErrNotFound):
			writeErr(w, 404, "not_found", "repo not found")
		case errors.Is(err, registry.ErrInvalidVisibility):
			writeErr(w, 400, "invalid_visibility", err.Error())
		default:
			writeInternalErr(r.Context(), w, "store", err)
		}
		return
	}
	// Build the response from the captured rec plus the just-validated v,
	// avoiding a TOCTOU re-read that could surface a confusing 500 if the
	// repo is concurrently deleted between SetVisibility and Get.
	recCopy := *rec
	recCopy.Visibility = v
	s.auditIfAdmin(r, "repo.visibility", "repo", rec.Namespace+"/"+rec.Name, map[string]any{"visibility": string(v)})
	resp := s.repoResponse(r.Context(), &recCopy)
	if v == registry.VisibilityPrivate && rec.Visibility != registry.VisibilityPrivate {
		// Every lane goes now that the repo is private, under the repo
		// lock: the ones counted above were an estimate, and a lane push
		// admitted before the flip is authorized again under that lock.
		if dropped := s.dropAllLanes(r.Context(), &recCopy, ctxUser(r).ULID); dropped > 0 || len(lanes) > 0 {
			resp["lanes_dropped"] = dropped
		}
	}
	writeJSON(w, 200, resp)
}

// deleteRepoStorage removes one repo everywhere it lives, in this order: the
// git side deletes the repo's id folder under the repo lock
// (lifecycle.DeleteRepo), then the registry row goes, then the cached sizes
// are invalidated, then the mirror queue forgets its lease bases.
//
// Disk goes first so the helper is re-entrant: the registry row is the key
// every safety gate reads (owns_repos, the cascade re-list, EnsureOrg's
// occupied-namespace guard), so it must outlive the folder. If the disk
// delete fails the row survives, the gates keep refusing, and a retry
// finishes the job.
//
// The git side removes the directory under the repo lock, like every other
// bare-dir writer, so a collaborator's in-flight land/pull/push cannot write
// refs under the removal (the deleted user's creds are revoked, but their
// collaborators' are not). The registry row and the cached sizes go right
// after it lets go; a push that slips in between finds no repo on disk.
func (s *Server) deleteRepoStorage(ctx context.Context, ns, name string) error {
	if err := gsrepo.Validate(ns, name); err != nil {
		return fmt.Errorf("path %s/%s: %w", ns, name, err)
	}
	// The repo's folder is placed by its stable id, which only the row
	// holds. With no row there is nothing of this name on disk to remove:
	// a folder left without its row is an orphan for the operator.
	rec, found := s.repos.Get(ctx, ns, name)
	if found {
		if err := s.lifecycle.DeleteRepo(context.Background(), rec.RepoID()); err != nil {
			return fmt.Errorf("fs remove %s/%s: %w", ns, name, err)
		}
	}
	if err := s.repos.Delete(ctx, ns, name); err != nil {
		return fmt.Errorf("store delete %s/%s: %w", ns, name, err)
	}
	// Free the bytes in the pool gate's view immediately. Deleting a repo is
	// the remediation the read-only refusal instructs ("Upgrade, export, or
	// delete repos"), and this is the ONE staleness window in the storage
	// design that OVER-counts and therefore REFUSES: without this the user
	// who just did what they were told keeps getting the same refusal for a
	// full storage.TTL. Invalidate drops the repo entry and its namespace
	// rollup together.
	//
	// Placed AFTER the registry delete so a re-measure racing this call
	// cannot re-add the row it just dropped.
	s.storageCounter().Invalidate(ns, name)
	// Drop the mirror queue's cached lease bases last: a recreate under this
	// ns/name must reseed from the (FK-cascaded, now empty) per-ref rows
	// instead of leasing on the dead incarnation's tips. Runs after the row
	// delete so the reseed can't observe the old rows; in-flight drains
	// finish harmlessly (their status upserts FK-fail as log-and-continue).
	if s.mirror != nil && found {
		s.mirror.ForgetRepo(*rec)
	}
	return nil
}

// handleRepoDelete removes the registry.Store entry and the on-disk bare repo.
func (s *Server) handleRepoDelete(w http.ResponseWriter, r *http.Request) {
	rec := ctxRepo(r)
	if err := s.deleteRepoStorage(r.Context(), rec.Namespace, rec.Name); err != nil {
		writeInternalErr(r.Context(), w, "repo_delete", err)
		return
	}
	s.auditIfAdmin(r, "repo.delete", "repo", rec.Namespace+"/"+rec.Name, nil)
	writeJSON(w, 200, map[string]any{"status": "ok"})
}
