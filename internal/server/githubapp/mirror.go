package githubapp

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/errcount"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/ttlstore"
)

const ZeroSHA = "0000000000000000000000000000000000000000"

// mirrorPushTimeout bounds one push to GitHub. Pushes for a repo run one at a
// time, so without a deadline a hung transport would wedge the repo's whole
// mirror queue.
const mirrorPushTimeout = 3 * time.Minute

// mirrorRetryDelays is the in-queue retry schedule for a transiently failing
// push: one entry per retry, slept before that attempt. GitHub returns
// "Repository not found" for any flaky access to a private repo, so a one-shot
// push cannot tell a blip from a revocation; a couple of quick retries
// absorb the blip before any failure is recorded, and a real outage or
// revocation still fails (and shows) after the last attempt. Sleeping holds
// only this repo's serialized queue, where coalescing keeps the backlog to at
// most one pending push per ref; the accepted worst case is a hung transport
// occupying the queue for ~9.5 min (three mirrorPushTimeout attempts plus the
// sleeps) instead of one timeout. A var so tests can shrink or disable it.
var mirrorRetryDelays = []time.Duration{5 * time.Second, 25 * time.Second}

// mirrorPendingTTL is how long a pending-push marker (PendingPush) stands
// without being refreshed. It covers the slowest push the queue runs (three
// mirrorPushTimeout attempts plus the retry sleeps, about 9.5 minutes) with
// room to spare, so a marker outlives its push only when the push was lost:
// the process stopped, or (with a shared store) a server died mid-push.
const mirrorPendingTTL = 15 * time.Minute

// mirrorPendingMaxKeys caps the markers. Evicting one early only makes a
// pending push read as not pending: the land gate then answers mirror_stale.
const mirrorPendingMaxKeys = 10_000

type RefUpdate struct {
	Old string
	New string
	Ref string
	// Expect, when set, is the lease the caller decided on (a resync's tip
	// read from GitHub, a retry's last confirmed tip; ZeroSHA: the branch
	// must be absent). It overrides the queue's lease base.
	Expect string
}

// PushOutcome is the terminal result of one queued mirror push.
type PushOutcome struct {
	Ref string
	// SHA is the value the ref was pushed to (ZeroSHA for a deletion). With
	// coalescing this can be newer than the SHA originally enqueued.
	SHA string
	Err error
}

// PushTicket resolves when the serialized mirror push for one enqueued ref
// update has completed. Tickets for coalesced updates of the same ref share
// one outcome.
type PushTicket struct {
	Ref string
	p   *queuedPush
}

// Done returns a channel closed when the push has completed.
func (t *PushTicket) Done() <-chan struct{} { return t.p.done }

// Wait blocks until the push completes or ctx is done. done is false when ctx
// expired first (the push keeps running in the background).
func (t *PushTicket) Wait(ctx context.Context) (PushOutcome, bool) {
	select {
	case <-t.p.done:
		return t.p.outcome, true
	case <-ctx.Done():
		return PushOutcome{}, false
	}
}

// Mirror pushes branch updates to a repo's linked GitHub mirror.
//
// Pushes are serialized per repo through an in-process FIFO queue: firing one
// goroutine per ref update (the old design) made a stack land of N reviews
// race N pushes of the same branch with N different point-in-time leases —
// any out-of-order arrival was rejected `stale info` with no retry, leaving
// the mirror silently behind. The queue also coalesces pending updates
// for the same ref, so a submit batch results in one mirror push (and one
// mirror CI run) instead of N.
//
// The queue, its lease bases and the per-ref status rows are the app's; the
// pushes themselves run on the git side (Git), which asks the app for the
// mirror's credentials on every attempt (gitserver.Callbacks.MirrorCredentials).
type Mirror struct {
	// Git runs each push attempt and lists a repo's branches. Nil disables
	// mirroring.
	Git   MirrorGit
	Repos registry.Store
	Now   func() time.Time
	// Managed reports which of rec's branches are GitHub-managed
	// (.gitstack/policy.toml [mirror] github_managed): GitHub owns them, so
	// they are never pushed. Nil manages nothing.
	Managed func(ctx context.Context, rec registry.Repo) (func(branch string) bool, error)
	// OnOutcome, when set, is called after each branch push records its
	// outcome (err nil on success), from the queue worker with no lock held.
	// CI request branches and deletions are not reported. Set it before the
	// first push.
	OnOutcome func(rec registry.Repo, ref, sha string, err error)
	// Pending holds a PendingPush marker for each branch with a push queued
	// or running, so a land can tell a push on its way from a mirror that is
	// stuck. It is a ttlstore.Store so the markers can move to a shared
	// backend with the rest of the cross-request state. Nil: an
	// in-memory store, made on first use.
	Pending ttlstore.Store[PendingPush]
	// RetryDelays, when not nil, replaces mirrorRetryDelays for this
	// mirror's pushes. Set it before the first push.
	RetryDelays []time.Duration

	mu     sync.Mutex
	queues map[string]*mirrorQueue // key: queueKey, the repo's id

	// workers counts the running drain workers, including those of queues
	// ForgetRepo detached. A worker runs until its queue is empty, so zero
	// means no push is queued or running anywhere. idle is closed when the
	// count drops to zero (nil while it is zero); WaitIdle waits on it.
	workersMu sync.Mutex
	workers   int
	idle      chan struct{}
}

type mirrorQueue struct {
	m        *Mirror
	ns, name string

	mu      sync.Mutex
	pending []*queuedPush // FIFO; at most one entry per ref
	running bool
	// lastPushed is the last SHA successfully pushed to the mirror per ref —
	// the lease base for the next push of that ref. Seeded from the per-ref
	// status rows on first use so it survives restarts.
	lastPushed map[string]string
	// inflight is the ref drain is pushing right now ("" when idle). It has
	// left pending, so RecordInSync checks it too.
	inflight string
	current  *queuedPush // inflight's push, nil when idle
	// outcomes counts recorded push outcomes per ref, success or failure.
	// RecordInSync compares it against a mark taken before its caller read
	// GitHub, so an outcome recorded in between (which may have moved
	// GitHub, or failed) is never overwritten by an older observation.
	outcomes map[string]uint64
}

// MirrorGit is the git side a Mirror pushes through: one push attempt per
// call (gitserver.GitHub.MirrorPush), GitHub's branches and tags, and the
// repo's own (gitserver.Reads.Refs, Tags). gitserver/local implements it.
type MirrorGit interface {
	MirrorPush(ctx context.Context, repo gitserver.RepoID, moves []gitserver.MirrorMove) ([]gitserver.MirrorOutcome, error)
	MirrorHeads(ctx context.Context, repo gitserver.RepoID) (map[string]string, error)
	MirrorTags(ctx context.Context, repo gitserver.RepoID) (map[string]string, error)
	Refs(ctx context.Context, repo gitserver.RepoID) (gitserver.Refs, error)
	Tags(ctx context.Context, repo gitserver.RepoID) (map[string]string, error)
}

// PendingPush is a branch push to GitHub that is queued or running: the
// tip it pushes, when it was queued, and whether the worker has started it.
// A coalesced update moves the marker to the newer tip.
type PendingPush struct {
	SHA      string
	QueuedAt time.Time
	Pushing  bool
	// Expires is the marker's own expiry, kept so an update can leave it.
	Expires time.Time
}

// PendingPush returns the marker of the push of branch to rec's GitHub
// mirror that is queued or running, if any. Safe on a nil Mirror.
//
// Read it before the branch's status row: a push records its outcome in
// the row before it clears its marker, so a reader that finds no marker
// sees the outcome of any push that finished in between.
func (m *Mirror) PendingPush(rec registry.Repo, branch string) (PendingPush, bool) {
	if m == nil {
		return PendingPush{}, false
	}
	p, ok, err := m.pendingStore().Get(context.Background(), pendingKey(rec, "refs/heads/"+branch))
	if err != nil {
		// No marker is what a reader saw before markers existed: the
		// land reads the branch's status row instead.
		log.Warn("github mirror: read pending marker", "repo", rec.QualifiedName(), "branch", branch, "err", err)
		return PendingPush{}, false
	}
	return p, ok
}

func pendingKey(rec registry.Repo, ref string) string {
	return queueKey(rec) + " " + ref
}

// queueKey is what a repo's queue and pending markers are kept under: its
// id, so a rename keeps one queue (no second drain pushes the same refs)
// and a repo created at its old name shares nothing with it; its name for
// a record with no id.
func queueKey(rec registry.Repo) string {
	if rec.ID != "" {
		return rec.ID
	}
	return rec.QualifiedName()
}

// current is rec as the registry has it now, found by its id: a push
// queued before a rename records its outcome under the repo's new name,
// never under the old one, which a new repo may hold. rec itself when the
// registry has no such repo or rec has no id.
func (m *Mirror) current(ctx context.Context, rec registry.Repo) registry.Repo {
	if m.Repos == nil || rec.ID == "" {
		return rec
	}
	if r, ok := m.Repos.ByID(ctx, rec.ID); ok && r != nil {
		return *r
	}
	return rec
}

// pendingStore returns the marker store, making the in-memory one on first
// use. It takes m.mu, so never call it with a queue's lock held.
func (m *Mirror) pendingStore() ttlstore.Store[PendingPush] {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Pending == nil {
		m.Pending = ttlstore.NewMemory(m.now, ttlstore.Options[PendingPush]{MaxKeys: mirrorPendingMaxKeys, EvictOldest: true})
	}
	return m.Pending
}

// tracked reports whether an update gets a pending marker: a branch moved
// to a commit. CI request branches have no forge branch to gate, and a
// deletion has no commit to wait for.
func tracked(u RefUpdate) bool {
	return IsBranchUpdate(u.Ref) && !IsCIRef(u.Ref) && u.New != "" && u.New != ZeroSHA
}

// markQueued sets ref's marker to u's tip, queued now.
func (q *mirrorQueue) markQueued(st ttlstore.Store[PendingPush], rec registry.Repo, u RefUpdate) {
	if !tracked(u) {
		return
	}
	now := q.m.now()
	exp := now.Add(mirrorPendingTTL)
	if err := st.Put(context.Background(), pendingKey(rec, u.Ref), PendingPush{SHA: u.New, QueuedAt: now, Expires: exp}, exp); err != nil {
		log.WarnContext(context.Background(), "github mirror: pending marker not recorded", "repo", rec.QualifiedName(), "ref", u.Ref, "err", err)
	}
}

// markPushing marks ref's marker as started when it is still u's tip, and
// gives it a fresh expiry for the push itself.
func (q *mirrorQueue) markPushing(st ttlstore.Store[PendingPush], rec registry.Repo, u RefUpdate) {
	if !tracked(u) {
		return
	}
	exp := q.m.now().Add(mirrorPendingTTL)
	_ = st.Update(context.Background(), pendingKey(rec, u.Ref), func(v PendingPush, ok bool) (PendingPush, time.Time, bool) {
		if !ok || v.SHA != u.New {
			return v, v.Expires, ok
		}
		v.Pushing, v.Expires = true, exp
		return v, exp, true
	})
}

// clearPending drops ref's marker when it is still u's tip: a newer update
// queued while this one ran keeps its own.
func clearPending(st ttlstore.Store[PendingPush], rec registry.Repo, u RefUpdate) {
	if !tracked(u) {
		return
	}
	_ = st.Update(context.Background(), pendingKey(rec, u.Ref), func(v PendingPush, ok bool) (PendingPush, time.Time, bool) {
		if !ok || v.SHA == u.New {
			return PendingPush{}, time.Time{}, false
		}
		return v, v.Expires, true
	})
}

type queuedPush struct {
	rec     registry.Repo
	update  RefUpdate
	outcome PushOutcome // written before done is closed
	done    chan struct{}
	refused error // why the last attempt failed, while there are more; under the queue's mu
}

// Depth reports the total number of queued-but-not-yet-pushed mirror updates
// across all repos, a backlog gauge for server health. Safe on a nil Mirror
// (mirroring disabled).
func (m *Mirror) Depth() int {
	if m == nil {
		return 0
	}
	// Copy the queue list, then count each queue without m.mu held: never
	// hold m.mu while waiting on a queue's lock.
	m.mu.Lock()
	queues := make([]*mirrorQueue, 0, len(m.queues))
	for _, q := range m.queues {
		queues = append(queues, q)
	}
	m.mu.Unlock()
	n := 0
	for _, q := range queues {
		q.mu.Lock()
		n += len(q.pending)
		q.mu.Unlock()
	}
	return n
}

// EnqueueRepo queues one serialized mirror push per branch or tag update
// and returns a ticket per queued update. It never blocks on the network.
// Updates to GitHub-managed branches (Managed) are dropped, with no ticket:
// GitHub owns them. So are a pull request's branches (IsPRRef): the PR's
// code never becomes a branch of the GitHub repo.
// Returns nil when mirroring is disabled or not configured for the repo. ctx
// covers only enqueue-time work; the pushes themselves run detached on the
// queue worker with their own bounded contexts (a caller's request ending
// must not cancel a mirror push).
func (m *Mirror) EnqueueRepo(ctx context.Context, rec registry.Repo, updates []RefUpdate) []*PushTicket {
	// An archived repo pushes nothing to GitHub: it is read-only there too.
	if m == nil || m.Git == nil || !rec.GitHubLink.Configured() || !rec.GitHubLink.MirrorEnabled || rec.Archived() {
		return nil
	}
	q := m.queue(ctx, rec)
	var managed func(string) bool
	var tickets []*PushTicket
	for _, u := range updates {
		if (!IsBranchUpdate(u.Ref) && !IsTagRef(u.Ref)) || IsPRRef(u.Ref) {
			continue
		}
		if IsBranchUpdate(u.Ref) && !IsCIRef(u.Ref) {
			if managed == nil {
				managed = m.managedFor(ctx, rec)
			}
			if managed(strings.TrimPrefix(u.Ref, "refs/heads/")) {
				continue // GitHub owns it; never pushed
			}
		}
		tickets = append(tickets, q.add(rec, u))
	}
	return tickets
}

// managedFor returns rec's GitHub-managed predicate. An unreadable policy
// manages nothing (logged), so enforcement fails open: an update to a
// managed branch enqueued then is pushed like any other, and its lease only
// refuses it if GitHub moved since gs last confirmed the branch. It is rare:
// the push hook refuses pushes and lands into managed branches, so such an
// update needs a policy read to fail here after one succeeded there.
func (m *Mirror) managedFor(ctx context.Context, rec registry.Repo) func(string) bool {
	none := func(string) bool { return false }
	if m.Managed == nil {
		return none
	}
	f, err := m.Managed(ctx, rec)
	if err != nil || f == nil {
		if err != nil {
			log.WarnContext(ctx, "github mirror: landing policy unreadable; github_managed not applied", "repo", rec.QualifiedName(), "err", err)
		}
		return none
	}
	return f
}

// ErrForceManaged refuses a resync --force of a GitHub-managed branch: it
// would push over a branch GitHub owns. Remove it from the list first.
type ErrForceManaged struct{ Branches []string }

func (e *ErrForceManaged) Error() string {
	return strings.Join(e.Branches, ", ") + ": managed on GitHub (.gitstack/policy.toml [mirror] github_managed); remove it from that list before forcing GitStack's version onto GitHub"
}

// ErrMirrorUnreadable means GitHub's branches could not be listed, so a
// resync cannot tell which branches are safe to push and pushes nothing.
var ErrMirrorUnreadable = errors.New("could not read the GitHub mirror's branches")

// ResyncSkip is a branch a resync leaves alone: GitHub's tip moved outside
// GitStack. Forge is "" for a branch GitStack no longer has (a leftover
// status row whose deletion would discard GitHub's commits).
type ResyncSkip struct {
	Branch string
	GitHub string
	Forge  string
}

// ResyncTagSkip is a tag a resync leaves alone: GitHub has it at another
// object than GitStack does.
type ResyncTagSkip struct {
	Tag    string
	GitHub string
	Forge  string
}

// ResyncPlan is what a resync will do to each branch. Build it with
// PlanResync and carry it out with RunResync.
type ResyncPlan struct {
	// Pushing names the branches the resync updates (or deletes) on GitHub.
	Pushing []string
	// Skipped are the branches GitHub moved outside GitStack.
	Skipped []ResyncSkip
	// Managed are the GitHub-managed branches: GitHub owns them, so a
	// resync never pushes them.
	Managed []string
	// PushingTags names the tags the resync creates on GitHub: the ones
	// GitHub lacks. A resync never moves or deletes a tag GitHub has.
	PushingTags []string
	// SkippedTags are the tags GitHub has at another object. Neither side
	// is changed: a repo owner settles it by deleting the tag on one side.
	SkippedTags []ResyncTagSkip
	updates     []RefUpdate
	inSync      map[string]string // ref -> tip both sides already share
	mark        OutcomeMark       // taken before GitHub was read, for inSync
	// dropRows are status rows for branches neither side has any more: the
	// row is deleted, nothing is pushed.
	dropRows []string
}

// PlanResync decides, per branch, whether making GitHub match GitStack is
// safe. It is when GitHub lacks the branch or still has the tip gs last
// pushed or saw there: GitHub is merely behind.
// Any other GitHub tip was moved outside GitStack (a rollback on GitHub, a
// commit pushed there), and ancestry cannot tell that apart from a dropped
// push, so the branch is skipped unless named in force. Pushes lease on the
// tip read here, so a branch GitHub moves between plan and push is refused,
// not overwritten.
//
// A status row for a branch GitStack no longer has (a failed deletion push)
// is dropped outright when GitHub lacks the branch too, and otherwise plans
// a deletion under the same rule, leased on the known tip.
//
// A pull request's branch (IsPRRef) is left out of the plan altogether,
// forced or not: it is never pushed, and one GitHub already has is never
// deleted.
func (m *Mirror) PlanResync(ctx context.Context, rec registry.Repo, force []string) (ResyncPlan, error) {
	if m == nil || m.Git == nil {
		return ResyncPlan{}, ErrDisabled
	}
	if !rec.GitHubLink.Configured() || !rec.GitHubLink.MirrorEnabled {
		return ResyncPlan{}, ErrDisabled
	}
	tips, err := m.branchTips(ctx, rec)
	if err != nil {
		return ResyncPlan{}, err
	}
	mark := m.MarkOutcomes(ctx, rec)
	heads, err := m.Git.MirrorHeads(ctx, rec.RepoID())
	if err != nil {
		return ResyncPlan{}, fmt.Errorf("%w: %w", ErrMirrorUnreadable, err)
	}
	var rows []registry.MirrorRefStatus
	if m.Repos != nil {
		if rows, err = m.Repos.ListGitHubMirrorRefStatus(ctx, rec.Namespace, rec.Name); err != nil {
			return ResyncPlan{}, err
		}
	}
	recorded := m.KnownTips(ctx, rec)
	managed := m.managedFor(ctx, rec)
	forced := make(map[string]bool, len(force))
	var forcedManaged []string
	for _, b := range force {
		forced[b] = true
		if managed(b) {
			forcedManaged = append(forcedManaged, b)
		}
	}
	if len(forcedManaged) > 0 {
		return ResyncPlan{}, &ErrForceManaged{Branches: forcedManaged}
	}
	plan := ResyncPlan{inSync: map[string]string{}, mark: mark}
	// safe reports whether GitHub is where gs last knew it was (or lacks the
	// branch), and returns the lease to push under.
	safe := func(ref, gh string) (string, bool) {
		branch := strings.TrimPrefix(ref, "refs/heads/")
		switch {
		case gh == "":
			return ZeroSHA, true
		case gh == recorded[ref], forced[branch]:
			return gh, true
		}
		return "", false
	}
	local := make(map[string]bool, len(tips))
	for _, b := range tips {
		local[b.ref] = true
		if IsPRRef(b.ref) {
			continue
		}
		branch := strings.TrimPrefix(b.ref, "refs/heads/")
		gh := heads[branch]
		if managed(branch) {
			plan.Managed = append(plan.Managed, branch)
			if gh == b.sha {
				plan.inSync[b.ref] = b.sha
			}
			continue
		}
		if gh == b.sha {
			plan.inSync[b.ref] = b.sha
			continue
		}
		lease, ok := safe(b.ref, gh)
		if !ok {
			plan.Skipped = append(plan.Skipped, ResyncSkip{Branch: branch, GitHub: gh, Forge: b.sha})
			continue
		}
		plan.Pushing = append(plan.Pushing, branch)
		plan.updates = append(plan.updates, RefUpdate{Old: lease, New: b.sha, Ref: b.ref, Expect: lease})
	}
	for _, st := range rows {
		if local[st.Ref] || !IsBranchUpdate(st.Ref) || IsPRRef(st.Ref) {
			continue
		}
		branch := strings.TrimPrefix(st.Ref, "refs/heads/")
		if managed(branch) {
			continue
		}
		gh := heads[branch]
		if gh == "" {
			plan.dropRows = append(plan.dropRows, st.Ref)
			continue
		}
		lease, ok := safe(st.Ref, gh)
		if !ok {
			plan.Skipped = append(plan.Skipped, ResyncSkip{Branch: branch, GitHub: gh})
			continue
		}
		plan.Pushing = append(plan.Pushing, branch)
		plan.updates = append(plan.updates, RefUpdate{Old: lease, New: ZeroSHA, Ref: st.Ref, Expect: lease})
	}
	if err := m.planTags(ctx, rec, &plan, rows); err != nil {
		return ResyncPlan{}, err
	}
	return plan, nil
}

// planTags adds the tags to a resync plan: each tag GitHub lacks is
// created there (leased on its absence), and one GitHub has at another
// object is skipped. A tag only GitHub has is left alone, and a status row
// for a tag neither side has any more is dropped.
func (m *Mirror) planTags(ctx context.Context, rec registry.Repo, plan *ResyncPlan, rows []registry.MirrorRefStatus) error {
	local, err := m.Git.Tags(ctx, rec.RepoID())
	if err != nil {
		return err
	}
	gh, err := m.Git.MirrorTags(ctx, rec.RepoID())
	if err != nil {
		return fmt.Errorf("%w: %w", ErrMirrorUnreadable, err)
	}
	names := make([]string, 0, len(local))
	for name := range local {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		ref, obj := "refs/tags/"+name, local[name]
		switch gh[name] {
		case obj:
			// In sync. A tag never moves, so there is nothing to record.
		case "":
			plan.PushingTags = append(plan.PushingTags, name)
			plan.updates = append(plan.updates, RefUpdate{Old: ZeroSHA, New: obj, Ref: ref, Expect: ZeroSHA})
		default:
			plan.SkippedTags = append(plan.SkippedTags, ResyncTagSkip{Tag: name, GitHub: gh[name], Forge: obj})
		}
	}
	for _, st := range rows {
		name, ok := strings.CutPrefix(st.Ref, "refs/tags/")
		if ok && local[name] == "" && gh[name] == "" && !strings.HasPrefix(st.Error, inboundTagConflictPrefix) {
			plan.dropRows = append(plan.dropRows, st.Ref)
		}
	}
	return nil
}

// KnownTips returns, per ref, the tip gs last knew GitHub had: the queue's
// lease bases, seeded from the status rows (whose SHA is always the last
// tip confirmed on GitHub, failing rows included) and kept current by every
// successful push and RecordInSync. A GitHub tip that is neither GitStack's
// nor this one was moved on GitHub directly.
func (m *Mirror) KnownTips(ctx context.Context, rec registry.Repo) map[string]string {
	if m == nil {
		return nil
	}
	q := m.queue(ctx, rec)
	q.mu.Lock()
	defer q.mu.Unlock()
	known := make(map[string]string, len(q.lastPushed))
	for ref, sha := range q.lastPushed {
		known[ref] = sha
	}
	return known
}

// RunResync carries out a plan: it records the branches both sides already
// share, drops status rows for branches neither side has, queues the planned
// pushes through the per-repo queue, and waits for their outcomes.
//
// A ref with a push already pending is left to that push rather than
// coalesced into it: merging would either drop the plan's lease or impose it
// on an update planned from different state. A branch named in force with a
// normal push pending is therefore just not forced this run.
func (m *Mirror) RunResync(ctx context.Context, rec registry.Repo, plan ResyncPlan) error {
	if m == nil || m.Git == nil {
		return ErrDisabled
	}
	if !rec.GitHubLink.Configured() || !rec.GitHubLink.MirrorEnabled {
		return ErrDisabled
	}
	m.RecordInSync(ctx, rec, plan.inSync, plan.mark)
	if m.Repos != nil {
		for _, ref := range plan.dropRows {
			if err := m.Repos.DeleteGitHubMirrorRefStatus(ctx, rec.Namespace, rec.Name, ref); err != nil {
				log.WarnContext(ctx, "github mirror ref status delete failed", "repo", rec.QualifiedName(), "ref", ref, "err", err)
			}
		}
	}
	q := m.queue(ctx, rec)
	var tickets []*PushTicket
	for _, u := range plan.updates {
		if t := q.addUnlessPending(rec, u); t != nil {
			tickets = append(tickets, t)
		}
	}
	var lastErr error
	for _, t := range tickets {
		out, done := t.Wait(ctx)
		if !done {
			return ctx.Err()
		}
		if out.Err != nil {
			lastErr = out.Err
		}
	}
	return lastErr
}

// PushMoves queues moves for rec's GitHub mirror, each on its own lease,
// and waits for them: how a history rewrite reaches GitHub. Unlike a land's
// or a push's updates, they include the branches GitHub manages and may move
// a tag, since the repo's owner asked for every ref to change. A push of the
// ref that was already queued is waited for instead, and counts when it was
// of the same commit. The error is what GitHub said to a ref it refused, the
// last attempt's when ctx ends before the queue is done trying, or ctx's; the
// queue goes on with what is left.
func (m *Mirror) PushMoves(ctx context.Context, rec registry.Repo, moves []gitserver.MirrorMove) error {
	if m == nil || m.Git == nil {
		return ErrDisabled
	}
	q := m.queue(ctx, rec)
	var tickets []*PushTicket
	left := ""
	for _, mv := range moves {
		u := RefUpdate{Old: mv.Lease, New: mv.New, Ref: "refs/heads/" + mv.Branch, Expect: mv.Lease}
		if mv.Tag != "" {
			u.Ref = "refs/tags/" + mv.Tag
		}
		if u.Expect == "" || u.New == "" || IsPRRef(u.Ref) {
			return fmt.Errorf("github mirror: %s: a rewrite only moves a ref from a tip it read", u.Ref)
		}
		t, _ := q.addOrJoin(rec, u)
		tickets = append(tickets, t)
	}
	var untried error
	var refused []error
	refuse := func(ref string, err error) {
		refused = append(refused, fmt.Errorf("%s: %w", strings.TrimPrefix(strings.TrimPrefix(ref, "refs/heads/"), "refs/"), saidByGitHub(err)))
	}
	for i, t := range tickets {
		out, done := t.Wait(ctx)
		switch {
		case !done:
			q.mu.Lock()
			why := t.p.refused
			q.mu.Unlock()
			if why != nil {
				refuse(t.Ref, why)
			} else {
				untried = ctx.Err()
			}
		case out.Err != nil:
			refuse(out.Ref, out.Err)
		case out.SHA != moves[i].New:
			left = out.Ref
		}
	}
	switch {
	case len(refused) > 1:
		return fmt.Errorf("%w (and %d more)", refused[0], len(refused)-1)
	case len(refused) == 1:
		return refused[0]
	case untried != nil:
		return untried
	case left != "":
		return fmt.Errorf("%s: another push to it went first", left)
	}
	return nil
}

// saidByGitHub is err with only GitHub's own words in its text, when git's
// output has any.
func saidByGitHub(err error) error {
	var said []string
	for line := range strings.Lines(err.Error()) {
		if _, words, ok := strings.Cut(line, "remote: "); ok && strings.TrimSpace(words) != "" {
			said = append(said, strings.TrimSpace(words))
		}
	}
	if len(said) == 0 {
		return err
	}
	return &githubSaid{words: strings.Join(said, " "), err: err}
}

type githubSaid struct {
	words string
	err   error
}

func (e *githubSaid) Error() string { return "GitHub says: " + e.words }
func (e *githubSaid) Unwrap() error { return e.err }

// OutcomeMark is the per-ref push outcome count for rec, to take before
// reading GitHub for a later RecordInSync: refs with an outcome recorded
// since are skipped there.
type OutcomeMark map[string]uint64

// MarkOutcomes takes an OutcomeMark for rec.
func (m *Mirror) MarkOutcomes(ctx context.Context, rec registry.Repo) OutcomeMark {
	if m == nil {
		return nil
	}
	q := m.queue(ctx, rec)
	q.mu.Lock()
	defer q.mu.Unlock()
	mark := make(OutcomeMark, len(q.outcomes))
	for ref, n := range q.outcomes {
		mark[ref] = n
	}
	return mark
}

// RecordInSync notes that GitHub and GitStack were seen to agree on these
// branch tips (ref to SHA), as an inbound pull or a resync finds: the per-ref
// status row is set to the tip with no error, and the tip becomes the lease
// base for the ref's next push. Without this a branch that only ever reached
// GitHub some other way (pushed there directly, then pulled into GitStack)
// has no row and reads as never mirrored.
//
// Rows are written only when they change, since the reconcile poll calls this
// for every branch every cycle. A ref with a push pending or running is left
// to that push, which records its own outcome, and so is a ref with an
// outcome recorded since mark was taken (before the caller read GitHub): the
// observation is older than that outcome, which may have moved GitHub or
// failed. The queue lock is held across the writes so no push for these refs
// can start and record in between (a push records its outcome while still
// in flight).
func (m *Mirror) RecordInSync(ctx context.Context, rec registry.Repo, tips map[string]string, mark OutcomeMark) {
	if m == nil || m.Repos == nil || len(tips) == 0 {
		return
	}
	if !rec.GitHubLink.Configured() || !rec.GitHubLink.MirrorEnabled {
		return
	}
	ns, name := rec.Namespace, rec.Name
	rows, err := m.Repos.ListGitHubMirrorRefStatus(ctx, ns, name)
	if err != nil {
		log.WarnContext(ctx, "github mirror status read failed", "repo", rec.QualifiedName(), "err", err)
		return
	}
	current := make(map[string]registry.MirrorRefStatus, len(rows))
	for _, st := range rows {
		current[st.Ref] = st
	}
	q := m.queue(ctx, rec)
	q.mu.Lock()
	defer q.mu.Unlock()
	busy := map[string]bool{q.inflight: true}
	for _, p := range q.pending {
		busy[p.update.Ref] = true
	}
	when := m.now().UTC().Format(time.RFC3339)
	for ref, sha := range tips {
		if busy[ref] || q.outcomes[ref] != mark[ref] || !IsBranchUpdate(ref) || IsCIRef(ref) || sha == "" || sha == ZeroSHA {
			continue
		}
		q.lastPushed[ref] = sha
		if st, ok := current[ref]; ok && st.SHA == sha && st.Error == "" {
			continue
		}
		if err := m.Repos.SetGitHubMirrorRefStatus(ctx, ns, name, ref, sha, when, ""); err != nil {
			log.WarnContext(ctx, "github mirror ref status update failed", "repo", rec.QualifiedName(), "err", err)
		}
	}
}

// RetryFailing re-enqueues a mirror push for every ref whose last recorded
// outcome is a failure, so a transient push failure self-heals instead of
// waiting for a manual resync. Every retry is strict: it leases on the
// tip last confirmed on GitHub (absent when none is known), so a genuine
// revocation or a change made on GitHub keeps failing and the health surfaces
// stay honest. A failing ref that no longer exists locally retries as a
// deletion under the same lease; deleting a branch GitHub already lacks
// converges, clearing the row.
// A ref that already has a pending queue entry is skipped: the updates here
// are built from a tip snapshot taken outside the queue lock, so coalescing
// into a live entry could adopt a stale target, and the pending push records
// a fresh outcome for the ref anyway (a still-failing row retries next
// cycle). Returns the tickets for the enqueued retries without waiting on
// them.
//
// Tags retry the same way: a create GitHub refused (it has another object
// under the name) keeps expecting the tag absent, so it keeps failing until
// a person deletes one side; a transient failure heals.
func (m *Mirror) RetryFailing(ctx context.Context, rec registry.Repo) ([]*PushTicket, error) {
	if m == nil || m.Git == nil || m.Repos == nil {
		return nil, nil
	}
	if !rec.GitHubLink.Configured() || !rec.GitHubLink.MirrorEnabled {
		return nil, nil
	}
	statuses, err := m.Repos.ListGitHubMirrorRefStatus(ctx, rec.Namespace, rec.Name)
	if err != nil {
		return nil, err
	}
	managed := m.managedFor(ctx, rec)
	failing := statuses[:0]
	tagsFailing := false
	for _, st := range statuses {
		switch {
		case st.Error == "", IsPRRef(st.Ref):
		case IsTagRef(st.Ref) && !strings.HasPrefix(st.Error, inboundTagConflictPrefix):
			failing = append(failing, st)
			tagsFailing = true
		case IsBranchUpdate(st.Ref) && !managed(strings.TrimPrefix(st.Ref, "refs/heads/")):
			failing = append(failing, st)
		}
	}
	if len(failing) == 0 {
		return nil, nil
	}
	// One ref listing for all rows: a per-row rev-parse whose failure is
	// ambiguous ("ref missing" vs "repo unreadable") could turn a local read
	// error into a mirror-branch deletion. A listing failure aborts instead.
	tips, err := m.branchTips(ctx, rec)
	if err != nil {
		return nil, err
	}
	local := make(map[string]string, len(tips))
	for _, b := range tips {
		local[b.ref] = b.sha
	}
	if tagsFailing {
		tags, err := m.Git.Tags(ctx, rec.RepoID())
		if err != nil {
			return nil, err
		}
		for name, obj := range tags {
			local["refs/tags/"+name] = obj
		}
	}
	known := m.KnownTips(ctx, rec)
	var updates []RefUpdate
	for _, st := range failing {
		lease := known[st.Ref]
		if lease == "" {
			lease = ZeroSHA
		}
		sha, ok := local[st.Ref]
		if !ok {
			sha = ZeroSHA
		}
		// Push the CURRENT local tip (the branch may have moved since the
		// failure).
		updates = append(updates, RefUpdate{Old: lease, New: sha, Ref: st.Ref, Expect: lease})
	}
	q := m.queue(ctx, rec)
	var tickets []*PushTicket
	for _, u := range updates {
		if t := q.addUnlessPending(rec, u); t != nil {
			tickets = append(tickets, t)
		}
	}
	return tickets, nil
}

// ForgetRepo drops the repo's in-memory mirror queue. Call it when the repo
// is deleted (alongside socket.ForgetRepo): the queue caches per-ref lease
// bases, which would otherwise leak with the map entry. An in-flight drain
// finishes harmlessly against the detached queue — recordOutcome's writes
// fail the repo FK and are log-and-continue.
func (m *Mirror) ForgetRepo(rec registry.Repo) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.queues, queueKey(rec))
}

func (m *Mirror) queue(ctx context.Context, rec registry.Repo) *mirrorQueue {
	key, ns, name := queueKey(rec), rec.Namespace, rec.Name
	m.mu.Lock()
	if q := m.queues[key]; q != nil {
		m.mu.Unlock()
		return q
	}
	m.mu.Unlock()

	// Seed the lease bases from the persisted per-ref outcomes so the first
	// push after a restart leases on the last known-mirrored tip instead of
	// the caller's point-in-time pre-image. The read runs OUTSIDE m.mu: it is
	// DB I/O (a slow database can stall it for seconds) and m.mu gates
	// Enqueue for every repo. Losing the install race below just discards an
	// equivalent snapshot — pushes only complete through an installed queue,
	// so the winner's lease state is at least as fresh as this read.
	// The queue outlives the caller, so a caller that gives up must not
	// leave it seeded empty: the read keeps ctx's span but not its cancel.
	seed := map[string]string{}
	if m.Repos != nil {
		if statuses, err := m.Repos.ListGitHubMirrorRefStatus(context.WithoutCancel(ctx), ns, name); err == nil {
			for _, st := range statuses {
				// A row's SHA is the last tip confirmed on GitHub, failing
				// rows included (recordOutcome keeps it on a failure).
				if st.SHA != "" && st.SHA != ZeroSHA {
					seed[st.Ref] = st.SHA
				}
			}
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.queues == nil {
		m.queues = map[string]*mirrorQueue{}
	}
	if q := m.queues[key]; q != nil {
		return q
	}
	q := &mirrorQueue{m: m, ns: ns, name: name, lastPushed: seed, outcomes: map[string]uint64{}}
	m.queues[key] = q
	return q
}

// add appends the update to the queue (or coalesces it into the pending
// update for the same ref) and starts the drain worker if idle.
func (q *mirrorQueue) add(rec registry.Repo, u RefUpdate) *PushTicket {
	st := q.m.pendingStore()
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, p := range q.pending {
		if p.update.Ref == u.Ref {
			// Coalesce: keep the earliest pre-image, adopt the newest target.
			// Only not-yet-started entries live in pending, so the in-flight
			// push (if any) is never mutated.
			p.update.New = u.New
			if u.Expect != "" {
				// A resync's lease was read from GitHub just now: it is the
				// one the merged push must hold to.
				p.update.Expect = u.Expect
			}
			if u.Old == "" {
				// An empty pre-image is an unconditional force (a CI
				// request branch, which GitStack alone owns): it must win the
				// coalesce, or the merged push would go out leased and be
				// refused by a mirror only GitStack writes.
				p.update.Old = ""
			}
			p.rec = rec
			q.markQueued(st, rec, p.update)
			return &PushTicket{Ref: u.Ref, p: p}
		}
	}
	return q.appendLocked(st, rec, u)
}

// addUnlessPending appends the update only when the ref has no pending queue
// entry, returning nil otherwise. RetryFailing's coalesce-free variant of add.
func (q *mirrorQueue) addUnlessPending(rec registry.Repo, u RefUpdate) *PushTicket {
	if t, added := q.addOrJoin(rec, u); added {
		return t
	}
	return nil
}

// addOrJoin is addUnlessPending with the ticket of the push that is pending
// or running for the ref when there is one, which may be of another commit.
func (q *mirrorQueue) addOrJoin(rec registry.Repo, u RefUpdate) (t *PushTicket, added bool) {
	st := q.m.pendingStore()
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.current != nil && q.inflight == u.Ref {
		// The running push records a fresh outcome for the ref; an update
		// planned from state it is changing would race it.
		return &PushTicket{Ref: u.Ref, p: q.current}, false
	}
	for _, p := range q.pending {
		if p.update.Ref == u.Ref {
			return &PushTicket{Ref: u.Ref, p: p}, false
		}
	}
	return q.appendLocked(st, rec, u), true
}

// appendLocked appends a fresh queue entry, marks it pending in st, and
// starts the drain worker if idle. Callers must hold q.mu. The marker is
// set before the worker can see the entry, so its outcome always clears it.
func (q *mirrorQueue) appendLocked(st ttlstore.Store[PendingPush], rec registry.Repo, u RefUpdate) *PushTicket {
	p := &queuedPush{rec: rec, update: u, done: make(chan struct{})}
	q.markQueued(st, rec, u)
	q.pending = append(q.pending, p)
	if !q.running {
		q.running = true
		q.m.workerStarted()
		go q.drain()
	}
	return &PushTicket{Ref: u.Ref, p: p}
}

// workerStarted and workerDone keep the drain worker count. Both run with a
// queue's lock held, so they must never take one.
func (m *Mirror) workerStarted() {
	m.workersMu.Lock()
	defer m.workersMu.Unlock()
	if m.workers == 0 {
		m.idle = make(chan struct{})
	}
	m.workers++
}

func (m *Mirror) workerDone() {
	m.workersMu.Lock()
	defer m.workersMu.Unlock()
	m.workers--
	if m.workers == 0 {
		close(m.idle)
		m.idle = nil
	}
}

// WaitIdle blocks until no mirror push is queued or running in any repo, or
// until ctx is done. It reports whether the mirror went idle; false means ctx
// expired first and the remaining pushes keep running. Every push it waited
// for has recorded its outcome and closed its ticket. Shutdown calls it so a
// deploy does not cut off the pushes a land just queued. Safe on a nil
// Mirror.
func (m *Mirror) WaitIdle(ctx context.Context) bool {
	if m == nil {
		return true
	}
	for {
		m.workersMu.Lock()
		idle := m.idle
		m.workersMu.Unlock()
		if idle == nil {
			return true
		}
		select {
		case <-idle:
			// Loop: a push queued since may have started another worker.
		case <-ctx.Done():
			return false
		}
	}
}

// drain runs pushes for this repo one at a time until the queue empties.
// Detached from any request: each push attempt gets its own bounded context.
func (q *mirrorQueue) drain() {
	st := q.m.pendingStore()
	for {
		q.mu.Lock()
		if len(q.pending) == 0 {
			q.running = false
			q.m.workerDone()
			q.mu.Unlock()
			return
		}
		p := q.pending[0]
		q.pending = q.pending[1:]
		q.inflight, q.current = p.update.Ref, p
		// Under q.mu, so no coalesce can retarget the marker in between.
		q.markPushing(st, p.rec, p.update)
		q.mu.Unlock()

		err := q.m.pushOne(q, p)
		q.mu.Lock()
		q.inflight, q.current = "", nil
		q.mu.Unlock()
		p.outcome = PushOutcome{Ref: p.update.Ref, SHA: p.update.New, Err: err}
		close(p.done)
		if err != nil {
			log.WarnContext(context.Background(), "github mirror push failed",
				"repo", p.rec.QualifiedName(), "ref", p.update.Ref, "err", err)
		}
	}
}

// pushOne runs one queued update to completion — a bounded retry loop around
// individual push attempts — then records the terminal per-ref and repo-level
// outcome. Recording only the last attempt keeps the mirror-failing surfaces
// quiet while a transient blip retries; a lease rejection is deterministic
// (the mirror moved out-of-band), so it skips the retries and fails at once.
func (m *Mirror) pushOne(q *mirrorQueue, p *queuedPush) error {
	delays := mirrorRetryDelays
	if m.RetryDelays != nil {
		delays = m.RetryDelays
	}
	var err error
	for attempt := 0; ; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), mirrorPushTimeout)
		err = m.attemptPush(ctx, q, p)
		cancel()
		if err == nil || attempt >= len(delays) || isStaleInfo(err) {
			break
		}
		log.InfoContext(context.Background(), "github mirror push retrying",
			"repo", p.rec.QualifiedName(), "ref", p.update.Ref,
			"attempt", attempt+1, "err", err)
		q.mu.Lock()
		p.refused = err
		q.mu.Unlock()
		time.Sleep(delays[attempt])
	}
	m.recordOutcome(context.Background(), q, p, err)
	// The outcome is recorded first (see PendingPush), then the marker goes.
	clearPending(m.pendingStore(), p.rec, p.update)
	if m.OnOutcome != nil && tracked(p.update) {
		m.OnOutcome(p.rec, p.update.Ref, p.update.New, err)
	}
	return err
}

// attemptPush performs one mirror push on the git side (PushMirrorMove
// there). A refused lease is final unless GitHub already has the commit.
//
// An update leased on its own target is one the git side already put on
// GitHub (a land's push before its base moved, a land's catch-up to GitHub's
// tip): it succeeds without a push, so its outcome records the tip as
// confirmed. Pushing it would be a no-op at best, and a false failure when
// GitHub moved on again before the queue got to it.
func (m *Mirror) attemptPush(ctx context.Context, q *mirrorQueue, p *queuedPush) error {
	if u := p.update; u.Expect != "" && u.Expect == u.New && u.New != ZeroSHA {
		return nil
	}
	outs, err := m.Git.MirrorPush(ctx, p.rec.RepoID(),
		[]gitserver.MirrorMove{mirrorMove(p.update, q.leaseFor(p.update))})
	if err != nil {
		return err
	}
	if len(outs) != 1 {
		return fmt.Errorf("git push mirror: %d outcomes for one move", len(outs))
	}
	if !outs[0].OK {
		return errors.New(outs[0].Error)
	}
	return nil
}

// mirrorMove turns a queued update and its lease (see leaseFor) into the
// git side's move: ZeroSHA targets delete (leased like any push, a ZeroSHA
// lease expecting the branch gone already), an empty lease forces, and a
// ZeroSHA lease expects the branch to be absent.
func mirrorMove(u RefUpdate, lease string) gitserver.MirrorMove {
	mv := gitserver.MirrorMove{Branch: strings.TrimPrefix(u.Ref, "refs/heads/"), New: u.New}
	if tag, ok := strings.CutPrefix(u.Ref, "refs/tags/"); ok {
		mv.Branch, mv.Tag = "", tag
	}
	switch {
	case u.New == ZeroSHA:
		mv.New = ""
		if lease == ZeroSHA {
			mv.Strict = true
		} else {
			mv.Lease = lease
		}
	case lease == "":
		mv.Force = true
	case lease != ZeroSHA:
		mv.Lease = lease
	}
	return mv
}

// leaseFor picks the --force-with-lease base for an update, deletions
// included: the last tip confirmed on GitHub for the ref when known, else the
// caller's pre-image, with an explicit Expect (a resync's or a retry's)
// taking precedence. Empty means no lease: CI branches' unconditional force.
// A branch creation (pre-image ZeroSHA) with no known mirrored state leases
// on absence: ZeroSHA here means "the mirror must not have this ref", so a
// same-named branch created out-of-band on GitHub is refused, not clobbered.
//
// A refused lease is final (see gitserver.MirrorMove): the push records
// failing with the last confirmed tip, and mirror-status offers the two ways
// out. One case this cannot tell apart: a push GitHub accepted whose reply
// was lost (a timeout) records failing at the old tip. Its retry converges
// when GitStack has not moved since, because GitHub then already has the
// retried commit; if GitStack moved on in between, GitHub's tip is one gs
// never confirmed and the branch reads as changed on GitHub until someone
// resyncs it with --force.
//
// A tag's creation always expects the tag absent on GitHub, whatever gs
// last confirmed there: a tag never moves, so creating one never replaces
// another. (A delete and create of the same tag coalesced into one update
// keep the delete's pre-image, and lease on it like a branch.)
func (q *mirrorQueue) leaseFor(u RefUpdate) string {
	if u.Expect != "" {
		return u.Expect
	}
	if IsTagRef(u.Ref) && u.Old == ZeroSHA {
		return ZeroSHA
	}
	if u.Old == "" {
		return ""
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if last, ok := q.lastPushed[u.Ref]; ok {
		return last
	}
	return u.Old
}

// recordOutcome persists the per-ref outcome (source of truth for mirror
// health), refreshes the repo-level "last push attempt" slot, and advances the
// in-memory lease base on success.
//
// CI request branches (IsCIRef) record nothing: they have no forge branch, so
// a row would read as a phantom branch to mirror health and to PlanResync's
// and RetryFailing's gone-locally sweeps (which would delete it on GitHub). Their
// pushes are unleased, and the requester reads the outcome from its ticket.
func (m *Mirror) recordOutcome(ctx context.Context, q *mirrorQueue, p *queuedPush, pushErr error) {
	if pushErr != nil {
		errcount.Add(errcount.MirrorPushFailed)
	}
	if IsCIRef(p.update.Ref) {
		return
	}
	when := m.now().UTC().Format(time.RFC3339)
	errMsg := ""
	if pushErr != nil {
		errMsg = pushErr.Error()
	}
	cur := m.current(ctx, p.rec)
	ns, name := cur.Namespace, cur.Name
	u := p.update
	if err := m.Repos.SetGitHubMirrorStatus(ctx, ns, name, u.Ref, u.New, when, errMsg); err != nil {
		log.WarnContext(ctx, "github mirror status update failed", "repo", p.rec.QualifiedName(), "err", err)
	}
	// The per-ref row's SHA is the last tip confirmed on GitHub: the pushed
	// tip on success, and on a failure the tip known before it ("" when
	// none), never the attempted one. That is what lets a later resync or
	// retry tell a lagging GitHub from one changed there directly.
	rowSHA := u.New
	if pushErr != nil {
		q.mu.Lock()
		rowSHA = q.lastPushed[u.Ref]
		q.mu.Unlock()
	}
	// A tag keeps a row only while it fails: it never moves, so its last
	// confirmed object is the one GitStack has, and a row per tag ever
	// mirrored would only crowd mirror-status. A conflict the inbound path
	// recorded for the tag is its row, and stays until a person settles it.
	if IsTagRef(u.Ref) && m.inboundTagConflict(ctx, cur, u.Ref) {
		q.mu.Lock()
		q.outcomes[u.Ref]++
		q.mu.Unlock()
		return
	}
	if pushErr == nil && (u.New == ZeroSHA || IsTagRef(u.Ref)) {
		if err := m.Repos.DeleteGitHubMirrorRefStatus(ctx, ns, name, u.Ref); err != nil {
			log.WarnContext(ctx, "github mirror ref status delete failed", "repo", p.rec.QualifiedName(), "err", err)
		}
	} else if err := m.Repos.SetGitHubMirrorRefStatus(ctx, ns, name, u.Ref, rowSHA, when, errMsg); err != nil {
		log.WarnContext(ctx, "github mirror ref status update failed", "repo", p.rec.QualifiedName(), "err", err)
	}
	q.mu.Lock()
	q.outcomes[u.Ref]++
	if pushErr == nil {
		if u.New == ZeroSHA {
			delete(q.lastPushed, u.Ref)
		} else {
			q.lastPushed[u.Ref] = u.New
		}
	}
	q.mu.Unlock()
}

func (m *Mirror) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func IsBranchUpdate(ref string) bool {
	return strings.HasPrefix(ref, "refs/heads/") && strings.TrimPrefix(ref, "refs/heads/") != ""
}

// inboundTagConflictPrefix starts the error of a tag's row that the
// inbound path wrote (GitHub sent a tag GitStack has at another object).
// The outbound mirror never retries, overwrites or clears such a row.
const inboundTagConflictPrefix = "tag conflict:"

// inboundTagConflict reports whether ref's status row is an inbound tag
// conflict. An unreadable status reads as none.
func (m *Mirror) inboundTagConflict(ctx context.Context, rec registry.Repo, ref string) bool {
	rows, err := m.Repos.ListGitHubMirrorRefStatus(ctx, rec.Namespace, rec.Name)
	if err != nil {
		return false
	}
	for _, st := range rows {
		if st.Ref == ref {
			return strings.HasPrefix(st.Error, inboundTagConflictPrefix)
		}
	}
	return false
}

// isStaleInfo reports whether a push error is git's --force-with-lease
// rejection ("[rejected] ... (stale info)").
func isStaleInfo(err error) bool {
	return err != nil && strings.Contains(err.Error(), "stale info")
}

// branchTip is one local branch as a full ref and its tip.
type branchTip struct{ ref, sha string }

// branchTips lists rec's branches, in ref order, from the git side.
func (m *Mirror) branchTips(ctx context.Context, rec registry.Repo) ([]branchTip, error) {
	refs, err := m.Git.Refs(ctx, rec.RepoID())
	if err != nil {
		return nil, err
	}
	tips := make([]branchTip, 0, len(refs.Branches))
	base := "refs/heads/" + rec.BaseBranch()
	for _, b := range refs.Branches {
		if ref := "refs/heads/" + b.Name; IsBranchUpdate(ref) {
			tips = append(tips, branchTip{ref: ref, sha: b.SHA})
		}
	}
	// The base branch goes first: GitHub makes the first branch pushed to
	// an empty repository its default, so a resync into a new mirror keeps
	// GitStack's default branch.
	for i, t := range tips {
		if t.ref == base && i > 0 {
			copy(tips[1:i+1], tips[:i])
			tips[0] = t
			break
		}
	}
	return tips, nil
}
