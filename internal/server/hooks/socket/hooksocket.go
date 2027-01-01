// Package socket runs an HTTP server on a unix socket. The pre-receive and
// post-receive hook stubs in every bare repo POST receive-pack's ref updates
// here. Pre-receive validates and decides accept or reject and writes
// nothing durable; post-receive, which git runs only after the refs are
// committed, performs push classification, patchset allocation, LGTM
// auto-reset and resolve processing, then publishes the push's events. See
// allocate.go for why the writes live on the post-receive side.
//
// This is git-side code: it reaches the app (plans, billing,
// users, the registry, GitHub, metering, live updates) only through
// gitserver.Callbacks, never by importing those packages.
package socket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/redact"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	hookcli "github.com/alethi-dev/gitstack/internal/server/hooks/cli"
	"github.com/alethi-dev/gitstack/internal/server/hooks/unixsock"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
	"github.com/alethi-dev/gitstack/internal/stackref"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// NewHandler returns the hook server's HTTP handler, which the pre- and
// post-receive stubs reach over the unix socket. cb answers every app
// question the push path asks; nil leaves them all inert (no plan gate,
// base branch "main", no events), which only tests rely on.
func NewHandler(cfg *config.Config, cb gitserver.Callbacks) http.Handler {
	return newServer(cfg, cb).router()
}

// Listen binds the hook socket at socket with mode 0600, replacing a stale
// socket file left by a dead server and refusing one a live server holds.
// A path too long for sun_path (unixsock.MaxPath) is bound by basename
// from inside its directory.
func Listen(socket string) (net.Listener, error) {
	if err := prepareSocketPath(socket); err != nil {
		return nil, err
	}
	if unixsock.Fits(socket) {
		return listenAndChmod(socket, socket)
	}
	dir, base := filepath.Split(socket)
	oldwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	if err := os.Chdir(dir); err != nil {
		return nil, err
	}
	defer os.Chdir(oldwd) //nolint:errcheck
	return listenAndChmod(base, socket)
}

func prepareSocketPath(socket string) error {
	info, err := os.Lstat(socket)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat hook socket %s: %w", socket, err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("hook socket path %s exists and is not a socket", socket)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	conn, err := unixsock.Dial(ctx, socket)
	if err == nil {
		_ = conn.Close()
		return fmt.Errorf("hook socket %s is already accepting connections", socket)
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT) || errors.Is(err, os.ErrNotExist) {
		if rmErr := os.Remove(socket); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return fmt.Errorf("remove stale hook socket %s: %w", socket, rmErr)
		}
		return nil
	}
	return fmt.Errorf("probe hook socket %s: %w", socket, err)
}

func listenAndChmod(bindPath, chmodPath string) (net.Listener, error) {
	ln, err := net.Listen("unix", bindPath)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(chmodPath, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

type server struct {
	cfg *config.Config
	// cb is the app side: the plan gate, the registry's base branch, the
	// mirror warnings, and the events an accepted push publishes. Nil in
	// unit tests that exercise only the git side.
	cb gitserver.Callbacks
}

func newServer(cfg *config.Config, cb gitserver.Callbacks) *server {
	return &server{cfg: cfg, cb: cb}
}

func (s *server) router() chi.Router {
	r := chi.NewRouter()
	r.Post("/hooks/pre-receive", s.handlePreReceive)
	r.Post("/hooks/post-receive", s.handlePostReceive)
	r.Post(hookcli.CurlPath("pre-receive"), s.handleRawPreReceive)
	r.Post(hookcli.CurlPath("post-receive"), s.handleRawPostReceive)
	return r
}

// Update is one receive-pack line, "<old> <new> <ref>", as both stubs
// send it (hookcli.ParseUpdates).
type Update = hookcli.Update

type Request struct {
	RepoPath string            `json:"repo_path"`
	Updates  []Update          `json:"updates"`
	GitEnv   map[string]string `json:"git_env,omitempty"`
}

type Response struct {
	Stderr   string `json:"stderr"`
	Stdout   string `json:"stdout"`
	ExitCode int    `json:"exit_code"`
}

// PusherULIDEnv is the receive-pack-side env var that carries the
// authenticated git pusher's ULID into the hook. handleRPC sets it from the
// authenticated session; hookcli forwards it; here we read it.
const PusherULIDEnv = "GITSTACK_PUSHER_ULID"

// PusherAgentEnv is "1" when the pusher authenticated with an agent's
// token (gs login --agent). Pre-receive records it on the push's row, and
// the patchsets the push allocates carry it (store.Patchset.PushedByAgent).
const PusherAgentEnv = "GITSTACK_PUSHER_AGENT"

// PusherTokenEnv carries the id of the scoped token the pusher
// authenticated with (gitserver.TransportRequest.ActorToken). The
// transport sets it; the push options a client sends never reach it.
// Pre-receive passes it to the app (PushAuthorization.TokenID), which
// holds the push to the token's branches.
const PusherTokenEnv = "GITSTACK_PUSHER_TOKEN"

// pusherAgent reports whether the hook's environment names an agent's
// push.
func pusherAgent(env map[string]string) bool { return env[PusherAgentEnv] == "1" }

// PushTokenEnv carries the transport's per-receive-pack token into both
// hooks: the push's id in the push log, which pre-receive writes and
// post-receive reads its output back from. Absent in unit tests and
// hand-run stubs.
const PushTokenEnv = "GITSTACK_PUSH_TOKEN"

// TraceparentEnv carries the push request's trace into both hooks
// (tracing.Traceparent), so their spans join the push's trace though they
// reach this server on a connection of their own. Absent when the request
// is not sampled.
const TraceparentEnv = "GITSTACK_TRACEPARENT"

// RepoIDEnv and RepoNameEnv carry the pushed repo's RepoID into both
// hooks: its stable id and its "ns/name". The transport sets them from the
// request it serves, so the hooks never work out which repo they run in
// from its path.
const (
	RepoIDEnv   = "GITSTACK_REPO_ID"
	RepoNameEnv = "GITSTACK_REPO_NAME"
)

// RepoEnv is the environment that names repo to the hooks; nothing for a
// repo with no id.
func RepoEnv(repo gitserver.RepoID) []string {
	if repo.ID == "" {
		return nil
	}
	return []string{RepoIDEnv + "=" + repo.ID, RepoNameEnv + "=" + repo.String()}
}

// repoID names the pushed repo for the app, from the variables the
// transport handed the hook (RepoEnv). ok is false when they are missing
// (a unit-test fixture or a hand-run stub), and callers then skip the app
// entirely, as the hook always has: no plan gate, no events.
func (s *server) repoID(req Request) (gitserver.RepoID, bool) {
	id := req.GitEnv[RepoIDEnv]
	ns, name, ok := splitRepoQual(req.GitEnv[RepoNameEnv])
	if id == "" || !ok {
		return gitserver.RepoID{}, false
	}
	return gitserver.RepoIDFor(id, ns, name), true
}

// authorizePush is the authoritative pre-receive access check and plan
// gate: it runs before any batch classification, so it catches every ref
// update (branch push, manifest push, or both) even if the transport-layer
// check in httpapi/git.go was somehow bypassed. The transport admits a
// lane contributor (authz.PermLanePush); the app refuses here any ref
// beyond their own lane. The app decides (plan read-only
// state, site-admin bypass) and words the refusal. Returns nil when the
// push should proceed. A repo the app cannot be asked about (path outside
// repo_root) proceeds, as it always has.
//
// The in-process app never returns an error here: it fails open on its
// own lookup failures. An error (from an app that does) refuses the push,
// per the contract.
func (s *server) authorizePush(ctx context.Context, req Request) *refusal {
	repo, ok := s.repoID(req)
	if !ok && req.GitEnv[PusherULIDEnv] != "" {
		// A signed-in push the app cannot be asked about would skip the
		// access check that keeps a contributor in their lane.
		return &refusal{code: "push_refused", msg: "remote: error: the repository could not be identified; retry in a moment\n"}
	}
	if !ok || s.cb == nil {
		return nil
	}
	pa := gitserver.PushAuthorization{
		Repo:       repo,
		PusherULID: req.GitEnv[PusherULIDEnv],
		TokenID:    req.GitEnv[PusherTokenEnv],
		Refs:       updatedRefs(req.Updates),
		TagDeletes: tagDeletes(req.Updates),
	}
	for _, u := range req.Updates {
		pa.Updates = append(pa.Updates, gitserver.RefUpdate{Ref: u.Ref, Old: u.Old, New: u.New})
	}
	if strings.HasPrefix(pa.PusherULID, gitserver.IntegrationActorPrefix) {
		pa.StackBranches = stackBranches(ctx, req)
	}
	pa.NewLanes = newLanes(ctx, req, pa.PusherULID)
	pa.Fixes = addedFixes(ctx, req)
	if policy, err := s.cb.RepoPolicy(ctx, repo); err == nil && policy.UnrelatedHistoryCheck {
		pa.UnrelatedBranches = unrelatedBranches(ctx, req, policy.BaseBranch)
	}
	v, err := s.cb.AuthorizePush(ctx, pa)
	if err != nil {
		log.ErrorContext(ctx, "pre-receive: authorize push", "repo", req.RepoPath, "err", err)
		return &refusal{code: "push_authorization", msg: "remote: error: authorizing the push failed; retry in a moment\n"}
	}
	if v.Allow {
		return nil
	}
	code := v.Code
	if code == "" {
		code = "push_refused"
	}
	return &refusal{code: code, msg: v.Message, status: v.Status}
}

// addedFixes are the issue references the manifests req pushes name under
// fixes that the manifests they replace did not. A manifest that can't be
// read adds none here: validation under the lock refuses it.
func addedFixes(ctx context.Context, req Request) []string {
	var out []string
	for _, u := range req.Updates {
		if _, kind, ok, err := refs.ParseStackRef(u.Ref); !ok || err != nil || kind != stackref.ManifestRef || u.New == zeroSHA {
			continue
		}
		mNew, err := readPushedManifest(ctx, req.RepoPath, req.GitEnv, u.New)
		if err != nil {
			continue
		}
		var had []string
		if u.Old != zeroSHA {
			if mOld, err := readPushedManifest(ctx, req.RepoPath, req.GitEnv, u.Old); err == nil {
				had = mOld.Fixes
			}
		}
		for _, ref := range mNew.Fixes {
			if !slices.Contains(had, ref) && !slices.Contains(out, ref) {
				out = append(out, ref)
			}
		}
	}
	return out
}

// stackBranches are the branches req pushes that carry a stack's manifest
// in the repo. A read that fails counts the branch as a stack, so an
// integration's push to it is refused.
func stackBranches(ctx context.Context, req Request) []string {
	var out []string
	for _, u := range req.Updates {
		branch, ok := strings.CutPrefix(u.Ref, "refs/heads/")
		if !ok {
			continue
		}
		mref, err := refs.ManifestRef(branch)
		if err != nil {
			out = append(out, branch)
			continue
		}
		if _, err := refs.ReadTip(ctx, req.RepoPath, mref); err == nil || !errors.Is(err, refs.ErrNoSuchRef) {
			out = append(out, branch)
		}
	}
	return out
}

// newLanes are the lane stacks outside pusher's own lane that req would
// open (gitserver.PushAuthorization.NewLanes): neither the stack's tip nor
// its manifest is in the repo yet. Read before any ref moves, so a push
// that creates both still finds neither. A ref that names no valid stack
// is left to preprocess, which refuses it.
func newLanes(ctx context.Context, req Request, pusher string) []string {
	var out []string
	for _, u := range req.Updates {
		st, _, ok, err := refs.ParseStackRef(u.Ref)
		if !ok || err != nil || !st.IsLane() || st.Lane == pusher || slices.Contains(out, st.Key()) {
			continue
		}
		if !laneStackExists(ctx, req.RepoPath, st) {
			out = append(out, st.Key())
		}
	}
	return out
}

// laneStackExists reports whether the repo at bare has st's tip or its
// manifest. A read that fails answers false, so the stack counts as new.
func laneStackExists(ctx context.Context, bare string, st refs.Stack) bool {
	for _, ref := range []string{st.TipRef(), st.ManifestRef()} {
		if _, err := refs.ReadTip(ctx, bare, ref); err == nil {
			return true
		}
	}
	return false
}

// refusal is a push the hook refuses: code (and, when the app chose one,
// status) name the condition for callers that are not git (an API commit,
// see AcceptServerPush), msg is the stderr git relays to a pushing client.
type refusal struct {
	code   string
	msg    string
	status int
}

// admit runs the checks every push passes before the repo lock: the plan
// gate, content a history rewrite removed (read in env, the push's git
// environment with its quarantine), the batch's shape, the GitHub-managed branch refusal, the lane
// caps and the base-branch refusal. It returns the batch and the repo's
// default branch. done is true when the push needs no further check: a
// pure branch push, a tag push, or the first push of the base branch into
// a repo with no GitStack state.
func (s *server) admit(ctx context.Context, req Request, env map[string]string) (batch Batch, baseBranch string, done bool, ref *refusal) {
	if ref := s.authorizePush(ctx, req); ref != nil {
		return Batch{}, "", false, ref
	}
	// Before the checks on shape, whose advice would not help a clone from
	// before a rewrite.
	if ref := s.checkRemoved(ctx, req, env); ref != nil {
		return Batch{}, "", false, ref
	}
	baseBranch, err := s.baseBranch(ctx, req)
	if err != nil {
		log.ErrorContext(ctx, "pre-receive: repo policy", "repo", req.RepoPath, "err", err)
		return Batch{}, "", false, &refusal{code: "repo_policy", msg: "remote: error: reading the repo's settings failed; retry in a moment\n"}
	}
	batch, errMsg := preprocess(req.Updates)
	if errMsg != "" {
		return Batch{}, "", false, &refusal{code: "invalid_push", msg: errMsg}
	}
	// A tag push writes no review state and takes no lock, like a pure
	// branch push: its checks read the repo as it stands (tags.go).
	if batch.IsTagBatch() {
		if ref := checkTagBatch(ctx, req, batch, baseBranch); ref != nil {
			return Batch{}, "", false, ref
		}
		return batch, baseBranch, true, nil
	}
	// A policy that can't be read lets the push through: a GitHub-managed
	// branch is never mirrored out, and the next pull from GitHub puts
	// GitHub's version back. A lane is never on GitHub at all.
	if !batch.Stack().IsLane() {
		managed, err := githubManagedBranch(ctx, req.RepoPath, baseBranch, batch.BranchOf)
		if err != nil {
			log.WarnContext(ctx, "pre-receive: landing policy unreadable; github_managed not checked", "repo", req.RepoPath, "err", err)
		}
		if managed {
			return Batch{}, "", false, &refusal{code: "github_managed", msg: rejectManagedBranchPush(batch.BranchOf)}
		}
	}
	if batch.Branch != nil && batch.BranchOf == baseBranch {
		if baseBranchBootstrapAllowed(ctx, s.reviewData(req), batch) {
			return batch, baseBranch, true, nil
		}
		return Batch{}, "", false, &refusal{code: "base_branch", msg: rejectBaseBranchPush(batch.Branch.Ref)}
	}
	// Pure branch push with no manifest update: accept silently. A branch
	// delete also retires the stack description, but only once git has
	// committed the deletion, in post-receive. A lane's branch push still
	// takes the lock, for its caps (checkLaneCaps).
	return batch, baseBranch, batch.Manifest == nil && !batch.Stack().IsLane(), nil
}

// validateLocked is the half of pre-receive that runs under the repo lock
// for a manifest push: it catches the branch up, repairs what an earlier
// push left behind, validates the pushed manifest and, when the push is
// accepted, writes the push's row of the push log.
// The caller holds the repo's write lock (repolock.Acquire), and publishes the
// returned catch-up's events (CatchUp.Events) once it releases the lock,
// whether or not the push was refused.
func (s *server) validateLocked(ctx context.Context, req Request, batch Batch, baseBranch string) (*CatchUp, *refusal) {
	// A lane push is authorized again under the lock: one admitted before
	// its repo went private, then held here while the flip dropped every
	// lane (under this lock), would otherwise write a lane after the drop.
	if batch.Stack().IsLane() {
		if ref := s.authorizePush(ctx, req); ref != nil {
			return nil, ref
		}
	}
	// A manifest push is recorded in post-receive, after git has committed
	// it; refuse it here if its review data cannot be served, rather than
	// accept a push whose record would be lost.
	h, ref := s.openReviewData(ctx, req)
	if ref != nil {
		return nil, ref
	}
	defer h.Close()
	if batch.Manifest == nil {
		// A lane's plain branch push: only its caps to check.
		return nil, s.checkLaneCaps(ctx, req, batch, h)
	}
	var cu *CatchUp
	// A manifest deletion (gs push --clear-manifest) records nothing and
	// skips the catch-up: whatever the branch owes, the user can always
	// clear their stack. An unrecorded push before it is dropped with the
	// manifest (see catchup.go).
	if batch.Manifest.New != zeroSHA {
		// The push's id is its row in the push log: what lets a catch-up
		// by anyone attribute the push, and its own post-receive read back
		// its output. A push without one could be recorded but not told
		// what was recorded.
		if req.GitEnv[PushTokenEnv] == "" {
			return nil, &refusal{code: "push_id_missing", msg: "remote: error: the push arrived without a push id, so its review records could not be written; push again\n"}
		}
		// Record whatever the branch still owes (an earlier push whose
		// recording failed or has not run yet) before judging this push, so
		// each push is recorded on its own and two are never folded into
		// one. A branch that cannot be caught up refuses the push.
		var err error
		cu, err = CatchUpBranch(ctx, h, req.RepoPath, batch.BranchOf, baseBranch, s.repoQual(req))
		if err != nil {
			return nil, catchUpRefusal(err)
		}
	}
	// Repair what an earlier push that never landed may have left on this
	// branch (a patchset row at a missing object) before judging this one
	// against it. Best-effort: a
	// failure here is logged and the push is judged on the state as found.
	if _, err := ReconcileBranchPushState(ctx, h, req.RepoPath, batch.BranchOf); err != nil {
		log.WarnContext(ctx, "pre-receive: reconcile branch push state", "repo", req.RepoPath, "branch", batch.BranchOf, "err", err)
	}

	if err := ValidateReviewPush(ctx, h, req.RepoPath, batch, baseBranch, req.GitEnv); err != nil {
		var scoped *tokenScopeError
		if errors.As(err, &scoped) {
			// No "remote: " prefix: git adds one to each line it relays.
			return cu, &refusal{code: "token_scope", msg: "gs-token-scope: " + scoped.msg + "\n"}
		}
		return cu, &refusal{code: "push_rejected", msg: "remote: error: " + err.Error() + "\n"}
	}
	if ref := s.checkLaneCaps(ctx, req, batch, h); ref != nil {
		return cu, ref
	}
	if batch.Manifest.New != zeroSHA {
		pusher := req.GitEnv[PusherULIDEnv]
		if !ulid.Valid(pusher) {
			pusher = ""
		}
		agent := pusher != "" && pusherAgent(req.GitEnv)
		if err := RecordPusher(ctx, h, req.GitEnv[PushTokenEnv], batch.BranchOf, batch.Manifest.New, pusher, agent); err != nil {
			log.WarnContext(ctx, "pre-receive: write the push's row", "repo", req.RepoPath, "branch", batch.BranchOf, "err", err)
			if errors.Is(err, store.ErrUnavailable) {
				return cu, storageRefusal()
			}
			return cu, &refusal{code: "push_rejected", msg: "remote: error: the push could not be logged: " + err.Error() + "\n"}
		}
	}
	return cu, nil
}

// catchUpRefusal is the refusal for a push whose branch could not be
// caught up: review storage unavailable (try again), or a failure that
// needs an operator (the error names the command).
func catchUpRefusal(err error) *refusal {
	var ce *CatchupError
	if errors.As(err, &ce) {
		return &refusal{code: gitserver.CodeReviewCatchupFailed, status: http.StatusConflict, msg: "remote: error: " + ce.Error() + "\n"}
	}
	return storageRefusal()
}

// lockRepo gets the write a hook's half of the push runs under. A
// receive-pack started under a lease carries its token
// (gitcmd.LeaseTokenEnv): the hook rejoins that write by the token
// (repolock.ForHook), checked to be the same repo, and never acquires
// again, since the push holds the lease. Without a token, which is every
// push on the volume, receive-pack holds no lock while the client sends
// its pack, so the hook takes the repo's write lock (repolock.Acquire)
// for its own work and ends it before it replies.
func (s *server) lockRepo(ctx context.Context, req Request) (repolock.Write, error) {
	if token := req.GitEnv[gitcmd.LeaseTokenEnv]; token != "" {
		return repolock.ForHook(token, req.RepoPath)
	}
	return repolock.Acquire(ctx, repolock.Repo{ID: req.GitEnv[RepoIDEnv], Bare: req.RepoPath})
}

// lockRefusal refuses a push whose repo write lock could not be taken or
// was lost before pre-receive finished. Nothing was written; a retry may
// succeed.
func lockRefusal(err error) *refusal {
	return &refusal{code: "repo_lock", status: http.StatusServiceUnavailable,
		msg: "remote: error: the repository's write lock could not be held (" + err.Error() + "); push again\n"}
}

// storageRefusal is the refusal for a push whose review data cannot be
// served right now.
func storageRefusal() *refusal {
	return &refusal{code: "review_storage_unavailable", status: http.StatusServiceUnavailable,
		msg: "remote: error: " + store.ErrUnavailable.Error() + "\n"}
}

// repoQual is the "ns/name" of the repo a hook request is for, "" when the
// transport did not name it.
func (s *server) repoQual(req Request) string {
	repo, ok := s.repoID(req)
	if !ok {
		return ""
	}
	return repo.String()
}

// reviewData is the store.Repo of the repo a hook request is for: its
// bare path and, when the transport named the repo, its ID.
func (s *server) reviewData(req Request) store.Repo {
	repoID, _ := s.repoID(req)
	return store.Repo{ID: repoID.ID, Bare: req.RepoPath}
}

// openReviewData opens the pre-receive's handle on the repo's review data,
// the way the push's post-receive will open its own, and refuses the push
// when that fails: a Postgres that has not answered since the server
// started, or one that cannot answer now
// (docs/design/2026-10-20-review-data-in-postgres.md, When Postgres is
// down). The caller holds the repo lock, and closes the handle.
func (s *server) openReviewData(ctx context.Context, req Request) (*store.Handle, *refusal) {
	h, err := store.Open(ctx, s.reviewData(req))
	if err == nil {
		return h, nil
	}
	log.WarnContext(ctx, "pre-receive: review storage unavailable; manifest push refused", "repo", req.RepoPath, "err", err)
	return nil, storageRefusal()
}

// handlePreReceive is the accept/reject decision for a push. It validates
// the batch (plan gates, base-branch protection, ref allowlist, manifest
// shape, ancestry, open-review rows) and returns 0 or 1.
// It writes nothing durable: git has not committed the refs yet, so anything
// written here would outlive a push that never lands. Every
// write, including the metering and the gs-patchset lines, happens in
// handlePostReceive.
func (s *server) handlePreReceive(w http.ResponseWriter, r *http.Request) {
	serveJSON(w, r, s.preReceive)
}

// preReceive is handlePreReceive's decision on req, whichever stub sent
// it (handlePreReceive, handleRawPreReceive).
func (s *server) preReceive(r *http.Request, req Request) Response {
	ctx, endSpan := tracing.StartRemote(r.Context(), req.GitEnv[TraceparentEnv], "hook.pre_receive")
	defer endSpan()
	// The hook is its own request: it reads the repo, the pusher and the
	// plan once (reqmemo).
	r = r.WithContext(reqmemo.With(ctx))
	log.InfoContext(r.Context(), "pre-receive", "repo", req.RepoPath, "updates", len(req.Updates))

	batch, baseBranch, done, ref := s.admit(r.Context(), req, req.GitEnv)
	if ref != nil {
		return Response{Stderr: ref.msg, ExitCode: 1}
	}
	// Under a write lease, every push, plain or not, first has its old
	// values checked against the truth's rows (leasedpush.go).
	if ref := s.checkMovedRefs(r.Context(), req); ref != nil {
		return Response{Stderr: ref.msg, ExitCode: 1}
	}
	if done {
		return Response{ExitCode: 0}
	}

	// Serialize per repo. Under the repo's lease, which the push holds
	// from before this hook until its receive-pack exits, no other push
	// and no server rewrite comes between this pre-receive and its
	// post-receive, and a stale Old is refused against the truth's refs
	// (checkMovedRefs). See test/integration/concurrent_test.go.
	_, endWait := tracing.Start(r.Context(), "hook.lock_wait")
	wl, err := s.lockRepo(r.Context(), req)
	endWait()
	if err != nil {
		log.WarnContext(r.Context(), "pre-receive: repo write lock", "repo", req.RepoPath, "err", err)
		return Response{Stderr: lockRefusal(err).msg, ExitCode: 1}
	}
	// End is idempotent: this one only releases the lock if what follows
	// panics; the End below is the release.
	defer wl.End(context.WithoutCancel(r.Context()))
	cu, ref := s.validateLocked(wl.Context(r.Context()), req, batch, baseBranch)
	// A lock lost before the end refuses the push.
	if err := wl.End(context.WithoutCancel(r.Context())); err != nil && ref == nil {
		ref = lockRefusal(err)
	}
	// What the catch-up recorded for an earlier push, published once the
	// lock is released, as a post-receive publishes; under a write lease,
	// once the push's write ends.
	if repo, ok := s.repoID(req); ok {
		s.publishOrHold(context.WithoutCancel(r.Context()), req, cu.Events(repo))
	}
	if ref != nil {
		return Response{Stderr: ref.msg, ExitCode: 1}
	}
	return Response{ExitCode: 0}
}

// handlePostReceive records an accepted push. Git runs it after the ref
// transaction has committed, with the same old/new/ref lines pre-receive saw
// (restricted to the refs that actually moved), so everything here is a
// write about history that exists: the review pipeline (the catch-up),
// the description retire on a branch or manifest delete, and the events the
// app turns into live updates, the sync-op meter, the GitHub mirror enqueue
// and the CI sweep. Its stdout and stderr reach
// the client over the same sideband pre-receive's did, so the gs-patchset
// and gs-resolved lines the client parses are emitted from here.
//
// A failure here cannot un-push anything: the exit code is reported to the
// client as a "remote: error:" line and logged, git still reports the push
// as accepted, and the next push's classification reads the manifest the
// refs already carry.
func (s *server) handlePostReceive(w http.ResponseWriter, r *http.Request) {
	serveJSON(w, r, s.postReceiveHook)
}

// postReceiveHook is handlePostReceive's work on req, whichever stub sent
// it (handlePostReceive, handleRawPostReceive).
func (s *server) postReceiveHook(r *http.Request, req Request) Response {
	tctx, endSpan := tracing.StartRemote(r.Context(), req.GitEnv[TraceparentEnv], "hook.post_receive")
	defer endSpan()
	r = r.WithContext(reqmemo.With(tctx))
	log.InfoContext(r.Context(), "post-receive", "repo", req.RepoPath, "updates", len(req.Updates))
	// context.WithoutCancel, not r.Context(): net/http cancels the request
	// context the instant the client hangs up, and database/sql refuses to
	// execute on a cancelled context. The refs are committed by now; every
	// record of them must land regardless of whether the client is still
	// listening (the meter especially: a hang-up must not buy a free push).
	ctx := context.WithoutCancel(r.Context())

	stdout, stderr, events := s.postReceive(ctx, req)
	// A push under a write lease: its rows are deleted here and its
	// events wait for the push's write to end (leasedpush.go).
	if token := req.GitEnv[gitcmd.LeaseTokenEnv]; token != "" {
		stderr += s.finishLeasedPush(ctx, req, token, events)
		return Response{Stdout: stdout, Stderr: stderr, ExitCode: 0}
	}
	// Published once the repo lock is released and before the reply, as
	// the SSE fan-out always was.
	for _, ev := range events {
		s.publish(ctx, ev)
	}
	stderr += s.publishPush(ctx, req)
	return Response{Stdout: stdout, Stderr: stderr, ExitCode: 0}
}

// postReceive is post-receive's work for a push git committed, whatever
// runs it (handlePostReceive, or a replay of a push whose post-receive
// never ran): the review pipeline for a manifest push, the description
// retire on a branch delete. It returns the output for the client, and
// the ReviewsChanged event of a recorded manifest push, which the caller
// publishes once the repo's write lock is released, before the push's
// BranchesMoved.
func (s *server) postReceive(ctx context.Context, req Request) (stdout, stderr string, events []gitserver.Event) {
	baseBranch, err := s.baseBranch(ctx, req)
	if err != nil {
		// Pre-receive read the policy moments ago; the refs are committed
		// either way, so record against the default rather than not at all.
		log.ErrorContext(ctx, "post-receive: repo policy", "repo", req.RepoPath, "err", err)
		baseBranch = "main"
	}
	batch, errMsg := preprocess(req.Updates)
	switch {
	case errMsg != "":
		// Pre-receive accepted these lines, so only a partial ref commit can
		// produce a shape preprocess refuses. Nothing to record; say so.
		log.ErrorContext(ctx, "post-receive: batch shape", "repo", req.RepoPath, "err", errMsg)
		stderr += "remote: error: " + errMsg
	case batch.IsTagBatch():
		// Tags: no review state. The push's BranchesMoved carries them.
	case batch.Branch != nil && batch.BranchOf == baseBranch:
		// Base-branch bootstrap: history only, no review state.
	case batch.Manifest == nil:
		// Pure branch push. A branch delete also retires the stack
		// description: unlike a stale manifest, which the next stack's first
		// force-push overwrites, a stale description would silently attach to
		// a later stack reusing the branch name. Best-effort.
		// Under the repo lock, so a description write already in flight
		// (it checks the branch exists under the same lock) finishes first
		// and is cleared here rather than landing after this delete.
		if isDelete(batch.Branch) {
			s.clearDescriptionLocked(ctx, req, batch.BranchOf)
		}
	default:
		var ev *gitserver.ReviewsChanged
		stdout, stderr, ev = s.recordReviewPush(ctx, req, batch, baseBranch)
		if ev != nil {
			events = append(events, *ev)
		}
	}
	return stdout, stderr, events
}

// clearDescriptionLocked is clearDescription under the repo's write lock,
// best effort: a lock it cannot take or keep is logged.
func (s *server) clearDescriptionLocked(ctx context.Context, req Request, branch string) {
	wl, err := s.lockRepo(ctx, req)
	if err != nil {
		log.WarnContext(ctx, "clear stack description: repo write lock", "branch", branch, "err", err)
		return
	}
	defer wl.End(context.WithoutCancel(ctx)) // releases on a panic; End below is the release
	s.clearDescription(wl.Context(ctx), req, branch)
	if err := wl.End(ctx); err != nil {
		log.WarnContext(ctx, "clear stack description: repo write lock", "branch", branch, "err", err)
	}
}

// clearDescription deletes branch's stack description through a handle of
// its own, best effort: a failure is logged. The caller holds the repo lock.
func (s *server) clearDescription(ctx context.Context, req Request, branch string) {
	h, err := store.Open(ctx, s.reviewData(req))
	if err == nil {
		err = store.DeleteBranchDescription(ctx, h, branch)
		if lerr := store.ClearReadyLine(ctx, h, branch); lerr != nil {
			log.WarnContext(ctx, "clear ready line", "branch", branch, "err", lerr)
		}
		h.Close()
	}
	if err != nil {
		log.WarnContext(ctx, "clear stack description", "branch", branch, "err", err)
	}
}

// recordReviewPush records a committed manifest push under the repo lock
// (recordLocked). It returns the
// stdout and stderr to relay to the client, and the ReviewsChanged event
// for the SSE subscribers (nil when nothing was recorded, or the repo has
// no name), for the caller to publish.
func (s *server) recordReviewPush(ctx context.Context, req Request, batch Batch, baseBranch string) (stdout, stderr string, ev *gitserver.ReviewsChanged) {
	wl, err := s.lockRepo(ctx, req)
	if err != nil {
		log.ErrorContext(ctx, "post-receive: repo write lock", "repo", req.RepoPath, "branch", batch.BranchOf, "err", err)
		return "", recordFailureLine(err), nil
	}
	defer wl.End(context.WithoutCancel(ctx)) // releases on a panic; End below is the release
	result, records, err := s.recordLocked(wl.Context(ctx), req, batch, baseBranch)
	if endErr := wl.End(ctx); endErr != nil && err == nil {
		err = endErr
	}
	if err != nil {
		log.ErrorContext(ctx, "post-receive: record review push", "repo", req.RepoPath, "branch", batch.BranchOf, "err", err)
		return result.Stdout, result.Stderr + recordFailureLine(err), nil
	}
	// Live updates for every patchset this push allocated.
	if changed, ok := s.reviewsChanged(req, batch, result, records); ok {
		ev = &changed
	}
	return result.Stdout, result.Stderr, ev
}

// recordLocked is the half of post-receive that runs under the repo lock
// for a committed manifest push: it catches the branch up to its manifest
// (recordCaughtUp), which records the push and stamps the review records'
// repo identity. It returns the push's result
// and the review records the push touched, for its ReviewsChanged event.
// The caller holds the repo's write lock (repolock.Acquire).
func (s *server) recordLocked(ctx context.Context, req Request, batch Batch, baseBranch string) (PushResult, []gitserver.ReviewRecord, error) {
	h, err := store.Open(ctx, s.reviewData(req))
	if err != nil {
		return PushResult{}, nil, err
	}
	defer h.Close()
	return s.recordCaughtUp(ctx, h, req, batch, baseBranch)
}

// recordCaughtUp records a committed manifest push on a repo whose review
// data is in Postgres: it catches the branch up to its manifest ref, which
// records this push unless someone got there first (the next pre-receive,
// the minute job), and replies with the output stored on this push's own
// row of the push log, whoever recorded it. The catch-up stamps the repo's
// name on the records it writes, in the same unit of work.
//
// A manifest deletion records nothing; the recorded manifest is cleared
// with it when it was the deleted one.
//
// A catch-up that fails leaves the push saved but unrecorded: the error is
// a *CatchupError (an operator may need to skip the push) or a
// *savedError (review storage unavailable; the next catch-up records it).
func (s *server) recordCaughtUp(ctx context.Context, h *store.Handle, req Request, batch Batch, baseBranch string) (PushResult, []gitserver.ReviewRecord, error) {
	branch := batch.BranchOf
	if batch.Manifest.New == zeroSHA {
		if err := store.DeleteBranchDescription(ctx, h, branch); err != nil {
			log.WarnContext(ctx, "clear stack description", "branch", branch, "err", err)
		}
		if err := store.ClearReadyLine(ctx, h, branch); err != nil {
			log.WarnContext(ctx, "clear ready line", "branch", branch, "err", err)
		}
		if batch.Manifest.Old != zeroSHA {
			RecordServerManifest(ctx, h, req.RepoPath, branch, batch.Manifest.Old, "")
		}
		return PushResult{}, nil, nil
	}
	cu, err := CatchUpBranch(ctx, h, req.RepoPath, branch, baseBranch, s.repoQual(req))
	if err != nil {
		var ce *CatchupError
		if errors.As(err, &ce) {
			return PushResult{}, nil, err
		}
		return PushResult{}, nil, &savedError{err: err}
	}
	var result PushResult
	var records []gitserver.ReviewRecord
	if cu.Recorded {
		result = cu.Result
		records = cu.Records
	}
	// The client's lines are the ones stored for this push. When this
	// catch-up recorded something that left this push's row without output
	// (the manifest moved past this push before its post-receive ran, and
	// the push was recorded together with what moved it), its own lines are
	// the best account there is.
	result.Stdout = ""
	own, err := h.Push(ctx, req.GitEnv[PushTokenEnv])
	switch {
	case err == nil && own.Recorded:
		result.Stdout = own.Output
	case err != nil && !errors.Is(err, store.ErrNotFound):
		log.WarnContext(ctx, "post-receive: read the push's output", "repo", req.RepoPath, "branch", branch, "err", err)
		fallthrough
	default:
		result.unrecorded = true
		if cu.Recorded {
			result.Stdout = cu.Result.Stdout
		}
	}
	return result, records, nil
}

// savedError is a catch-up in a push's post-receive that review storage
// could not serve: the push is saved, and the next catch-up records it.
type savedError struct{ err error }

func (e *savedError) Error() string { return e.err.Error() }
func (e *savedError) Unwrap() error { return e.err }

// recordFailureLine is the line post-receive sends a client whose push was
// committed but not recorded.
func recordFailureLine(err error) string {
	var (
		ce    *CatchupError
		saved *savedError
	)
	switch {
	case errors.As(err, &ce):
		return "remote: error: the push is saved, but its review records could not be written: " + ce.Err.Error() + "; " + ce.SkipHint() + "\n"
	case errors.As(err, &saved):
		return "remote: the push is saved; its review records will be written shortly\n"
	}
	return "remote: error: recording the push failed: " + err.Error() + "\n"
}

// reviewsChanged is the ReviewsChanged event a recorded manifest push
// publishes; ok is false for a repo the app cannot be told about.
func (s *server) reviewsChanged(req Request, batch Batch, result PushResult, records []gitserver.ReviewRecord) (gitserver.ReviewsChanged, bool) {
	repo, named := s.repoID(req)
	if !named {
		return gitserver.ReviewsChanged{}, false
	}
	return reviewsChangedEvent(repo, batch.BranchOf, result, records), true
}

// baseBranchBootstrapAllowed reports whether a push that creates the base
// branch may go straight in: the first push of a repo with no GitStack
// state. A state that cannot be read refuses it.
func baseBranchBootstrapAllowed(ctx context.Context, repo store.Repo, batch Batch) bool {
	if batch.Branch == nil || batch.Manifest != nil {
		return false
	}
	if batch.Branch.Old != zeroSHA || batch.Branch.New == zeroSHA {
		return false
	}
	hasState, err := hasGitStackBranchState(ctx, repo)
	if err != nil {
		log.WarnContext(ctx, "check bootstrap branch state", "repo", repo.Bare, "err", err)
		return false
	}
	return !hasState
}

// hasGitStackBranchState reports whether the repo holds any GitStack
// branch state: a manifest (an owner branch's or a lane's) or a patchset pin, which stay git refs, or a
// review record. A review carved and never pushed has a record but no ref,
// so the repo's review data handle is asked too, only when git holds none. A push the
// transport did not name the repo for (a push straight to the bare path,
// as the integration suite's bootstrap pushes are) has no ID to open a
// handle with, and is answered from git alone, as before.
func hasGitStackBranchState(ctx context.Context, repo store.Repo) (bool, error) {
	out, err := gitOutput(ctx, repo.Bare, nil,
		"for-each-ref", "--format=%(refname)",
		"refs/gitstack/branches", "refs/gitstack/lanes", "refs/gitstack/reviews")
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(string(out)) != "" || repo.ID == "" {
		return strings.TrimSpace(string(out)) != "", nil
	}
	h, err := store.Open(ctx, repo)
	if err != nil {
		return false, err
	}
	defer h.Close()
	ids, err := h.ListReviewIDs(ctx)
	if err != nil {
		return false, err
	}
	return len(ids) > 0, nil
}

// mirrorFailingLines renders one `gs-mirror-failing <ref> <at> <error>` line
// per mirror ref whose last push failed. Errors are credential-redacted,
// flattened to one line, and truncated: they travel through git's sideband to
// a user terminal.
func mirrorFailingLines(failures []gitserver.MirrorFailure) string {
	var b strings.Builder
	for _, f := range failures {
		if strings.TrimSpace(f.Error) == "" {
			continue
		}
		msg := redact.OneLine(redact.URLCreds(f.Error), 200)
		at := f.At
		if at == "" {
			at = "-"
		}
		fmt.Fprintf(&b, "gs-mirror-failing %s %s %s\n", f.Ref, at, msg)
	}
	return b.String()
}

// publishPush finishes an accepted push on the app side and returns the
// stderr lines to append to the reply. It reads the mirror's failing refs
// first, so the warnings describe the mirror as it stood before this push's
// own mirror push was queued, then publishes BranchesMoved, which the app
// turns into the sync-op meter, the mirror enqueue and the CI sweep. Every
// accepted push publishes it once, whatever it moved: the push is the
// metered unit. A repo outside repo_root publishes nothing.
func (s *server) publishPush(ctx context.Context, req Request) string {
	repo, ok := s.repoID(req)
	if !ok || s.cb == nil {
		return ""
	}
	failures := s.mirrorFailures(ctx, req, repo)
	s.publish(ctx, pushedBranches(repo, req))
	return mirrorFailingLines(failures)
}

// mirrorFailures reads the mirror's failing refs for repo's post-receive
// warnings. Advisory: a failed read only drops the warnings, and a hook
// with no app reads none.
func (s *server) mirrorFailures(ctx context.Context, req Request, repo gitserver.RepoID) []gitserver.MirrorFailure {
	if s.cb == nil {
		return nil
	}
	failures, err := s.cb.MirrorFailures(ctx, repo)
	if err != nil {
		log.WarnContext(ctx, "post-receive: mirror failures", "repo", req.RepoPath, "err", err)
	}
	return failures
}

// pushedBranches is the BranchesMoved event an accepted push publishes,
// which the app turns into the sync-op meter, the mirror enqueue and the
// CI sweep.
func pushedBranches(repo gitserver.RepoID, req Request) gitserver.BranchesMoved {
	var tokenUpdates []gitserver.RefUpdate
	if req.GitEnv[PusherTokenEnv] != "" {
		for _, u := range req.Updates {
			tokenUpdates = append(tokenUpdates, gitserver.RefUpdate{Ref: u.Ref, Old: u.Old, New: u.New})
		}
	}
	return gitserver.BranchesMoved{
		EventHeader:  newEventHeader(repo),
		Cause:        gitserver.CausePush,
		ActorULID:    req.GitEnv[PusherULIDEnv],
		ActorAgent:   pusherAgent(req.GitEnv),
		ActorToken:   req.GitEnv[PusherTokenEnv],
		TokenUpdates: tokenUpdates,
		Moves:        branchMoves(req.Updates),
		Lanes:        laneMoves(req.Updates),
		Tags:         tagMoves(req.Updates),
		StackPush:    carriesManifest(req.Updates),
	}
}

// tagMoves is the refs/tags/* updates of a push, in order, with "" for
// the missing side of a create or delete (git's all-zero id).
func tagMoves(updates []Update) []gitserver.TagMove {
	var out []gitserver.TagMove
	for _, u := range updates {
		if name, ok := strings.CutPrefix(u.Ref, tagPrefix); ok {
			out = append(out, gitserver.TagMove{Name: name, Old: absentIfZero(u.Old), New: absentIfZero(u.New)})
		}
	}
	return out
}

// carriesManifest reports whether a push updated a stack's manifest.
func carriesManifest(updates []Update) bool {
	for _, u := range updates {
		if _, kind, ok, _ := refs.ParseStackRef(u.Ref); ok && kind == stackref.ManifestRef {
			return true
		}
	}
	return false
}

// laneMoves is the stack keys of the lanes a push's tip updates moved.
func laneMoves(updates []Update) []string {
	var out []string
	for _, u := range updates {
		// A deleted lane tip is no push to the lane: it costs no
		// new-account daily push.
		if st, kind, ok, err := refs.ParseStackRef(u.Ref); ok && kind == stackref.TipRef && err == nil && st.IsLane() && u.New != zeroSHA {
			out = append(out, st.Key())
		}
	}
	return out
}

// publish hands ev to the app. The in-process app runs its handlers
// synchronously and never fails, so a failure is logged and dropped; the
// outbox the contract describes comes with the network split.
func (s *server) publish(ctx context.Context, ev gitserver.Event) {
	if s.cb == nil {
		return
	}
	if err := s.cb.Publish(ctx, ev); err != nil {
		log.WarnContext(ctx, "publish event", "repo", ev.Header().Repo, "err", err)
	}
}

func newEventHeader(repo gitserver.RepoID) gitserver.EventHeader {
	id, _ := ulid.New()
	return gitserver.EventHeader{ID: id, Repo: repo, At: time.Now()}
}

// branchMoves is the refs/heads/* updates of a push, in order. Lane refs
// (refs/lanes/*) are never branch moves: nothing mirrors them to GitHub.
func branchMoves(updates []Update) []gitserver.BranchMove {
	var out []gitserver.BranchMove
	for _, u := range updates {
		if branch, ok := strings.CutPrefix(u.Ref, "refs/heads/"); ok {
			out = append(out, gitserver.BranchMove{Branch: branch, Old: u.Old, New: u.New})
		}
	}
	return out
}

// updatedRefs is every ref a push updates, in order: what the app's
// access check judges (a lane contributor may write only their own lane).
func updatedRefs(updates []Update) []string {
	out := make([]string, 0, len(updates))
	for _, u := range updates {
		out = append(out, u.Ref)
	}
	return out
}

// tagDeletes is the tag refs a push deletes, in order.
func tagDeletes(updates []Update) []string {
	var out []string
	for _, u := range updates {
		if strings.HasPrefix(u.Ref, tagPrefix) && u.New == zeroSHA {
			out = append(out, u.Ref)
		}
	}
	return out
}

// baseBranch is the trunk branch the hook protects from direct pushes: the
// app's registry answer, or "main" for a repo the app cannot be asked about.
func (s *server) baseBranch(ctx context.Context, req Request) (string, error) {
	repo, ok := s.repoID(req)
	if !ok || s.cb == nil {
		return "main", nil
	}
	policy, err := s.cb.RepoPolicy(ctx, repo)
	if err != nil {
		return "", err
	}
	return policy.BaseBranch, nil
}

func splitRepoQual(q string) (string, string, bool) {
	parts := strings.Split(q, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func writeJSON(w http.ResponseWriter, body Response) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}
