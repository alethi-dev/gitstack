package socket

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
)

// A push under a write lease (the cloud storage core;
// docs/design/2026-10-17-cloud-storage.md, "A push"). The transport takes
// the repo's write and runs receive-pack in its cache, so the push's
// hooks run inside that write: they rejoin it by the lease token
// receive-pack carries (lockRepo) and never take the lock themselves.
// receive-pack's ref transaction writes the push's pending-push rows
// (the commit step), and post-receive deletes them once its work is
// done (finishLeasedPush).
//
// The hooks' events wait for the push's write to end. Today's hooks
// publish them once their own hold on the lock is released, before they
// reply; inside the push's write that would be before the write ends,
// and the app's handlers write the repo back (the CI sweep), so they
// would wait on the push, which waits on the hook. So the hooks hold them
// by the lease token, and the transport publishes them once it has ended
// the write (PublishAfterWrite), as a replay's events go out after the
// replaying write ends.
//
// Post-receive's events go out only once its delete of the push's rows
// succeeded. A delete that fails (the lease lost) leaves the rows, and
// the replay that finishes the push later publishes them then; a server
// that dies between the delete and the publish loses them. So a push's
// events go out at most once.

// pushFinisher is a write that keeps a push's pending-push rows
// (repocache's): FinishPushes deletes the rows its receive-pack's ref
// transactions wrote.
type pushFinisher interface {
	FinishPushes(ctx context.Context) error
}

// heldEvents is what the hooks of each push under a write hold for after
// the write, by the write's lease token.
var heldEvents struct {
	mu sync.Mutex
	m  map[string]*heldPush
}

// heldPush is one write's held events. Once the transport has published
// them (closed set) the write has ended: a hook that holds anything after
// that, one still running when receive-pack was killed (the subprocess
// timeout, a client hang-up), publishes at once instead of leaving it
// where nothing will collect it.
type heldPush struct {
	publish []func(context.Context)
	closed  time.Time
}

// heldClosedFor is how long a closed write's mark is kept for a hook that
// finishes late. Handlers run on a context of their own, past receive-pack's
// death, but none runs anywhere near this long.
const heldClosedFor = time.Hour

// holdForWrite keeps publish until the write whose lease token is token
// ends (PublishAfterWrite), or runs it now on ctx when that write has
// ended already.
func holdForWrite(ctx context.Context, token string, publish func(context.Context)) {
	heldEvents.mu.Lock()
	if heldEvents.m == nil {
		heldEvents.m = map[string]*heldPush{}
	}
	h := heldEvents.m[token]
	if h == nil {
		h = &heldPush{}
		heldEvents.m[token] = h
	}
	if !h.closed.IsZero() {
		heldEvents.mu.Unlock()
		publish(ctx)
		return
	}
	h.publish = append(h.publish, publish)
	heldEvents.mu.Unlock()
}

// PublishAfterWrite publishes, in the order they were held, the events
// the hooks of a push held for after its write, the write whose lease
// token is token, and closes the write: anything a hook holds for it
// later goes out at once. The transport calls it once it has ended the
// push's write, whatever the push's outcome, panics included. Nothing
// held is a no-op.
func PublishAfterWrite(ctx context.Context, token string) {
	now := time.Now()
	heldEvents.mu.Lock()
	if heldEvents.m == nil {
		heldEvents.m = map[string]*heldPush{}
	}
	for t, h := range heldEvents.m {
		if !h.closed.IsZero() && now.Sub(h.closed) > heldClosedFor {
			delete(heldEvents.m, t)
		}
	}
	h := heldEvents.m[token]
	if h == nil {
		h = &heldPush{}
		heldEvents.m[token] = h
	}
	held := h.publish
	h.publish, h.closed = nil, now
	heldEvents.mu.Unlock()
	for _, publish := range held {
		publish(ctx)
	}
}

// publishOrHold publishes events now, or, for a hook of a push under a
// write, holds them until the write ends.
func (s *server) publishOrHold(ctx context.Context, req Request, events []gitserver.Event) {
	if len(events) == 0 {
		return
	}
	publish := func(ctx context.Context) {
		for _, ev := range events {
			s.publish(ctx, ev)
		}
	}
	if token := req.GitEnv[gitcmd.LeaseTokenEnv]; token != "" {
		holdForWrite(ctx, token, publish)
		return
	}
	publish(ctx)
}

// pushFinishedHook, when set, runs once a post-receive under a write has
// deleted its push's pending rows, before it holds the push's events:
// the fault tests kill the server there. Only tests set it
// (SetPushFinishedHook); nil in a running server.
var pushFinishedHook func()

// SetPushFinishedHook makes f run once a post-receive under a write has
// deleted its push's pending rows, before it holds the push's events, and
// returns what undoes it. For tests only: forbidigo refuses a call
// outside a _test.go file.
func SetPushFinishedHook(f func()) (restore func()) {
	prev := pushFinishedHook
	pushFinishedHook = f
	return func() { pushFinishedHook = prev }
}

// finishLeasedPush is the end of post-receive for a push under the write
// whose lease token is token, once post-receive's work (postReceive) is
// done: it deletes the push's pending-push rows, then holds the push's
// events, the review updates and the push's BranchesMoved, for after the
// write. When the rows cannot be deleted it holds nothing: the rows stay,
// and the replay that finishes the push publishes its events. It returns
// the mirror's warnings for the client, read before this push's own
// mirror push is queued, as publishPush reads them.
func (s *server) finishLeasedPush(ctx context.Context, req Request, token string, events []gitserver.Event) string {
	repo, named := s.repoID(req)
	var failures []gitserver.MirrorFailure
	if named {
		failures = s.mirrorFailures(ctx, req, repo)
	}
	wl, err := repolock.ForHook(token, req.RepoPath)
	if err == nil {
		if f, ok := wl.(pushFinisher); ok {
			err = f.FinishPushes(ctx)
		}
		// The hook's view of the write releases nothing; it reports a
		// lease lost before now, which the delete above was refused for.
		_ = wl.End(ctx)
	}
	if err != nil {
		log.WarnContext(ctx, "post-receive: delete the push's pending rows; the replay finishes the push and publishes its events",
			"repo", req.RepoPath, "err", err)
		return mirrorFailingLines(failures)
	}
	if pushFinishedHook != nil {
		pushFinishedHook()
	}
	if named {
		events = append(events, pushedBranches(repo, req))
	}
	s.publishOrHold(ctx, req, events)
	return mirrorFailingLines(failures)
}

// movedRefsChecker is a write that compares a push's old values with the
// truth's ref rows (repocache's hook write): MovedRefs returns the refs
// whose row holds another value, name to that value ("" absent).
type movedRefsChecker interface {
	MovedRefs(ctx context.Context, olds map[string]string) (map[string]string, error)
}

// checkMovedRefs is pre-receive's compare-and-swap for a push under a
// write lease ("A push", step 3): for each pushed ref, the old value the
// client sent must be the ref's row in the truth. A stale push is refused
// here with a message naming the refs, before git's ref transaction, so
// the commit step's own compare-and-swap, which would kill receive-pack
// and leave the client a bare "failed to update ref", is refused only
// for a lease lost after this check. A push on the volume (no lease
// token) is not checked here: git's own compare-and-swap on the volume
// is the truth's.
func (s *server) checkMovedRefs(ctx context.Context, req Request) *refusal {
	token := req.GitEnv[gitcmd.LeaseTokenEnv]
	if token == "" || len(req.Updates) == 0 {
		return nil
	}
	wl, err := repolock.ForHook(token, req.RepoPath)
	if err != nil {
		return lockRefusal(err)
	}
	// The hook's view of the write releases nothing.
	defer wl.End(ctx)
	c, ok := wl.(movedRefsChecker)
	if !ok {
		return nil
	}
	olds := make(map[string]string, len(req.Updates))
	for _, u := range req.Updates {
		olds[u.Ref] = absentIfZero(u.Old)
	}
	moved, err := c.MovedRefs(ctx, olds)
	if err != nil {
		log.WarnContext(ctx, "pre-receive: compare the push with the truth's refs", "repo", req.RepoPath, "err", err)
		return &refusal{code: "repo_storage", status: http.StatusServiceUnavailable,
			msg: "remote: error: the repository's refs could not be read (" + err.Error() + "); push again\n"}
	}
	if len(moved) == 0 {
		return nil
	}
	names := make([]string, 0, len(moved))
	for name := range moved {
		names = append(names, name)
	}
	slices.Sort(names)
	var b strings.Builder
	for _, name := range names {
		have := moved[name]
		if have == "" {
			have = "nothing (deleted)"
		}
		fmt.Fprintf(&b, "remote: error: %s moved since you fetched: it is at %s, your push expected %s\n",
			name, have, orNothing(olds[name]))
	}
	b.WriteString("remote: error: fetch (gs sync) and push again\n")
	log.InfoContext(ctx, "pre-receive: refused a push the truth has moved past", "repo", req.RepoPath, "refs", names)
	return &refusal{code: "ref_moved", msg: b.String()}
}

// absentIfZero is "" for git's all-zero object id (a ref created or
// deleted), else oid.
func absentIfZero(oid string) string {
	if strings.Trim(oid, "0") == "" {
		return ""
	}
	return oid
}

func orNothing(oid string) string {
	if oid == "" {
		return "it absent"
	}
	return oid
}
