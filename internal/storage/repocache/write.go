package repocache

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// WriteOptions configures one write operation.
type WriteOptions struct {
	// BulkDelete lets the operation delete more refs than the commit
	// step's cap (the invalid-review prune declares it, through
	// repolock.WithBulkDelete).
	BulkDelete bool
	// LeaseWait, when positive, bounds how long the write waits for the
	// repo's lease (this server's line for it, then Postgres). Once the
	// lease is held the write runs under the caller's context: the sync
	// and anything after it are not cut short by the bound.
	LeaseWait time.Duration
	// RepoID is set when a history rewrite moved the repo to this store:
	// the repo's own id, which the commit step checks new objects by
	// (WithRemovedCheck).
	RepoID string
}

// Write is one operation writing a repo under its lease. The commit step
// finds it by its token, which every git command started under Context
// carries. End it when done.
type Write struct {
	*hold
	m     *Manager
	c     *cache
	token string
	opts  WriteOptions
	// leave gives up the write's place in this server's line for the
	// repo's lease (queue.go).
	leave func()
	// origin is the operation that began the write: the commit step,
	// which git's hook asks for on a connection of its own, counts and
	// traces under it. endSpan ends the write's span, storage.write.
	origin  tracing.Origin
	endSpan func()

	mu       sync.Mutex
	refusal  error
	prepared map[string][]preparedTx
	// deleted is every ref each of the operation's git commands has
	// deleted, by command id, for the commit step's per-process delete cap.
	deleted map[string]map[string]bool
	pending []string
	ended   bool
}

// preparedTx is a prepared transaction the commit step answered, waiting
// for git's committed or aborted callback.
type preparedTx struct {
	// version is what the transaction committed in Postgres; 0 when it
	// changed nothing.
	version int64
	updates []refstore.Update
	// command is the git process the transaction belongs to, and names
	// the stored refs its lines touch, changed or not (handOver).
	command string
	names   []string
	// carried are earlier transactions of the same git process on the
	// same refs that committed first and left their check to this one.
	carried []preparedTx
}

// all is tx's versions, lowest first, and the updates to check once it
// commits: its own and those it carries.
func (tx preparedTx) all() ([]int64, []refstore.Update) {
	var versions []int64
	var updates []refstore.Update
	for _, t := range append(slices.Clone(tx.carried), tx) {
		if t.version > 0 {
			versions = append(versions, t.version)
			updates = append(updates, t.updates...)
		}
	}
	slices.Sort(versions)
	return versions, updates
}

var _ gitcmd.Lease = (*Write)(nil)

// BeginWrite takes repo's write lease, waiting while another operation
// (on this server or another) holds it, then syncs the cache and returns
// the operation. A write waits behind this server's own writes on the
// repo in process (queue.go), and only the write at the head polls
// Postgres for the lease. The lease is renewed in the background from the
// moment it is held until End, so a cold fill longer than the TTL keeps
// it; a failed renewal marks it lost (Err), and the commit step refuses
// from then on.
//
// With Options.Replay set, a write that finds pushes whose post-receive
// never ran finishes them first (replay.go).
func (m *Manager) BeginWrite(ctx context.Context, repoID string, opts WriteOptions) (*Write, error) {
	w, pending, err := m.beginWrite(ctx, repoID, opts)
	if err != nil || !pending || m.opts.Replay == nil {
		return w, err
	}
	return m.replayThenBegin(ctx, w, opts)
}

// beginWrite is BeginWrite without the replay. pending reports whether
// the repo had pending-push rows when the write synced.
func (m *Manager) beginWrite(ctx context.Context, repoID string, opts WriteOptions) (_ *Write, pending bool, _ error) {
	if m.opts.HooksDir == "" {
		return nil, false, errors.New("repocache: a write needs Options.HooksDir")
	}
	c, err := m.cacheFor(repoID)
	if err != nil {
		return nil, false, err
	}
	// storage.write spans the write from its wait for the lease to its
	// release: how long it holds the repo's writers up, with the wait
	// (storage.lease) inside it.
	ctx, endSpan := tracing.Start(ctx, "storage.write", attribute.String("repo", repoID))
	ok := false
	defer func() {
		if !ok {
			endSpan()
		}
	}()
	lctx, endLease := tracing.Start(ctx, "storage.lease")
	defer endLease()
	if opts.LeaseWait > 0 {
		var cancel context.CancelFunc
		lctx, cancel = context.WithTimeout(lctx, opts.LeaseWait)
		defer cancel()
	}
	q, leave, err := m.joinQueue(lctx, repoID)
	if err != nil {
		c.release()
		return nil, false, err
	}
	h, err := m.takeLease(lctx, repoID)
	if err != nil {
		leave()
		c.release()
		m.dropIfGone(repoID, err)
		return nil, false, err
	}
	q.setHead(h)
	endLease()
	w := &Write{
		hold: h, m: m, c: c, token: newToken(), opts: opts, leave: leave,
		origin: tracing.OriginOf(ctx), endSpan: endSpan,
		prepared: map[string][]preparedTx{},
		deleted:  map[string]map[string]bool{},
	}
	res, err := m.sync(ctx, c, w)
	if err != nil {
		h.release(ctx)
		leave()
		c.release()
		return nil, false, err
	}
	m.mu.Lock()
	m.writes[w.token] = w
	m.mu.Unlock()
	ok = true
	return w, res.PendingPushes, nil
}

// Token implements gitcmd.Lease.
func (w *Write) Token() string { return w.token }

// HooksDir implements gitcmd.Lease: the server's hooks folder, so every
// git command under Context reaches the commit step.
func (w *Write) HooksDir() string { return w.m.opts.HooksDir }

// Dir is the cache's bare repo.
func (w *Write) Dir() string { return w.c.dir }

// Context returns ctx carrying the operation's lease, so every git
// command gitcmd starts under it runs the server's hooks and hands the
// token to the commit step.
func (w *Write) Context(ctx context.Context) context.Context {
	if w.opts.RepoID != "" {
		ctx = repolock.WithMovedRepo(ctx, w.opts.RepoID)
	}
	return gitcmd.WithLease(ctx, w)
}

// Resync brings the cache back to the truth under the operation's own
// lease. Call it only between the operation's git commands: a sync moves
// refs, and a git command in flight holds their locks. It clears the
// cache's dirty marks, and forgets prepared transactions no callback will
// ever finish.
func (w *Write) Resync(ctx context.Context) (SyncResult, error) {
	if err := w.Err(); err != nil {
		return SyncResult{}, err
	}
	w.c.syncMu.Lock()
	defer w.c.syncMu.Unlock()
	res, err := w.m.syncLocked(ctx, w.c, nil)
	if err != nil {
		return SyncResult{}, err
	}
	w.mu.Lock()
	w.prepared = map[string][]preparedTx{}
	w.mu.Unlock()
	return res, nil
}

// Explain turns a git command's failure into the commit step's reason
// for it, and makes a retry meaningful. After a refusal that matches
// ErrRetry (a ref moved), or whenever the cache is dirty, it resyncs the
// cache under the lease first: the cache never syncs on its own while
// the operation holds it, so a retry against a stale cache would fail the
// same way forever. A refusal that does not match ErrRetry (lease lost,
// ErrInconsistent, too many deletes, ...) must not be retried. With no
// refusal recorded it returns gitErr.
func (w *Write) Explain(ctx context.Context, gitErr error) error {
	if gitErr == nil {
		return nil
	}
	cause := w.Refusal()
	if cause == nil {
		cause = gitErr
	}
	if errors.Is(cause, ErrRetry) || w.c.isDirty() {
		if _, err := w.Resync(ctx); err != nil {
			// A resync that fails (a missing or damaged pack) would fail
			// the same way on every retry: report the cache and the truth
			// out of step, and keep the original refusal as text only, so
			// the result never matches ErrRetry.
			return fmt.Errorf("%w: resync after %q failed: %w", ErrInconsistent, cause.Error(), err)
		}
	}
	return cause
}

// Refusal returns, and forgets, the last reason the commit step refused
// one of this operation's ref transactions: an error that matches
// ErrRefused, and refstore.ErrRefMoved or refstore.ErrLeaseLost when one
// of those was the cause. git itself only says "ref updates aborted by
// hook"; this is what a caller turns that into.
func (w *Write) Refusal() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	err := w.refusal
	w.refusal = nil
	return err
}

// MovedRefs compares the old values a client sent for its refs (olds,
// name to value, "" for a ref it expects absent) with the truth's ref
// rows, read now under the operation's lease, and returns the refs whose
// row holds another value, name to the truth's value ("" absent). It is
// pre-receive's compare-and-swap ("A push", step 3), so a stale push is
// refused with a message rather than by the commit step killing
// receive-pack. A ref found moved says the client is behind, not the
// cache, which the write synced under its own lease, so it leaves the
// cache's state alone. No row, and a deleted ref's row (a tombstone),
// both read as absent.
func (w *Write) MovedRefs(ctx context.Context, olds map[string]string) (map[string]string, error) {
	if err := w.Err(); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(olds))
	for name := range olds {
		names = append(names, name)
	}
	have, err := w.m.opts.Refs.RefTargets(ctx, w.c.repoID, names)
	if err != nil {
		return nil, err
	}
	moved := map[string]string{}
	for name, old := range olds {
		if have[name] != old {
			moved[name] = have[name]
		}
	}
	return moved, nil
}

// PendingPushes lists the pending-push rows this operation's receive-pack
// transactions wrote.
func (w *Write) PendingPushes() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.pending...)
}

// FinishPushes deletes this operation's pending-push rows: post-receive's
// work for them is done.
func (w *Write) FinishPushes(ctx context.Context) error {
	ids := w.PendingPushes()
	if len(ids) == 0 {
		return nil
	}
	if err := w.m.opts.Refs.DeletePendingPushes(ctx, w.lease, ids); err != nil {
		return err
	}
	w.mu.Lock()
	w.pending = nil
	w.mu.Unlock()
	return nil
}

// End stops the renewals, releases the lease, and ends the operation's
// use of the cache. A lease already lost is not an error here: the commit
// step refused whatever came after the loss.
func (w *Write) End(ctx context.Context) error {
	_, err := w.end(ctx)
	return err
}

// end is End, also saying whether the release found the lease no longer
// this write's (taken over, or gone with a purged repo's row): lost,
// which End does not report.
func (w *Write) end(ctx context.Context) (lost, err error) {
	w.mu.Lock()
	if w.ended {
		w.mu.Unlock()
		return nil, nil
	}
	w.ended = true
	w.mu.Unlock()
	w.stopRenewing()

	w.m.mu.Lock()
	delete(w.m.writes, w.token)
	w.m.mu.Unlock()
	w.c.mu.Lock()
	if w.c.writer == w {
		w.c.writer = nil
	}
	w.c.mu.Unlock()
	w.c.release()
	rctx, endRelease := tracing.Start(w.origin.Into(ctx), "storage.release")
	err = w.releaseLease(rctx)
	endRelease()
	if errors.Is(err, refstore.ErrLeaseLost) {
		lost, err = err, nil
	}
	// The lease is free before the next write in line asks for it.
	w.leave()
	w.endSpan()
	w.m.dropTainted(w.c)
	return lost, err
}

// writeFor finds the live operation a hook's token names.
func (m *Manager) writeFor(token string) *Write {
	if token == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.writes[token]
}

// WriteForHook finds the operation a hook speaks for: the live Write whose
// token the hook carried, provided the hook ran in that Write's cache
// (gitDir is the common git dir of the hook's $GIT_DIR). Every stub in the lease's hooks
// folder resolves its operation this way: reference-transaction here, and
// pre-receive and post-receive when receive-pack runs them. git hands
// core.hooksPath and the token to its child processes, so a child working
// on another repo (a local-path push or fetch) runs these same stubs; the
// check refuses it. The error is a *Refusal (no lease, or not the leased
// repo); with the wrong repo the Write is returned too, so the refusal can
// be recorded on it.
func (m *Manager) WriteForHook(token, gitDir string) (*Write, error) {
	w := m.writeFor(token)
	if w == nil {
		return nil, refuse(ReasonNoLease, nil) // rule 6: no lease token, no write
	}
	if !sameDir(gitDir, w.c.dir) {
		return w, refuse(ReasonWrongRepo, fmt.Errorf("the hook ran in %q, the lease is on %s", gitDir, w.c.dir))
	}
	return w, nil
}

func newToken() string {
	var b [16]byte
	if _, err := crand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// notePrepared records what a prepared transaction committed, for its
// committed or aborted callback.
func (w *Write) notePrepared(key string, tx preparedTx) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.prepared[key] = append(w.prepared[key], tx)
}

// handOver gives tx's check of the cache to a transaction of the same git
// process that is prepared, still waiting for its callback, and names one
// of tx's refs, and reports whether it did. git 2.39 deletes a ref that is
// both packed and loose in two transactions, both prepared before either
// commits; the packed side commits first, while the loose file still holds
// the old value, so the ref can be checked only once the last of them has
// committed (internal/gitbehavior pins this).
func (w *Write) handOver(tx preparedTx) bool {
	if tx.version == 0 && len(tx.carried) == 0 {
		return false
	}
	names := slices.Clone(tx.names)
	for _, c := range tx.carried {
		names = append(names, c.names...)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for key, txs := range w.prepared {
		for i := range txs {
			if txs[i].command != tx.command || !slices.ContainsFunc(txs[i].names, func(n string) bool { return slices.Contains(names, n) }) {
				continue
			}
			own := tx
			own.carried = nil
			txs[i].carried = append(append(txs[i].carried, tx.carried...), own)
			w.prepared[key] = txs
			return true
		}
	}
	return false
}

func (w *Write) takePrepared(key string) (preparedTx, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	txs := w.prepared[key]
	if len(txs) == 0 {
		return preparedTx{}, false
	}
	tx := txs[0]
	if len(txs) == 1 {
		delete(w.prepared, key)
	} else {
		w.prepared[key] = txs[1:]
	}
	return tx, true
}

// wouldDelete reports how many distinct refs git command cmd will have
// deleted once names are.
func (w *Write) wouldDelete(cmd string, names []string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	done := w.deleted[cmd]
	n := len(done)
	for _, name := range names {
		if !done[name] {
			n++
		}
	}
	return n
}

func (w *Write) noteDeleted(cmd string, names []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.deleted[cmd] == nil {
		w.deleted[cmd] = map[string]bool{}
	}
	for _, name := range names {
		w.deleted[cmd][name] = true
	}
}

func (w *Write) recordRefusal(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.refusal = err
}

func (w *Write) addPending(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pending = append(w.pending, id)
}

// The cache's version during a write ("How the cache's version moves
// during a write"). A transaction the commit step committed to Postgres
// marks the cache dirty until git confirms it moved the cache's refs; the
// cache's version then advances only if the new version is exactly one
// more. A gap, an abort after the Postgres commit, or a confirmation that
// never comes leaves the cache dirty, and its next sync rereads every ref.

// markInflight records that version v is committed in Postgres but not
// yet in the cache's refs, persisting the dirty mark first.
func (c *cache) markInflight(v int64) error {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	c.mu.Lock()
	c.inflight[v] = true
	c.mu.Unlock()
	return c.persistDirtLocked()
}

// committed is git's confirmation that the cache's refs moved to v.
func (c *cache) committed(v int64) error {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	st, err := c.readState()
	if err != nil {
		return err
	}
	c.mu.Lock()
	delete(c.inflight, v)
	if st == nil || c.stale || v != st.Version+1 {
		c.stale = true
		c.mu.Unlock()
		return c.persistDirtLocked()
	}
	dirty := len(c.inflight) > 0
	c.mu.Unlock()
	return c.writeState(diskState{Version: v, Dirty: dirty, Packs: st.Packs})
}

// aborted is git abandoning a transaction after Postgres committed it:
// the truth moved and the cache did not.
func (c *cache) aborted(v int64) error {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	c.mu.Lock()
	delete(c.inflight, v)
	c.stale = true
	c.mu.Unlock()
	return c.persistDirtLocked()
}

// markStale records that the cache's refs may differ from the truth at
// its recorded version, so its next sync rereads every ref.
func (c *cache) markStale() error {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	c.mu.Lock()
	c.stale = true
	c.mu.Unlock()
	return c.persistDirtLocked()
}

// persistDirtLocked writes the in-memory dirty mark to disk, so a server
// that dies mid-write leaves a cache its successor rereads. The caller
// holds c.stateMu.
func (c *cache) persistDirtLocked() error {
	st, err := c.readState()
	if err != nil {
		return err
	}
	if st == nil {
		st = &diskState{}
	}
	c.mu.Lock()
	dirty := c.stale || len(c.inflight) > 0
	c.mu.Unlock()
	if st.Dirty == dirty {
		return nil
	}
	st.Dirty = dirty
	return c.writeState(*st)
}
