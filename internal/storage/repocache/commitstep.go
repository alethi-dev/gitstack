package repocache

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/tracing"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/oklog/ulid/v2"
	"golang.org/x/sync/errgroup"
)

// The reference-transaction hook's states, as git passes them.
const (
	StatePrepared  = "prepared"
	StateCommitted = "committed"
	StateAborted   = "aborted"
)

// DefaultDeleteCap is how many distinct refs one git command may delete
// under a write lease without a declared bulk delete (commit step, step
// 4): the second guard, behind rule 7, against git housekeeping erasing
// refs. It counts per git process (gitcmd.CommandIDEnv), not per
// transaction, because gc and pack-refs send one transaction per loose
// ref; an operation that runs many commands, each deleting a few refs
// (a land's cleanup, a stack abandon), is not capped as a whole.
//
// Today's lifecycle paths delete one ref per git process. The admin
// prune of invalid reviews (gitserver.RepairPruneInvalid, which runs
// PruneInvalidReviews and its RepairDanglingPatchsets) deletes all its
// pins in one command, and declares a bulk delete for its lease
// (repolock.WithBulkDelete). PruneForeignRefs runs on the import's temp
// clone, outside a lease, and purgerefs chunks its deletes under the cap.
const DefaultDeleteCap = 50

var (
	// ErrRefused matches every refusal of the commit step. A refusal makes
	// git abort ("ref updates aborted by hook" in git 2.39); Write.Refusal
	// and Write.Explain say why.
	ErrRefused = errors.New("repocache: ref transaction refused")
	// ErrRetry matches a refusal a caller may retry once Write.Explain has
	// resynced the cache: a ref moved, or the orphan sweep claimed the
	// upload before its commit (a retry uploads under a fresh name).
	ErrRetry = errors.New("repocache: retry after a resync")
	// ErrInconsistent is a cache behind the truth under a live lease. The
	// cache synced when the lease was taken and nobody else can write, so
	// the truth and the cache disagree about what is stored: not a race
	// to retry, a fault to report.
	ErrInconsistent = errors.New("repocache: the cache and the truth disagree under a live lease")
)

// Reason is why the commit step refused a transaction.
type Reason string

const (
	ReasonNoLease        Reason = "no write lease"   // no token, or not a live operation's
	ReasonLeaseLost      Reason = "write lease lost" // renewal failed, or fencing refused
	ReasonRefMoved       Reason = "ref moved"        // the compare-and-swap failed
	ReasonCacheBehind    Reason = "cache behind"     // the truth holds objects this cache lacks
	ReasonWrongRepo      Reason = "not the leased repo"
	ReasonObjectMissing  Reason = "object missing"   // rev-list could not walk the new objects
	ReasonTooManyDeletes Reason = "too many deletes" // past the cap without a bulk delete
	ReasonBadLine        Reason = "bad ref line"     // unparseable, or a symref value
	ReasonUpload         Reason = "upload failed"
	ReasonPackSwept      Reason = "upload swept" // the orphan sweep claimed the upload first
	ReasonStore          Reason = "ref store failed"
	ReasonRemoved        Reason = "removed content" // a history rewrite took it out
	// ReasonUnknown is a transaction whose answer from Postgres was lost
	// and whose outcome no read-back could settle in time: it may have
	// committed. Not retryable: a retry could repeat a write that
	// happened.
	ReasonUnknown Reason = "outcome unknown"
)

// Refusal is a refused transaction. It matches ErrRefused, ErrRetry for a
// moved ref, a swept upload or a transaction a read-back showed never
// committed, and unwraps to its cause (refstore.ErrRefMoved,
// refstore.ErrLeaseLost, ErrInconsistent, ...).
type Refusal struct {
	Reason Reason
	Err    error
	// retry marks a refusal that matches ErrRetry whatever its reason.
	retry bool
}

func (r *Refusal) Error() string {
	if r.Err == nil {
		return "commit step refused: " + string(r.Reason)
	}
	return fmt.Sprintf("commit step refused: %s: %v", r.Reason, r.Err)
}

func (r *Refusal) Is(target error) bool {
	return target == ErrRefused || (target == ErrRetry && (r.retry || r.Reason == ReasonRefMoved || r.Reason == ReasonPackSwept))
}
func (r *Refusal) Unwrap() error { return r.Err }

// HookRequest is one run of the reference-transaction hook.
type HookRequest struct {
	// Token is the lease token from the git process's environment
	// (gitcmd.LeaseTokenEnv).
	Token string
	// State is the hook's argument: prepared, committed or aborted.
	State string
	// GitDir is the absolute, symlink-free common git dir of the repo the
	// transaction is in (commonDir of the hook's $GIT_DIR). It must be the
	// leased cache's: a git command on another repo under the same context
	// never writes the leased repo's truth.
	GitDir string
	// Command is the id of the git process the transaction belongs to
	// (gitcmd.CommandIDEnv), for the per-process delete cap.
	Command string
	// Lines are git's stdin, "<old> <new> <ref>" per line.
	Lines string
	// ReceivePack is set when the transaction is receive-pack's own
	// (ReceivePackEnv in its environment): it writes a pending-push row.
	ReceivePack bool
	// Push is receive-pack's environment, the PushEnv variables it has,
	// which its pending-push row keeps.
	Push map[string]string
}

// ReceivePackEnv marks a receive-pack process, whose hook transactions
// write pending-push rows. Post-receive's own update-ref calls run in
// fresh gitcmd environments and so never carry it.
const ReceivePackEnv = "GITSTACK_RECEIVE_PACK"

// PushEnv names the variables of receive-pack's environment that its
// pending-push rows keep (refstore.PendingPush.Env): what post-receive
// reads besides the ref lines (who pushed, whether with an agent's token
// and which scoped token, the push's id, the repo's id and name), so
// whoever finishes that work later does it as the push's own post-receive
// would have. They are the hook socket's PusherULIDEnv, PusherAgentEnv,
// PusherTokenEnv, PushTokenEnv, RepoIDEnv and RepoNameEnv; a test there
// keeps the two lists in step.
var PushEnv = []string{"GITSTACK_PUSHER_ULID", "GITSTACK_PUSHER_AGENT", "GITSTACK_PUSHER_TOKEN", "GITSTACK_PUSH_TOKEN", "GITSTACK_REPO_ID", "GITSTACK_REPO_NAME"}

// pushEnv is env limited to PushEnv's variables; nil when it has none.
func pushEnv(env map[string]string) map[string]string {
	var out map[string]string
	for _, k := range PushEnv {
		if v := env[k]; v != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[k] = v
		}
	}
	return out
}

// CrashPoint names a place in the commit step where tests inject a crash.
type CrashPoint string

const (
	// CrashAfterUpload fires once the pack is in the bucket, before the
	// Postgres transaction.
	CrashAfterUpload CrashPoint = "after-upload"
	// CrashAfterCommit fires once the Postgres transaction committed,
	// before the hook answers git.
	CrashAfterCommit CrashPoint = "after-commit"
)

// CommitStep is the reference-transaction hook's handler: the commit step
// of the design's "Writes", as a library. storagecore.Install serves it
// on the hook socket (storagecore.ServeCommitStep).
type CommitStep struct {
	m         *Manager
	deleteCap int
	crash     func(CrashPoint) error
	removed   func(ctx context.Context, repoID string, objects []string) error
}

// CommitStepOption configures a CommitStep.
type CommitStepOption func(*CommitStep)

// WithCrashPoints calls fn at each crash point; a non-nil error stops the
// step there, as a server dying at that moment would.
func WithCrashPoints(fn func(CrashPoint) error) CommitStepOption {
	return func(cs *CommitStep) { cs.crash = fn }
}

// WithRemovedCheck has check judge the new objects of every write to a
// repo whose history was rewritten; its error refuses them. Pushes and
// fetches are checked before their objects enter the cache, so this is the
// last guard, for a way in that nobody thought of. repoID is the repo's
// id, not its store's.
func WithRemovedCheck(check func(ctx context.Context, repoID string, objects []string) error) CommitStepOption {
	return func(cs *CommitStep) { cs.removed = check }
}

// WithDeleteCap overrides DefaultDeleteCap.
func WithDeleteCap(n int) CommitStepOption {
	return func(cs *CommitStep) { cs.deleteCap = n }
}

// NewCommitStep returns the handler for m's caches.
func NewCommitStep(m *Manager, opts ...CommitStepOption) *CommitStep {
	cs := &CommitStep{m: m, deleteCap: DefaultDeleteCap, crash: func(CrashPoint) error { return nil }}
	for _, o := range opts {
		o(cs)
	}
	return cs
}

// Handle runs one hook call. For the prepared state a nil error lets git
// move the cache's refs and any error makes git abort; the committed and
// aborted states only update the cache's bookkeeping.
func (cs *CommitStep) Handle(ctx context.Context, req HookRequest) error {
	w, err := cs.m.WriteForHook(req.Token, req.GitDir)
	if req.State != StatePrepared {
		if err != nil {
			return nil
		}
	}
	switch req.State {
	case StatePrepared:
		if err == nil {
			// The step counts and traces in the operation that holds the
			// write, the push or land the hook speaks for.
			sctx, end := tracing.Start(w.origin.Into(ctx), "storage.commit_step")
			err = cs.prepared(sctx, w, req)
			end()
		}
		if err != nil && w != nil {
			w.recordRefusal(err)
		}
		return err
	case StateCommitted:
		tx, ok := w.takePrepared(req.Lines)
		if !ok {
			return nil
		}
		// A transaction git commits before another of the same command on
		// the same refs is checked with that one (handOver): the packed
		// side of a delete lands while the loose file is still there.
		if w.handOver(tx) {
			return nil
		}
		versions, updates := tx.all()
		if len(versions) == 0 {
			return nil
		}
		// git says the cache's refs moved; check they did. They do not
		// when housekeeping run with hooks on sent a loose ref's delete
		// while the ref stays packed (rule 7): the truth then lost a ref
		// the cache still has, and the cache must not pass for current.
		if !cs.landed(ctx, w, updates) {
			return abortAll(w.c, versions)
		}
		for _, v := range versions {
			if err := w.c.committed(v); err != nil {
				return err
			}
		}
		return nil
	case StateAborted:
		if tx, ok := w.takePrepared(req.Lines); ok {
			versions, _ := tx.all()
			return abortAll(w.c, versions)
		}
		return nil
	default:
		// A state a later git adds. Only prepared decides anything.
		return nil
	}
}

func refuse(r Reason, err error) error { return &Refusal{Reason: r, Err: err} }

// abortAll records that the cache's refs may not hold versions.
func abortAll(c *cache, versions []int64) error {
	var first error
	for _, v := range versions {
		if err := c.aborted(v); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// prepared is the commit step's steps 3 to 8 for one transaction.
func (cs *CommitStep) prepared(ctx context.Context, w *Write, req HookRequest) error {
	if err := w.Err(); err != nil {
		return refuse(ReasonLeaseLost, err)
	}
	lines, err := parseLines(req.Lines)
	if err != nil {
		return refuse(ReasonBadLine, err)
	}

	// Step 3: drop what is not stored. Nothing left is accepted as is.
	var updates []refstore.Update
	var deletes []string
	for _, l := range lines {
		if !Stored(l.name) {
			continue
		}
		if !refstore.ValidOID(l.new) {
			return refuse(ReasonBadLine, fmt.Errorf("ref %s: new value %q is not an object id", l.name, l.new))
		}
		u := refstore.Update{Name: l.name}
		if !isZero(l.new) {
			u.New = l.new
		} else {
			deletes = append(deletes, l.name)
		}
		updates = append(updates, u)
	}
	if len(updates) == 0 {
		w.notePrepared(req.Lines, preparedTx{command: req.Command})
		return nil
	}
	// Step 4: the delete cap, per git process.
	if n := w.wouldDelete(req.Command, deletes); n > cs.deleteCap && !w.opts.BulkDelete {
		return refuse(ReasonTooManyDeletes, fmt.Errorf("one git command would delete %d refs, cap %d", n, cs.deleteCap))
	}

	// $old is the cache's current value, not git's old column (all zeros
	// for a forced update).
	names := make([]string, len(updates))
	for i, u := range updates {
		names[i] = u.Name
	}
	have, bases, err := cacheRefs(ctx, w.c.dir, names, "refs/heads/", "refs/tags/")
	if err != nil {
		return refuse(ReasonStore, err)
	}
	for i := range updates {
		updates[i].Old = have[updates[i].Name]
	}

	// The upload and the transaction run to the end once started: the
	// operation's own cancellation never stops a commit step midway.
	ctx = context.WithoutCancel(ctx)

	// Steps 5 and 6: pack and upload the objects the bucket lacks.
	packs, err := cs.upload(ctx, w, updates, bases)
	if err != nil {
		return err
	}
	if err := cs.crash(CrashAfterUpload); err != nil {
		return refuse(ReasonStore, err)
	}

	// Step 7: the one Postgres transaction.
	creq := refstore.CommitRequest{Lease: w.lease, Updates: updates, Packs: packs}
	if req.ReceivePack {
		creq.Pending = &refstore.PendingPush{ID: ulid.Make().String(), Refs: gitUpdates(lines), Env: pushEnv(req.Push)}
	}
	res, err := cs.m.opts.Refs.Commit(ctx, creq)
	switch {
	case errors.Is(err, refstore.ErrLeaseLost):
		w.markLost(err)
		return refuse(ReasonLeaseLost, err)
	case errors.Is(err, refstore.ErrPackSwept):
		// A stalled commit step: the sweep took the upload for an orphan.
		// The truth is unchanged; a retry uploads under a fresh name.
		return refuse(ReasonPackSwept, err)
	case errors.Is(err, refstore.ErrRefMoved):
		// The cache disagrees with a row: its next sync rereads every ref.
		w.c.markStale()
		return refuse(ReasonRefMoved, err)
	case errors.Is(err, refstore.ErrRepoNotFound), errors.Is(err, refstore.ErrRepoDeleted):
		return refuse(ReasonStore, err)
	case errors.Is(err, refstore.ErrNotCommitted):
		// Failed before its COMMIT was sent (Postgres away at the start,
		// say): nothing committed, and a retry may land.
		return &Refusal{Reason: ReasonStore, retry: true, Err: err}
	case err != nil:
		// The COMMIT's answer is lost: it may have committed.
		if res, err = cs.resolve(ctx, w, creq, req.Lines, err); err != nil {
			return err
		}
	}
	if res.Changed {
		if err := w.c.markInflight(res.Version); err != nil {
			// The truth moved; the cache must not claim to be current.
			w.c.mu.Lock()
			w.c.stale = true
			w.c.mu.Unlock()
		}
		if creq.Pending != nil {
			w.addPending(creq.Pending.ID)
		}
		w.noteDeleted(req.Command, deletes)
		w.notePrepared(req.Lines, preparedTx{version: res.Version, updates: updates, command: req.Command, names: names})
	} else {
		w.notePrepared(req.Lines, preparedTx{command: req.Command, names: names})
	}
	if err := cs.crash(CrashAfterCommit); err != nil {
		return refuse(ReasonStore, err)
	}
	// Step 8: exit 0, and git moves the cache's refs.
	return nil
}

// resolve settles a Commit whose answer never arrived (cause): the
// connection dropped during the transaction, or during its COMMIT, so
// Postgres may or may not have committed it. Answering git with a refusal
// either way would tell the operation a write that happened did not (a
// land would then undo itself around a base that moved). So it reads the
// outcome back (refstore.Outcome) until Postgres answers, for at most
// the lease's TTL and whatever the operation's own cancellation:
// committed is the success Commit would have returned, and git goes on;
// not committed is a refusal the caller may retry; rows that show
// neither are ErrInconsistent. A read-back, not a second Commit: after
// an outage the lease may be gone, and a second Commit would be refused
// as lease-lost though the first one landed. With no answer in time the
// refusal is ReasonUnknown, the cache is marked stale, and the ref lines
// are logged for an operator.
func (cs *CommitStep) resolve(ctx context.Context, w *Write, creq refstore.CommitRequest, lines string, cause error) (refstore.CommitResult, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cs.m.opts.LeaseTTL)
	defer cancel()
	wait := 25 * time.Millisecond
	for {
		committed, version, err := cs.m.opts.Refs.Outcome(ctx, creq)
		switch {
		case err == nil && committed:
			cs.m.opts.Logger.Warn("repocache: a commit whose answer was lost had committed",
				"repo", creq.Lease.RepoID, "version", version, "cause", cause)
			return refstore.CommitResult{Version: version, Changed: true}, nil
		case err == nil:
			return refstore.CommitResult{}, &Refusal{Reason: ReasonStore, retry: true,
				Err: fmt.Errorf("the transaction did not commit: %w", cause)}
		case errors.Is(err, refstore.ErrOutcomeMixed):
			w.c.markStale()
			return refstore.CommitResult{}, refuse(ReasonStore, fmt.Errorf("%w: after a lost answer (%v): %w", ErrInconsistent, cause, err))
		}
		select {
		case <-ctx.Done():
			w.c.markStale()
			cs.m.opts.Logger.Error("repocache: a commit's outcome is unknown: it may have committed",
				"repo", creq.Lease.RepoID, "lines", lines, "cause", cause, "read_back", err)
			return refstore.CommitResult{}, refuse(ReasonUnknown, fmt.Errorf("%v; reading the outcome back: %w", cause, err))
		case <-time.After(wait):
		}
		wait = min(2*wait, time.Second)
	}
}

// upload packs the objects reachable from the updates' new targets and
// not from bases or the updates' old values (commit step, step 5), and
// uploads the pack and its index, side by side, under a fresh name (step
// 6). It returns nothing to record when there are no such objects.
//
// The exclusions are some of the cache's stored refs: its branches and
// tags (bases), and the refs this transaction moves, at their values in
// the cache. Every stored ref in the cache was in the truth under this
// lease (the write synced it, and the commit step committed every move
// since), and the bucket never loses an object, so what they reach is in
// the bucket. Excluding fewer refs only uploads more, so a stale or dirty
// cache is safe, and so is leaving out the review pins: about 10,000 refs
// in a big repo, each one a commit and a tree rev-list reads (50 ms a
// commit step), while a push builds on its branch's old tip or on a
// branch. Never `--not --all`: that also holds refs the commit step never
// uploads (worktree HEADs, refs/worktree/), and objects only they reach
// would be left out of the bucket.
func (cs *CommitStep) upload(ctx context.Context, w *Write, updates []refstore.Update, bases []string) ([]refstore.Pack, error) {
	var in bytes.Buffer
	for _, u := range updates {
		if u.New != "" {
			in.WriteString(u.New + "\n")
		}
	}
	if in.Len() == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	for _, oid := range bases {
		if !seen[oid] {
			seen[oid] = true
			in.WriteString("^" + oid + "\n")
		}
	}
	for _, u := range updates {
		if u.Old != "" && !seen[u.Old] {
			seen[u.Old] = true
			in.WriteString("^" + u.Old + "\n")
		}
	}
	// rev-list fails on any object it cannot read, which doubles as the
	// connectivity check. --stdin takes ^<oid> exclusions; git 2.39 has no
	// --not in stdin mode.
	objects, err := git(ctx, w.c.dir, &in, "rev-list", "--objects", "--stdin")
	if err != nil {
		return nil, cs.whyMissing(ctx, w, err)
	}
	if objects == "" {
		return nil, nil
	}
	if err := cs.checkRemoved(ctx, w, objects); err != nil {
		return nil, err
	}
	count := strings.Count(objects, "\n") + 1

	tmp, err := os.MkdirTemp(filepath.Join(w.c.dir, "objects", "pack"), "tmp_upload_")
	if err != nil {
		return nil, refuse(ReasonUpload, err)
	}
	defer os.RemoveAll(tmp)
	sum, err := git(ctx, w.c.dir, bytes.NewBufferString(objects+"\n"), "pack-objects", "-q", filepath.Join(tmp, "pack"))
	if err != nil {
		return nil, refuse(ReasonUpload, err)
	}
	file := NewPackFile(sum)
	base := filepath.Join(tmp, "pack-"+sum)
	// The upload's record comes first: without it the orphan sweep would
	// never delete the files if the commit never comes.
	if err := cs.m.opts.Refs.BeginUpload(ctx, w.lease.RepoID, file); err != nil {
		return nil, refuse(ReasonUpload, err)
	}
	// The pack and its index go up side by side: one bucket latency, not
	// two. Neither is read before the commit records them, so the order
	// does not matter, and a failure of either leaves files the upload's
	// record names. Both run to the end, so what a failure left is the
	// same whichever failed first.
	var size int64
	var g errgroup.Group
	g.Go(func() (err error) {
		size, err = putFile(ctx, cs.m.opts.Objects, PackKey(w.lease.RepoID, file, ".pack"), base+".pack")
		return err
	})
	g.Go(func() error {
		_, err := putFile(ctx, cs.m.opts.Objects, PackKey(w.lease.RepoID, file, ".idx"), base+".idx")
		return err
	})
	if err := g.Wait(); err != nil {
		return nil, refuse(ReasonUpload, err)
	}
	return []refstore.Pack{{File: file, Bytes: size, Objects: count}}, nil
}

// checkRemoved runs the removed check over rev-list's lines. The objects
// are in the cache by now, so a refusal gives the cache up.
func (cs *CommitStep) checkRemoved(ctx context.Context, w *Write, objects string) error {
	if w.opts.RepoID == "" || cs.removed == nil {
		return nil
	}
	var ids []string
	for l := range strings.Lines(objects) {
		id, _, _ := strings.Cut(strings.TrimSpace(l), " ")
		ids = append(ids, id)
	}
	err := cs.removed(ctx, w.opts.RepoID, ids)
	if err == nil {
		return nil
	}
	w.c.mu.Lock()
	w.c.tainted = true
	w.c.mu.Unlock()
	return refuse(ReasonRemoved, err)
}

// whyMissing tells apart the ways rev-list finds an object missing. A
// stored target the cache lacks means the truth moved past this cache:
// with the lease lost, another server wrote; with it live, which should
// be impossible since the cache synced when the lease was taken, the
// truth and the cache disagree (ErrInconsistent, not retryable).
// Otherwise a new target reaches an object the cache does not have. It
// reads the stored targets from Postgres, which only a failed upload
// needs.
func (cs *CommitStep) whyMissing(ctx context.Context, w *Write, revErr error) error {
	stored, err := cs.m.opts.Refs.StoredTargets(ctx, w.lease.RepoID)
	if err != nil {
		return refuse(ReasonStore, err)
	}
	var in bytes.Buffer
	for _, t := range stored {
		in.WriteString(t + "\n")
	}
	out, err := git(ctx, w.c.dir, &in, "cat-file", "--batch-check=%(objectname)")
	if err != nil || !strings.Contains(out, " missing") {
		return refuse(ReasonObjectMissing, revErr)
	}
	w.c.markStale()
	if live, err := cs.m.opts.Refs.LeaseLive(ctx, w.lease); err == nil && !live {
		lost := fmt.Errorf("%w: another writer stored objects this cache lacks", refstore.ErrLeaseLost)
		w.markLost(lost)
		return refuse(ReasonLeaseLost, lost)
	}
	return refuse(ReasonCacheBehind, fmt.Errorf("%w: the truth holds objects this cache lacks (%v)", ErrInconsistent, revErr))
}

// landed reports whether the cache's refs now hold the updates' new
// values. A delete whose ref is still in the cache at its old value is a
// delete the truth took and git did not: the ref is gone from Postgres
// and only this cache still has it. That is logged at error level with
// the value, so it can be restored by hand, and recorded as an anomaly
// for the integrity check. The truth is never patched from the cache,
// since that could undo a delete that was meant.
func (cs *CommitStep) landed(ctx context.Context, w *Write, updates []refstore.Update) bool {
	names := make([]string, len(updates))
	for i, u := range updates {
		names[i] = u.Name
	}
	have, _, err := cacheRefs(ctx, w.c.dir, names)
	if err != nil {
		return false
	}
	ok := true
	for _, u := range updates {
		got := have[u.Name]
		if got == u.New {
			continue
		}
		ok = false
		if u.New == "" && u.Old != "" && got == u.Old {
			cs.m.opts.Logger.Error("repocache: a delete committed to the truth while git kept the ref in the cache",
				"repo", w.lease.RepoID, "ref", u.Name, "old", u.Old)
			if err := cs.m.opts.Refs.RecordAnomaly(context.WithoutCancel(ctx), refstore.Anomaly{
				RepoID: w.lease.RepoID, Name: u.Name, Old: u.Old, Kind: refstore.AnomalyDeleteNotApplied,
				Detail: "the commit step committed a delete; after git's committed callback the cache still held the ref at its old value",
			}); err != nil {
				cs.m.opts.Logger.Error("repocache: record anomaly", "repo", w.lease.RepoID, "ref", u.Name, "err", err)
			}
		}
	}
	return ok
}

// sameDir reports whether a hook's git dir is the cache dir. The cache
// dir is already symlink-free; the hook's is resolved again here in case
// a client did not.
func sameDir(hookDir, cacheDir string) bool {
	if hookDir == "" {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(hookDir); err == nil {
		hookDir = resolved
	}
	return filepath.Clean(hookDir) == filepath.Clean(cacheDir)
}

// cacheRefs reads names' current values in the cache, and the values of
// every ref under prefixes, in one for-each-ref; a missing name is absent
// from the map. for-each-ref patterns match prefixes too, so only exact
// names go in the map. names must not be empty: no patterns list every
// ref.
func cacheRefs(ctx context.Context, dir string, names []string, prefixes ...string) (have map[string]string, under []string, err error) {
	want := make(map[string]bool, len(names))
	for _, n := range names {
		want[n] = true
	}
	args := append([]string{"for-each-ref", "--format=%(objectname) %(refname)"}, prefixes...)
	out, err := git(ctx, dir, nil, append(args, names...)...)
	if err != nil {
		return nil, nil, err
	}
	have = map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		oid, name, ok := strings.Cut(l, " ")
		if !ok {
			continue
		}
		if want[name] {
			have[name] = oid
		}
		for _, p := range prefixes {
			if strings.HasPrefix(name, p) {
				under = append(under, oid)
				break
			}
		}
	}
	return have, under, nil
}

type line struct{ old, new, name string }

func parseLines(s string) ([]line, error) {
	var out []line
	for _, l := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		if l == "" {
			continue
		}
		f := strings.SplitN(l, " ", 3)
		if len(f) != 3 || f[2] == "" {
			return nil, fmt.Errorf("bad hook line %q", l)
		}
		out = append(out, line{old: f[0], new: f[1], name: f[2]})
	}
	return out, nil
}

// gitUpdates is the stored lines as git sent them, for a pending-push
// row.
func gitUpdates(lines []line) []refstore.Update {
	var out []refstore.Update
	for _, l := range lines {
		if !Stored(l.name) {
			continue
		}
		u := refstore.Update{Name: l.name}
		if !isZero(l.old) {
			u.Old = l.old
		}
		if !isZero(l.new) {
			u.New = l.new
		}
		out = append(out, u)
	}
	return out
}

func isZero(oid string) bool { return strings.Trim(oid, "0") == "" }
