package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

// handleRepoPull advance-only syncs GitHub's branch tips into the server's bare
// repo (the inbound counterpart to the outbound mirror). It never pushes to
// GitHub. Divergent branches are reported, not clobbered, unless named in
// "force". Used to repair a server whose branches drifted from GitHub.
// The default branch never takes GitHub commits that change an
// owner-controlled .gitstack file unless a repo owner sets
// "accept_owner_files". With "tags" it also creates every tag GitHub has
// and GitStack lacks, and reports the tags the two sides disagree on.
func (s *Server) handleRepoPull(w http.ResponseWriter, r *http.Request) {
	repoRec := ctxRepo(r)
	var req struct {
		Force            []string `json:"force"`
		DryRun           bool     `json:"dry_run"`
		AcceptOwnerFiles bool     `json:"accept_owner_files"`
		Tags             bool     `json:"tags"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request", "invalid JSON")
		return
	}
	if caller := ctxUser(r); req.AcceptOwnerFiles && (caller == nil || !reviewpolicy.IsRepoOwner(repoRec, caller)) {
		writeErr(w, 403, "owner_required", "only a repo owner can accept changes to owner-controlled .gitstack files")
		return
	}
	if !repoRec.GitHubLink.Configured() {
		writeErr(w, 400, "not_github_linked", "repo is not linked to GitHub")
		return
	}
	if s.ghAppProvider == nil {
		writeErr(w, 409, "github_disabled", "GitHub App is not configured on this server")
		return
	}
	// Low-disk read-only mode: a pull fetches objects into the bare
	// repo just like a push does (even a dry run writes them; only the ref
	// update is skipped), so it gates the same way while the volume is below
	// its free-space low-water mark.
	if !s.storageWritable() {
		writeStorageReadOnlyJSON(w)
		return
	}
	if err := gsrepo.Validate(repoRec.Namespace, repoRec.Name); err != nil {
		writeErr(w, 404, "repo_not_found", err.Error())
		return
	}
	// Per-repo size cap: a GitHub pull fetches objects into the bare
	// repo exactly like a push does (PullFromGitHub's git fetch writes them
	// even in DryRun mode, which only skips the ref update), so a repo
	// already at its cap must refuse a pull the same way it refuses a push.
	// The plan cap counts here too: a pull writes objects into the namespace's
	// repo exactly as a push does, so exempting it would make "import from
	// GitHub" the way around a per-repo storage entitlement. No admin bypass
	// on the pull path -- the repair pull is an operator/owner action on the
	// repo, not a plan decision, and the admin transport bypass is applied at
	// the push seam where the pushing identity is the thing being exempted.
	if _, over := s.receivePackCap(r.Context(), repoRec.Namespace, repoRec.Name, false); over != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, "repo_too_large",
			repoOverCapAPIMsg(over))
		return
	}

	// The git side pulls under its repo lock, minting the mirror's token
	// through the app (MirrorCredentials).
	mark := s.mirror.MarkOutcomes(r.Context(), *repoRec)
	actions, err := s.github.Pull(r.Context(), gitserver.PullBranchesRequest{
		Repo:             repoRec.RepoID(),
		Force:            req.Force,
		DryRun:           req.DryRun,
		DefaultBranch:    repoRec.BaseBranch(),
		AcceptOwnerFiles: req.AcceptOwnerFiles,
	})
	// The fetch may have written objects (it does even for a dry run, and
	// can even when it errors), so drop the cached repo size and let the
	// next admission re-measure, exactly as handleRPC does after a
	// receive-pack. Without this the pre-fetch cap check above SEEDS the
	// cache, and every write here would hide behind that stale reading for
	// a full repoSizeTTL.
	s.storageCounter().Invalidate(repoRec.Namespace, repoRec.Name)
	if err != nil {
		if writeGitHubOpen(w, err) {
			return
		}
		writeInternalErr(r.Context(), w, stepCode(err, "pull"), stepCause(err))
		return
	}
	if !req.DryRun {
		s.recordPulledInSync(r.Context(), repoRec, actions, mark)
	}
	var tagActions []gitserver.TagAction
	if req.Tags {
		if tagActions, err = s.pullTags(r.Context(), repoRec, nil, nil, req.DryRun); err != nil {
			if writeGitHubOpen(w, err) {
				return
			}
			writeInternalErr(r.Context(), w, stepCode(err, "pull_tags"), stepCause(err))
			return
		}
	}

	out := adminstate.RepoPullReport{DryRun: req.DryRun, DefaultBranch: repoRec.BaseBranch()}
	for _, a := range actions {
		out.Actions = append(out.Actions, adminstate.RepoPullAction{
			Branch: a.Branch, Local: a.Local, GitHub: a.GitHub, Action: a.Action,
		})
	}
	for _, a := range tagActions {
		out.Tags = append(out.Tags, adminstate.RepoPullTagAction{
			Tag: a.Tag, Local: a.Local, GitHub: a.GitHub, Action: a.Action,
		})
	}
	switch {
	case req.DryRun:
	case req.AcceptOwnerFiles:
		// Taking owner-controlled files from GitHub stands in for an owner's
		// review, so it is audited whoever the owner is.
		s.recordAudit(r.Context(), "repo.pull", "repo", repoRec.Namespace+"/"+repoRec.Name,
			map[string]any{"force": req.Force, "accept_owner_files": true, "tags": req.Tags})
	default:
		s.auditIfAdmin(r, "repo.pull", "repo", repoRec.Namespace+"/"+repoRec.Name,
			map[string]any{"force": req.Force, "tags": req.Tags})
	}
	writeJSON(w, 200, out)
}

// recordPulledInSync tells the mirror which branches a pull left identical on
// both sides (created, fast-forwarded, forced, or already up to date), so
// they read as mirrored at GitHub's tip. A branch that only ever reaches
// GitHub some other way (pushed there directly, as a deploy branch often is)
// otherwise has no push record and mirror-status calls it missing. Branches
// the pull left apart (GitStack ahead, diverged) are not recorded: the record
// must keep pointing at the last tip both sides shared, which is how a resync
// tells a lagging GitHub from one moved outside GitStack. mark is taken before
// the pull reads GitHub (see githubapp.Mirror.RecordInSync). It also kicks
// the commit index when the pull moved the default branch.
func (s *Server) recordPulledInSync(ctx context.Context, rec *registry.Repo, actions []gitserver.BranchAction, mark githubapp.OutcomeMark) {
	s.kickCommitIndexAfterPull(rec, actions)
	if s.mirror == nil || rec == nil {
		return
	}
	tips := map[string]string{}
	for _, a := range actions {
		switch a.Action {
		case gitserver.PullCreated, gitserver.PullFastForward, gitserver.PullForced, gitserver.PullUpToDate:
			if a.GitHub != "" {
				tips["refs/heads/"+a.Branch] = a.GitHub
			}
		}
	}
	s.mirror.RecordInSync(ctx, *rec, tips, mark)
}

// syncBranchFromGitHub pulls one branch from GitHub after a push webhook:
// the default branch, fast-forward only, and any branch .gitstack/policy.toml
// marks GitHub-managed, which follows GitHub wherever it moves (back too).
// Review/feature branches are GitStack-authoritative (mirrored outbound), so
// the fast path leaves them to the reconcile poll. A default-branch
// divergence is logged, not clobbered. Best-effort; the reconcile poll is the
// backstop.
func (s *Server) syncBranchFromGitHub(ctx context.Context, ns, name, ref string) {
	rec, ok := s.repos.Get(ctx, ns, name)
	if !ok {
		return
	}
	branch := strings.TrimPrefix(ref, "refs/heads/")
	managed := false
	if branch != rec.BaseBranch() {
		f, err := s.mirrorPolicy(ctx, rec)
		if err != nil {
			log.WarnContext(ctx, "branch sync (push): landing policy unreadable", "repo", ns+"/"+name, "err", err)
			return
		}
		if managed = f.GitHubManaged(branch); !managed {
			return
		}
	}
	if err := s.pullBranch(ctx, rec, branch, managed); err != nil {
		log.WarnContext(ctx, "branch sync (push)", "repo", ns+"/"+name, "branch", branch, "err", err)
	}
}

// mirrorPolicy reads the landing policy on rec's base branch for its
// [mirror] table: the github_managed globs and pull_requests.
func (s *Server) mirrorPolicy(ctx context.Context, rec *registry.Repo) (reviewpolicy.File, error) {
	files, err := s.settings.ReadConfig(ctx, repoID(rec), "refs/heads/"+rec.BaseBranch(), reviewpolicy.ConfigPaths)
	if err != nil {
		return reviewpolicy.File{}, fmt.Errorf("read landing policy: %w", err)
	}
	return reviewpolicy.FileFromBodies(files[reviewpolicy.PolicyPath], files[reviewpolicy.ChecksTomlPath], rec), nil
}

// pullBranch pulls one branch from GitHub into the bare repo: fast-forward
// only, or with force (a GitHub-managed branch) GitHub's tip wherever it is.
// Used by the push-webhook fast path (syncBranchFromGitHub); see
// pullAllBranchesFromGitHub for the reconcile poll's wider backstop. A
// divergence without force is logged, not clobbered.
func (s *Server) pullBranch(ctx context.Context, rec *registry.Repo, branch string, force bool) error {
	if rec == nil || !rec.GitHubLink.Configured() || s.ghAppProvider == nil {
		return nil
	}
	// A refused admission is skipped, not an error: this sync is
	// best-effort, and the next webhook or reconcile retries.
	if s.admitInboundFetch(ctx, rec.Namespace, rec.Name, "branch sync (push)") != nil {
		return nil
	}
	mark := s.mirror.MarkOutcomes(ctx, *rec)
	req := gitserver.PullBranchesRequest{
		Repo:          rec.RepoID(),
		Branches:      []string{branch},
		DefaultBranch: rec.BaseBranch(),
	}
	if force {
		req.Force = []string{branch}
	}
	actions, err := s.github.Pull(ctx, req)
	// Fetched objects invalidate the cached repo size; see
	// handleRepoPull for why this must happen even on error.
	s.storageCounter().Invalidate(rec.Namespace, rec.Name)
	if githubOpen(err) != nil {
		log.InfoContext(ctx, "branch sync (push): skipped until GitHub has the repo's rewritten history", "repo", rec.QualifiedName(), "branch", branch)
		return nil
	}
	if err != nil {
		return stepCause(err)
	}
	s.recordPulledInSync(ctx, rec, actions, mark)
	for _, a := range actions {
		if a.Branch == branch && a.Action == gitserver.PullDivergent {
			log.WarnContext(ctx, "branch sync: branch diverged from GitHub; not auto-advanced",
				"repo", rec.Namespace+"/"+rec.Name, "branch", branch, "local", a.Local, "github", a.GitHub)
		}
	}
	return nil
}

// pullAllBranchesFromGitHub advance-only fast-forwards every one of rec's
// branches in the bare repo to GitHub's tip (refs/heads/*, not just the
// default branch). This is the reconcile poll's branch-sync backstop
// (see server.go's WithGitHubInbound wiring): unlike the webhook push fast
// path, which only ever syncs the default branch (review/feature branches are
// GitStack-authoritative outbound, but a branch pushed to GitHub with no PR
// opened against it has no other path back into the local mirror — see
// gitstack#152), this self-heals every branch GitHub has moved strictly ahead
// of the local mirror, on a 15-minute cycle. It stays advance-only, same as
// the default-branch path: a branch force-updated on GitHub shows up as a
// divergence that's logged, not applied, and a branch deleted on GitHub is
// left in the local mirror rather than removed (see PullFromGitHub's
// Force/PullDivergent semantics).
//
// It returns GitHub's branch tips by name, so reconcileRepoChecks can skip
// forge branches GitHub no longer knows and ones that have not moved. The map
// is nil when GitHub was not read (unlinked, or skipped for the size cap or
// low disk).
func (s *Server) pullAllBranchesFromGitHub(ctx context.Context, rec *registry.Repo) (map[string]string, error) {
	if rec == nil || !rec.GitHubLink.Configured() || s.ghAppProvider == nil {
		return nil, nil
	}
	// A refused admission is skipped, not an error, as in pullBranch.
	if s.admitInboundFetch(ctx, rec.Namespace, rec.Name, "branch sync (reconcile)") != nil {
		return nil, nil
	}
	// GitHub-managed branches follow GitHub wherever it moved them,
	// backwards and sideways included (a rollback on GitHub).
	req := gitserver.PullBranchesRequest{Repo: rec.RepoID(), DefaultBranch: rec.BaseBranch()}
	if f, perr := s.mirrorPolicy(ctx, rec); perr != nil {
		log.WarnContext(ctx, "branch sync (reconcile): landing policy unreadable; managed branches only fast-forward this cycle",
			"repo", rec.Namespace+"/"+rec.Name, "err", perr)
	} else if len(f.GitHubManagedGlobs) > 0 {
		forge, rerr := s.git.Refs(ctx, req.Repo)
		if rerr != nil {
			return nil, rerr
		}
		for _, b := range forge.Branches {
			if f.GitHubManaged(b.Name) {
				req.Force = append(req.Force, b.Name)
			}
		}
	}
	mark := s.mirror.MarkOutcomes(ctx, *rec)
	actions, err := s.github.Pull(ctx, req)
	// Fetched objects invalidate the cached repo size; see
	// handleRepoPull for why this must happen even on error.
	s.storageCounter().Invalidate(rec.Namespace, rec.Name)
	if githubOpen(err) != nil {
		log.InfoContext(ctx, "branch sync (reconcile): skipped until GitHub has the repo's rewritten history", "repo", rec.QualifiedName())
		return nil, nil
	}
	if err != nil {
		return nil, stepCause(err)
	}
	s.recordPulledInSync(ctx, rec, actions, mark)
	onGitHub := make(map[string]string, len(actions))
	for _, a := range actions {
		if a.GitHub != "" {
			onGitHub[a.Branch] = a.GitHub
		}
		if a.Action == gitserver.PullDivergent {
			log.WarnContext(ctx, "branch sync: branch diverged from GitHub; not auto-advanced",
				"repo", rec.Namespace+"/"+rec.Name, "branch", a.Branch, "local", a.Local, "github", a.GitHub)
		}
	}
	return onGitHub, nil
}

// reconcileRepoChecks backstops dropped check_run webhooks. For every mirrored
// branch head it re-pulls GitHub's current check state and upserts it, so a
// review tip left at a stale pending/failure/missing state (because GitHub
// never delivered, or the async worker never applied, the completing check_run
// delivery) self-heals on the 15-minute reconcile cycle instead of blocking a
// land forever. Without this the check store is webhook-only, with no recovery
// path for a lost delivery.
//
// onGitHub is the branch tips the preceding pull saw on GitHub. A forge branch
// outside it (merged and deleted on GitHub, or a gh-pr/<n> mirror ref) has no
// GitHub checks to re-pull, and asking by name gets a 422, so it is skipped.
// A nil map means GitHub was not read this cycle, so every branch is tried.
//
// Unless full is set, a settled branch (reconcile_checks.go) is left alone:
// one that has not moved since its checks finished.
//
// Runs after the branch fast-forward and outside the repo lock: it only reads
// refs and calls GitHub + the inbound store, never writes refs. Per-branch
// errors are collected, not fatal, so one unreachable branch does not strand
// the rest.
func (s *Server) reconcileRepoChecks(ctx context.Context, rec *registry.Repo, onGitHub map[string]string, full bool) error {
	if rec == nil || !rec.GitHubLink.Configured() || s.ghPoller == nil {
		return nil
	}
	repo := rec.RepoID()
	forge, err := s.git.Refs(ctx, repo)
	if err != nil {
		return err
	}
	var settled map[string]bool
	if onGitHub != nil {
		settled = s.settledBranches(ctx, rec, onGitHub, reconcileNow())
	}
	var errs []error
	for _, b := range forge.Branches {
		branch := b.Name
		tip, ok := onGitHub[branch]
		if onGitHub != nil && (!ok || (settled[branch] && !full)) {
			continue
		}
		if err := s.ghPoller.SyncChecksForRef(ctx, *rec, branch); err != nil {
			errs = append(errs, fmt.Errorf("branch %s: %w", branch, err))
			continue
		}
		s.markChecked(rec.ID, branch, tip, reconcileNow())
	}
	// The auto-revert watcher's commits sit below the branch head: the
	// base-branch commits it re-ran or probed are re-pulled by SHA.
	for _, sha := range s.autorevertWatched(ctx, rec) {
		if err := s.ghPoller.SyncChecksForRef(ctx, *rec, sha); err != nil {
			errs = append(errs, fmt.Errorf("auto-revert %s: %w", sha, err))
		}
	}
	return errors.Join(errs...)
}
