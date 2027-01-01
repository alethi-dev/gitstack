// Package repolock is the per-repo write lock: one operation at a time
// writes a repo, so the push path, lands, restacks and every other
// writer serialize against each other. The dangerous race is push-vs-land.
//
// An operation takes the lock with Acquire and gets a Write back. It runs
// git in w.Dir() under w.Context(ctx), and ends with w.End(ctx), whose
// error it handles: a backend can fail to take the lock, and can lose it
// while the operation runs.
//
// The backend is the storage core's lease-backed one
// (docs/design/2026-10-17-cloud-storage.md, Leases), which the core
// installs at start (Use; storagecore.Install): a write runs in the repo's
// cache under the repo's lease. Until one is installed every call fails
// with ErrNoBackend. Tests install a test core's (repocachetest) or a lock
// per folder (repolocktest.Folders).
//
// Reads go through the backend too (OpenRead): a read's folder is the
// repo's cache, synced to the truth (Reads, as built).
package repolock

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// Repo names the repo a write is for.
type Repo struct {
	// ID is the repo's stable id, which a lease is keyed by.
	ID string
	// Bare is the repo's folder under the repo root. The lease-backed
	// backend does not use it, but every call names it: a test's backend
	// finds the test's storage core by it (repocachetest.Route), and the
	// tests' lock per folder keys on it (repolocktest.Folders).
	Bare string
}

// key names the repo in the lock-order check's report.
func (r Repo) key() string {
	if r.Bare != "" {
		return r.Bare
	}
	return r.ID
}

// Write is one operation's hold on a repo's write lock.
type Write interface {
	// Dir is the bare repo the operation runs git in.
	Dir() string
	// Context returns ctx carrying what every git command of the
	// operation needs (a lease's token, for the commit step). Run every
	// git command under it.
	Context(ctx context.Context) context.Context
	// End releases the lock. Its error says the write did not hold the
	// lock to the end (ErrLost), and the operation must report it. Ending
	// twice is a no-op.
	End(ctx context.Context) error
}

// Locker hands out writes: a lock backend.
type Locker interface {
	// Acquire waits for repo's lock, or for ctx to end. A deleted or
	// purged repo is ErrRepoGone.
	Acquire(ctx context.Context, repo Repo) (Write, error)
}

// HookLocker is a backend whose writes the hooks of their own git
// commands rejoin: under a lease, receive-pack runs inside the push's
// write, and its pre- and post-receive hooks must use that write, not
// acquire again (they would wait on the push itself).
type HookLocker interface {
	Locker
	// ForHook finds the live write whose token a hook carried
	// (gitcmd.LeaseTokenEnv), provided the hook runs in that write's
	// folder, gitDir. The Write belongs to the operation that took it:
	// its End releases nothing, and reports ErrLost when the operation's
	// lease is lost. No such write, or another folder, is ErrNoWrite.
	ForHook(token, gitDir string) (Write, error)
}

// Remover is a backend that keeps repos itself (the lease-backed one,
// whose repos are rows in Postgres and packs in the bucket). Deleting a
// repo is the backend's business: it marks the repo deleted where it keeps
// it.
type Remover interface {
	Locker
	// Remove marks repo deleted: every later Acquire of it is ErrRepoGone,
	// and a write in flight commits nothing more. A repo already deleted,
	// or purged, is not an error, so a delete that failed after it (the
	// repo's review data, say) can be run again. A repo the backend never
	// kept is ErrNotKept.
	Remove(ctx context.Context, repo Repo) error
}

// Maker is a Remover that also makes the repos it keeps: under the
// lease-backed backend a new repo is a row in Postgres, with its refs and
// packs in the truth.
type Maker interface {
	Remover
	// Create adds repo with defaultBranch as its default branch and no
	// refs: its initial refs then go through writes like any other change.
	// A repo it keeps already, or once kept (purged), is ErrRepoExists.
	Create(ctx context.Context, repo Repo, defaultBranch string) error
	// Import adds repo holding the refs, and the objects they reach, of
	// the bare repo at dir, with defaultBranch as its default branch (""
	// takes dir's HEAD). A repo it keeps already is ErrRepoExists. An
	// import that fails partway leaves no live repo behind.
	Import(ctx context.Context, repo Repo, dir, defaultBranch string) error
}

// Reader is a backend that serves reads from repos it keeps itself (the
// lease-backed one: a read runs in the repo's cache, synced to the truth
// in Postgres and the bucket).
type Reader interface {
	Locker
	// OpenRead returns a view of repo for one read. The freshness rule: a
	// read sees every write the truth committed before the read began,
	// except that on the server holding the repo's write, a read may lag
	// that write's own in-flight commit. The reads of one request (a
	// context with a request memo) begin when the request did, for its
	// first 5 seconds, so they share one check of the truth. A deleted or
	// purged repo, or one the backend never kept, is ErrRepoGone.
	OpenRead(ctx context.Context, repo Repo) (View, error)
}

// Primer is a Reader whose reads each check the truth before they serve
// a repo (the lease-backed one: one read of the repo's state in
// Postgres), and that can check many repos at once for the reads a
// request is about to make.
type Primer interface {
	Reader
	// Prime checks repos in one read of the truth, for the request's
	// reads of them that follow (OpenRead), which then take that check
	// in place of their own, under the same freshness rule. It is only
	// a saving: it changes nothing a read sees, and when it fails the
	// reads check for themselves. Outside a request (a context with a
	// request memo) it does nothing.
	Prime(ctx context.Context, repos []Repo) error
}

// Prime is the backend's Primer.Prime: a read over many repos (the
// dashboard's) calls it with them before it opens their views. Under a
// backend that is no Primer it does nothing.
func Prime(ctx context.Context, repos []Repo) error {
	if p, ok := (*backend.Load()).(Primer); ok {
		return p.Prime(ctx, repos)
	}
	return nil
}

// leaseWaitKey carries WithLeaseWait's bound.
type leaseWaitKey struct{}

// WithLeaseWait returns ctx asking Acquire to wait at most d for the
// repo's write (the lease-backed backend's queue and lease) before it
// fails. Once the write is held, the operation runs under ctx itself: the
// bound never cuts short the write's sync or its work. A backend with no
// queue ignores it.
func WithLeaseWait(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, leaseWaitKey{}, d)
}

// LeaseWait is the bound WithLeaseWait put on ctx; zero is none.
func LeaseWait(ctx context.Context) time.Duration {
	d, _ := ctx.Value(leaseWaitKey{}).(time.Duration)
	return d
}

// bulkDeleteKey carries WithBulkDelete's declaration.
type bulkDeleteKey struct{}

// WithBulkDelete returns ctx declaring that the write Acquire takes may
// delete more refs in one git command than the commit step's cap
// (repocache.DefaultDeleteCap). Only an admin repair that deletes refs in
// bulk on purpose declares it; the cap guards every other write against
// git housekeeping erasing refs.
func WithBulkDelete(ctx context.Context) context.Context {
	return context.WithValue(ctx, bulkDeleteKey{}, true)
}

// BulkDelete reports whether ctx carries WithBulkDelete's declaration.
func BulkDelete(ctx context.Context) bool {
	b, _ := ctx.Value(bulkDeleteKey{}).(bool)
	return b
}

// movedRepoKey carries WithMovedRepo's id.
type movedRepoKey struct{}

// WithMovedRepo returns ctx naming the repo whose write it carries, one a
// history rewrite moved to another store. The backend puts it on a write's
// context.
func WithMovedRepo(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, movedRepoKey{}, id)
}

// MovedRepo is the id WithMovedRepo put on ctx, "" when ctx carries no
// write or one of a repo whose history was never rewritten.
func MovedRepo(ctx context.Context) string {
	id, _ := ctx.Value(movedRepoKey{}).(string)
	return id
}

// Keeper is a backend that answers what it knows of the repos it keeps
// from its truth alone, with no cache (the lease-backed one: Postgres).
type Keeper interface {
	Locker
	// Exists is nil when repo is kept and live, and ErrRepoGone when it
	// is deleted, purged or was never kept.
	Exists(ctx context.Context, repo Repo) error
	// Bytes is repo's stored size, the bytes of the packs the truth keeps
	// for it, live ones only; ErrRepoGone as Exists.
	Bytes(ctx context.Context, repo Repo) (int64, error)
	// WorkDir makes a new, empty folder on the backend's own disk for an
	// operation's big temporary files (an import's clone). The caller
	// removes it; what a dead process left is removed
	// when the backend starts.
	WorkDir(kind string) (string, error)
	// Dir names the folder repo's reads and writes run git in, without
	// opening, syncing or filling it: for a read that needs no git, only
	// the folder's name (a review data handle's key).
	Dir(repo Repo) (string, error)
}

// keeper is the backend in use as a Keeper.
func keeper() (Keeper, error) {
	k, ok := (*backend.Load()).(Keeper)
	if !ok {
		return nil, fmt.Errorf("%w: it keeps no repos", ErrNoBackend)
	}
	return k, nil
}

// Bytes is the backend's Keeper.Bytes.
func Bytes(ctx context.Context, repo Repo) (int64, error) {
	k, err := keeper()
	if err != nil {
		return 0, err
	}
	return k.Bytes(ctx, repo)
}

// WorkDir is the backend's Keeper.WorkDir.
func WorkDir(kind string) (string, error) {
	k, err := keeper()
	if err != nil {
		return "", err
	}
	return k.WorkDir(kind)
}

// Dir is the backend's Keeper.Dir.
func Dir(repo Repo) (string, error) {
	k, err := keeper()
	if err != nil {
		return "", err
	}
	return k.Dir(repo)
}

// Exists is the backend's Keeper.Exists: nil when repo is kept and live.
func Exists(ctx context.Context, repo Repo) error {
	k, err := keeper()
	if err != nil {
		return err
	}
	return k.Exists(ctx, repo)
}

// View is one read's hold on a repo's folder. The folder stays where it
// is until Close (a cache is never evicted under a read), so a read that
// hands out a stream closes its view when the stream is closed.
type View interface {
	// Dir is the bare repo the read runs git in.
	Dir() string
	// Recover is told the error a read in Dir failed with. When the
	// failure may have come from the folder lacking an object it should
	// hold (a cache that lost a pack), it brings the folder back whole
	// and reports true: the read runs once more. Otherwise it reports
	// false and the error stands.
	Recover(ctx context.Context, err error) bool
	// Close ends the read. Closing twice is a no-op.
	Close()
}

// OpenRead returns a view of repo for a read from the backend in use (a
// Reader).
func OpenRead(ctx context.Context, repo Repo) (View, error) {
	r, ok := (*backend.Load()).(Reader)
	if !ok {
		return nil, fmt.Errorf("%w: it serves no reads", ErrNoBackend)
	}
	return r.OpenRead(ctx, repo)
}

var (
	// ErrRepoExists is a Maker's refusal to make a repo it already keeps.
	ErrRepoExists = errors.New("repolock: the repo already exists")
	// ErrRepoGone is Acquire's refusal for a repo that is deleted or
	// purged: there is nothing left to write.
	ErrRepoGone = errors.New("repolock: repo is deleted")
	// ErrLost is End's report that the write lost its lock before it
	// ended, so whatever it did after the loss was refused.
	ErrLost = errors.New("repolock: write lock lost")
	// ErrNotKept is a Remover's answer for a repo it never kept.
	ErrNotKept = errors.New("repolock: the backend never kept the repo")
	// ErrNoBackend is every call's failure while no backend is installed
	// (Use), or one the backend in use cannot answer.
	ErrNoBackend = errors.New("repolock: no storage backend can answer: the storage core installs one at start")
	// ErrNoWrite is ForHook's refusal: no live write holds the hook's
	// token in the folder the hook runs in, or the backend hands writes
	// to no hook. A hook that
	// gets it refuses (rule 6 of the cloud storage design: no lease, no
	// write).
	ErrNoWrite = errors.New("repolock: no write holds the hook's token")
)

// Acquire takes repo's write lock from the backend in use (Use). Callers
// end the Write they get, and turn a
// failed Acquire into their operation's error.
//
// The repo lock comes before the repo's review_repos row lock, which a
// unit of work on a review data handle takes (docs/design/2026-10-20-
// review-data-in-postgres.md, Writes, rule 4): code that holds a handle
// closes it before it calls Acquire. The check OnAcquire installs runs first, so the tests
// catch a caller that does not.
func Acquire(ctx context.Context, repo Repo) (Write, error) {
	checkOrder(repo)
	return (*backend.Load()).Acquire(ctx, repo)
}

// ForHook finds the write a hook speaks for, by the token its git
// command carried, from the backend in use (HookLocker). A hook calls it
// instead of Acquire whenever it carries a token.
func ForHook(token, gitDir string) (Write, error) {
	l, ok := (*backend.Load()).(HookLocker)
	if !ok {
		return nil, ErrNoWrite
	}
	return l.ForHook(token, gitDir)
}

// Versioned is a backend whose truth numbers each repo's state: the
// lease-backed one, whose repo_state version moves with every committed
// ref change.
type Versioned interface {
	Locker
	// Version is repo's version in the truth, from one read and with no
	// cache synced. settled is false while a read of the repo here may
	// lag the truth or a push is not finished: a push's post-receive is
	// pending (its pending-push rows), or this server holds a write on
	// the repo, whose reads see the cache as the write moves it.
	Version(ctx context.Context, repo Repo) (version int64, settled bool, err error)
}

// Version is repo's version from the backend in use (Versioned).
func Version(ctx context.Context, repo Repo) (version int64, settled bool, err error) {
	v, ok := (*backend.Load()).(Versioned)
	if !ok {
		return 0, false, fmt.Errorf("%w: it numbers no versions", ErrNoBackend)
	}
	return v.Version(ctx, repo)
}

// Recent is a backend that can say which repos were written most
// recently: the lease-backed one, from its pack rows.
type Recent interface {
	Locker
	// RecentlyWritten lists repo ids, the most recently written first.
	// Repos it cannot date are left out.
	RecentlyWritten(ctx context.Context) ([]string, error)
}

// RecentlyWritten is the backend's RecentlyWritten (Recent).
func RecentlyWritten(ctx context.Context) ([]string, error) {
	r, ok := (*backend.Load()).(Recent)
	if !ok {
		return nil, fmt.Errorf("%w: it dates no writes", ErrNoBackend)
	}
	return r.RecentlyWritten(ctx)
}

// Remove deletes repo through the backend in use (Remover). A repo the
// backend never kept (ErrNotKept) is not an error: there is nothing to
// delete.
func Remove(ctx context.Context, repo Repo) error {
	r, ok := (*backend.Load()).(Remover)
	if !ok {
		return fmt.Errorf("%w: it removes no repos", ErrNoBackend)
	}
	if err := r.Remove(ctx, repo); err != nil && !errors.Is(err, ErrNotKept) {
		return err
	}
	return nil
}

// maker is the backend in use as a Maker.
func maker() (Maker, error) {
	m, ok := (*backend.Load()).(Maker)
	if !ok {
		return nil, fmt.Errorf("%w: it makes no repos", ErrNoBackend)
	}
	return m, nil
}

// Create makes repo through the backend in use (Maker).
func Create(ctx context.Context, repo Repo, defaultBranch string) error {
	m, err := maker()
	if err != nil {
		return err
	}
	return m.Create(ctx, repo, defaultBranch)
}

// Import makes repo from the bare repo at dir through the backend in use
// (Maker).
func Import(ctx context.Context, repo Repo, dir, defaultBranch string) error {
	m, err := maker()
	if err != nil {
		return err
	}
	return m.Import(ctx, repo, dir, defaultBranch)
}

// Switcher is a backend that can move a repo to another store, for a
// history rewrite (docs/design/2026-12-26-rewrite-landed-history.md).
type Switcher interface {
	Locker
	// Stage builds a store from the bare repo at dir, proves it holds no
	// object of removed, and sets it aside for Switch. The backend removes
	// it once keep has passed, unless a repo was moved to it.
	Stage(ctx context.Context, dir, defaultBranch string, removed map[string]bool, keep time.Duration) (store string, err error)
	// OpenStaged opens such a store for a read, which every other read
	// refuses.
	OpenStaged(ctx context.Context, store string) (View, error)
	// Moved reports whether a rewrite moved repo off the store it was made
	// with, from what this server knows, without asking the database. The
	// answer is sure under repo's write or read.
	Moved(repo Repo) bool
	// AnyMoved reports whether any repo is off the store it was made with.
	AnyMoved(ctx context.Context) (bool, error)
	// Store is the id of the store repo is on.
	Store(ctx context.Context, repo Repo) (string, error)
	// Switch moves repo to a store kept aside, under w, repo's write, and
	// runs during in the same transaction, with the refs of the store the
	// repo is on from then: both happen or neither. The store it leaves is
	// kept until Release. w writes nothing more; the caller still ends it,
	// and its End may report ErrLost.
	Switch(ctx context.Context, repo Repo, w Write, to string, during func(ctx context.Context, tx refstore.Tx, refs map[string]string) error) error
	// Release lets the backend delete a store no repo is on once keep has
	// passed from now.
	Release(ctx context.Context, store string, keep time.Duration) error
	// MarkReplaced leaves a file with a replaced store, which outlives the
	// database's memory of the switch: no server fills a cache from a
	// marked store. rewrite is what a recovery needs of the review data.
	// Marking again is a no-op.
	MarkReplaced(ctx context.Context, repo Repo, from, id string, rewrite []byte) error
	// MarkRestored takes the mark of rewrite id back: a repo is on store
	// again, and no longer on left.
	MarkRestored(ctx context.Context, store, left, id string) error
	// ReplacedBy is the rewrite whose mark stands on store, and what
	// MarkReplaced was given of it; "" when there is none.
	ReplacedBy(ctx context.Context, store string) (id string, rewrite []byte, err error)
	// Recover is Switch for a repo whose own store carries the mark of
	// rewrite id: the database was restored to before the rewrite. The
	// store it moves to is made again from the mark. Pushes the old store
	// has unfinished are forgotten.
	Recover(ctx context.Context, repo Repo, id string, keep time.Duration, during func(ctx context.Context, tx refstore.Tx, refs map[string]string) error) error
}

// Switchers returns the backend in use as a Switcher. A backend that is
// not one is ErrNoBackend.
func Switchers() (Switcher, error) {
	s, ok := (*backend.Load()).(Switcher)
	if !ok {
		return nil, fmt.Errorf("%w: it cannot move a repo to another store", ErrNoBackend)
	}
	return s, nil
}

// Moved is Switcher.Moved on the backend in use, false for one that moves
// no repos.
func Moved(repo Repo) bool {
	s, ok := (*backend.Load()).(Switcher)
	return ok && s.Moved(repo)
}

// backend is the Locker Acquire uses.
var backend atomic.Pointer[Locker]

func init() {
	var l Locker = none{}
	backend.Store(&l)
}

// Use makes l the backend Acquire uses, and returns a function that puts
// the previous one back. The storage core calls it at start
// (storagecore.Install), and tests.
func Use(l Locker) (restore func()) {
	prev := backend.Swap(&l)
	return func() { backend.CompareAndSwap(&l, prev) }
}

// none is the backend before one is installed: every write fails.
type none struct{}

func (none) Acquire(context.Context, Repo) (Write, error) { return nil, ErrNoBackend }

// onAcquire is the installed OnAcquire check; nil checks nothing.
var onAcquire atomic.Pointer[func(repo string)]

func checkOrder(repo Repo) {
	if c := onAcquire.Load(); c != nil {
		(*c)(repo.key())
	}
}

// OnAcquire installs check to run on the caller's goroutine at the start of
// every Acquire, with the repo's bare path (its id when
// it has none), and returns a release that removes it. It is for tests:
// reviewdbtest installs one that fails the package when Acquire is called
// by a goroutine that holds an open review data handle, the lock order the
// review_repos row lock depends on.
func OnAcquire(check func(repo string)) (release func()) {
	onAcquire.Store(&check)
	return func() { onAcquire.CompareAndSwap(&check, nil) }
}
