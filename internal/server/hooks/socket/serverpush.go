package socket

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// A server push is a push the server builds itself: an API commit
// (gitserver.Stacks.CommitFiles) writes the commit, and the branch and
// manifest moves it implies, without a client or receive-pack. It goes
// through the same acceptance a receive-pack push does, step for step, so
// the two end in the same state:
//
//   - the new objects wait in a Quarantine, as a pushed pack does, and the
//     caller checks them the way receive.fsckObjects would;
//   - admit: the plan gate (Callbacks.AuthorizePush), the ref shape and
//     branch names, the GitHub-managed refusal and the base-branch refusal;
//   - validateLocked: on a repo that catches up, the catch-up of what the
//     branch still owes; the push-state repair and ValidateReviewPush,
//     reading the quarantined objects; the push's row of
//     the push log, under its minted id;
//   - the objects migrate into the repo and the refs move, as one atomic
//     transaction that also checks each ref still holds the value the push
//     was built on (receive-pack's own CAS);
//   - recordLocked: the branch's catch-up, which records this push
//     (classification, patchsets, pins, LGTM resets);
//   - the ReviewsChanged and BranchesMoved events, which the app turns into
//     live updates, the sync-op meter, the mirror push and the CI sweep.
//
// A server push holds the repo's lease across all of it, as a
// receive-pack push holds it from its pre-receive until receive-pack
// exits, so no other push or stack operation interleaves with it, and the
// ref transaction's old-value check catches any other race. As in
// post-receive, everything from the ref move on runs even if the caller
// hangs up.

// ServerPush is one server-built push. Branch moves refs/heads/<branch>
// from Old ("" to create it) to New; Manifest, when set, moves the
// branch's manifest ref from Old ("" when it has none) to the blob New.
// The objects they name are in Quarantine, or already in the repo when it
// is nil.
type ServerPush struct {
	// ID is the push's own id, its row in the push log of a repo whose
	// review data is in Postgres, as a receive-pack's token is.
	// AcceptServerPush mints one when it is empty.
	ID string
	// Bare is the repo's path on disk; Repo names it to the app.
	Bare       string
	Repo       gitserver.RepoID
	PusherULID string
	// PusherAgent is set when PusherULID pushed with an agent's token.
	PusherAgent bool
	// PusherToken is the scoped token PusherULID acts with, "" for any
	// other credential. The push is then judged as a git push made with
	// it (PusherTokenEnv): held to the token's repo and branches, so a
	// server-built push never gives a scoped token its user's full write.
	PusherToken string
	Branch      Update
	Manifest    *Update
	Quarantine  *Quarantine
	// Limits are the server's lane caps (checkLaneCaps), which a server
	// push into a lane passes as a receive-pack push does.
	Limits config.LimitsConfig
}

// ServerPushResult is what an accepted server push recorded. Patchsets are
// the patchsets it allocated, in manifest order.
type ServerPushResult struct {
	Patchsets []AllocatedPatchset
	events    []gitserver.Event
	srv       *server
}

// Publish hands the push's events to the app. Call it once the repo lock
// is released: the app's handlers read the repo back (the CI sweep), as
// they do after a receive-pack push. It runs to the end even when ctx is
// cancelled: the refs have moved, and the meter and mirror must hear it.
func (r ServerPushResult) Publish(ctx context.Context) {
	if r.srv == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	for _, ev := range r.events {
		r.srv.publish(ctx, ev)
	}
}

// PushRefusal is a server push the acceptance refused. Code names the
// condition (plan_readonly, invalid_push, github_managed, base_branch,
// push_rejected, ...); Message is the
// reason a push would print, without git's "remote:" framing. Status is
// the HTTP status the app gave its own refusal (Callbacks.AuthorizePush),
// 0 for the hook's own.
type PushRefusal struct {
	Code    string
	Message string
	Status  int
}

func (e *PushRefusal) Error() string { return e.Message }

// ErrRefMoved reports that a ref the push was built on moved before the
// push could commit, so nothing was written.
var ErrRefMoved = errors.New("a ref moved while the push was being built")

// RecordError is a failure after the refs moved: the commit is on the
// branch, but recording it on its reviews failed, as a post-receive that
// fails leaves a receive-pack push. The result still carries the push's
// events, and the caller publishes them.
type RecordError struct {
	Branch string
	Err    error
}

func (e *RecordError) Error() string {
	return fmt.Sprintf("the commit is on %s, but recording it failed: %v", e.Branch, e.Err)
}

func (e *RecordError) Unwrap() error { return e.Err }

// errServerPushUnrecorded is a server push on a repo that catches up whose
// own manifest was gone or replaced by the time its records were written.
var errServerPushUnrecorded = errors.New("the branch's manifest moved before the push could be recorded")

// afterRefMove runs right after a server push moves its refs; tests set it
// (SetAfterRefMoveHook) to act at that moment.
var afterRefMove func()

// SetAfterRefMoveHook makes f run right after each server push moves its
// refs, and returns the function that undoes it. For tests only.
func SetAfterRefMoveHook(f func()) (restore func()) {
	prev := afterRefMove
	afterRefMove = f
	return func() { afterRefMove = prev }
}

// PrecheckServerPush runs the checks a push of branch passes before the
// lock and before anything is written: the plan gate, the branch name
// rules, the GitHub-managed refusal and the base-branch refusal. A caller
// runs it before building objects, so a push that can never be accepted
// writes nothing. AcceptServerPush runs the same checks again.
func PrecheckServerPush(ctx context.Context, cb gitserver.Callbacks, bare string, repo gitserver.RepoID, pusherULID, pusherToken, branchRef, oldTip string) error {
	s := newServer(nil, cb)
	// The new tip is not built yet; any non-zero id stands in for it.
	req := serverPushRequest(ServerPush{Bare: bare, Repo: repo, PusherULID: pusherULID, PusherToken: pusherToken,
		Branch: Update{Ref: branchRef, Old: oldTip, New: strings.Repeat("1", 40)}})
	if _, _, _, ref := s.admit(ctx, req, nil); ref != nil {
		return ref.refusal()
	}
	return nil
}

// AcceptServerPush accepts and records p. The caller holds the repo's write
// lock (repolock.Acquire, p.Bare its Dir) and calls Publish on the result
// after releasing it, refused or not: on a repo that catches up, a refused
// push may still have recorded an earlier push its branch owed. A refusal is
// a *PushRefusal and changes nothing of p's; ErrRefMoved means another write
// won the race for a ref. A *RecordError means the refs moved but recording
// them failed: the refs stay where they are, as a receive-pack push leaves
// them, and the result is still to be published.
func AcceptServerPush(ctx context.Context, cb gitserver.Callbacks, p ServerPush) (ServerPushResult, error) {
	s := newServer(&config.Config{Limits: p.Limits}, cb)
	if p.ID == "" {
		// A failure leaves the push without an id, which validateLocked
		// refuses.
		p.ID, _ = ulid.New()
	}
	req := serverPushRequest(p)
	out := ServerPushResult{srv: s}

	// Pre-receive reads the pushed objects through the quarantine.
	vreq := req
	if p.Quarantine != nil {
		vreq.GitEnv = maps.Clone(req.GitEnv)
		maps.Copy(vreq.GitEnv, p.Quarantine.envMap())
	}
	batch, baseBranch, done, ref := s.admit(ctx, req, vreq.GitEnv)
	if ref != nil {
		return out, ref.refusal()
	}
	if !done {
		cu, ref := s.validateLocked(ctx, vreq, batch, baseBranch)
		if repo, named := s.repoID(req); named {
			// What the catch-up recorded for an earlier push: the caller
			// publishes it with this push's events, after the lock.
			out.events = append(out.events, cu.Events(repo)...)
		}
		if ref != nil {
			return out, ref.refusal()
		}
	}

	// From here on the push commits: a caller hanging up must not stop the
	// ref move half way, nor the records and events once the refs moved.
	ctx = context.WithoutCancel(ctx)
	if p.Quarantine != nil {
		if err := p.Quarantine.Migrate(); err != nil {
			return out, err
		}
	}
	// A ref move that loses its race (ErrRefMoved) leaves the migrated
	// objects unreferenced in the repo until gc, as a receive-pack push
	// whose ref update fails after migration does.
	if err := moveRefs(ctx, p.Bare, req.Updates); err != nil {
		return out, err
	}
	if afterRefMove != nil {
		afterRefMove()
	}

	repo, named := s.repoID(req)
	var recordErr error
	// A lane push is never done at admit (it takes the lock for its caps),
	// but one with no manifest has nothing to record, as post-receive
	// skips a pure branch push.
	if !done && batch.Manifest != nil {
		result, records, err := s.recordLocked(ctx, req, batch, baseBranch)
		if err == nil && result.unrecorded {
			// Nothing interleaves with a server push, which holds the lock
			// throughout, so its own manifest is what its catch-up finds,
			// unless something wrote the ref behind the lock.
			err = errServerPushUnrecorded
		}
		if err != nil {
			log.ErrorContext(ctx, "server push: record review push", "repo", p.Bare, "branch", batch.BranchOf, "err", err)
			recordErr = &RecordError{Branch: batch.BranchOf, Err: err}
		} else {
			out.Patchsets = result.Patchsets
			if ev, ok := s.reviewsChanged(req, batch, result, records); ok {
				out.events = append(out.events, ev)
			}
		}
	}
	if named {
		out.events = append(out.events, pushedBranches(repo, req))
	}
	return out, recordErr
}

// serverPushRequest is p as the hook would have received it: the ref
// updates in receive-pack's old/new form and the variables the transport
// hands the hooks.
func serverPushRequest(p ServerPush) Request {
	env := map[string]string{}
	if p.ID != "" {
		env[PushTokenEnv] = p.ID
	}
	if p.Repo.ID != "" {
		env[RepoIDEnv] = p.Repo.ID
		env[RepoNameEnv] = p.Repo.String()
	}
	if p.PusherULID != "" {
		env[PusherULIDEnv] = p.PusherULID
		if p.PusherAgent {
			env[PusherAgentEnv] = "1"
		}
		if p.PusherToken != "" {
			env[PusherTokenEnv] = p.PusherToken
		}
	}
	updates := []Update{{Ref: p.Branch.Ref, Old: orZero(p.Branch.Old), New: p.Branch.New}}
	if p.Manifest != nil {
		updates = append(updates, Update{Ref: p.Manifest.Ref, Old: orZero(p.Manifest.Old), New: p.Manifest.New})
	}
	return Request{RepoPath: p.Bare, Updates: updates, GitEnv: env}
}

func orZero(sha string) string {
	if sha == "" {
		return zeroSHA
	}
	return sha
}

// refusal turns a hook refusal into the error a server push returns: its
// message without git's "remote:" framing.
func (r *refusal) refusal() *PushRefusal {
	var lines []string
	for line := range strings.SplitSeq(strings.TrimSpace(r.msg), "\n") {
		line = strings.TrimPrefix(line, "remote: ")
		line = strings.TrimPrefix(line, "error: ")
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return &PushRefusal{Code: r.code, Message: strings.Join(lines, " "), Status: r.status}
}

// moveRefs applies updates as one update-ref transaction, each checked
// against its old value (the zero id: the ref must not exist yet). When
// the transaction fails because a ref no longer holds its old value, it
// returns ErrRefMoved; nothing moved either way.
func moveRefs(ctx context.Context, bare string, updates []Update) error {
	var in bytes.Buffer
	in.WriteString("start\n")
	for _, u := range updates {
		fmt.Fprintf(&in, "update %s %s %s\n", u.Ref, u.New, u.Old)
	}
	in.WriteString("commit\n")
	cmd := gitCmd(ctx, bare, nil, "update-ref", "--no-deref", "--stdin")
	cmd.Stdin = &in
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		for _, u := range updates {
			cur, _ := readRefTip(ctx, bare, u.Ref)
			if orZero(cur) != u.Old {
				return fmt.Errorf("%s: %w", u.Ref, ErrRefMoved)
			}
		}
		return fmt.Errorf("update-ref: %w\n%s", err, stderr.String())
	}
	return nil
}
