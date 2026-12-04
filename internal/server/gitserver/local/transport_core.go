package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/health"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// A push under the cloud storage core (docs/design/2026-10-17-cloud-
// storage.md, "A push"): repolock's backend is the lease-backed one, so
// the repo is its truth's, Postgres and the bucket, and git runs on this
// server's cache of it.
//
// The advertise runs receive-pack in a read view of the cache, synced
// first, and takes the repo's write (its lease) only for a repair. The
// push takes the write, which syncs the cache too, and runs receive-pack
// in the cache. It takes the write once the client's upload has landed on this
// server's disk (spoolPush), so a slow client holds no other writer up,
// and holds it until after receive-pack exits, so nothing writes the
// repo between its pre-receive and its post-receive, and its hooks
// rejoin that write by the lease token
// receive-pack carries. receive-pack's ref transaction goes through the
// commit step, which writes the push's pending-push rows; post-receive
// deletes them when its work is done, and holds its events, which go out
// here once the write has ended (socket.PublishAfterWrite).

// pushLeaseWait bounds how long a push's advertise or its receive-pack
// waits for the repo's write. Another push holds it for as long as its
// client takes to upload its pack, so an unbounded wait would hold the
// client, and a git slot, for as long; past the bound the request is a
// 503 the client can retry, written before anything else.
var pushLeaseWait = 30 * time.Second

// SetPushLeaseWait sets pushLeaseWait and returns what undoes it. For
// tests only: forbidigo refuses a call outside a _test.go file.
func SetPushLeaseWait(d time.Duration) (restore func()) {
	prev := pushLeaseWait
	pushLeaseWait = d
	return func() { pushLeaseWait = prev }
}

// pushSpoolMax bounds how much of a push's upload spoolPush keeps on disk
// before the push takes the lease; the rest of a bigger push streams to
// receive-pack under the lease, as every push did before.
var pushSpoolMax int64 = 256 << 20

// pushSpoolMargin is the free space spoolPush leaves on the spool's disk
// besides pushSpoolMax: with less free, a push is not spooled and streams
// under the lease, so a full disk never fails a push that would have gone
// through before spooling.
const pushSpoolMargin int64 = 1 << 30

// pushSpoolTimeout bounds the spool, as SubprocessTimeout bounded the
// upload when receive-pack read it.
var pushSpoolTimeout = SubprocessTimeout

// pushSpoolDir is where spoolPush keeps uploads: the core's folder on the
// server's own disk (UsePushSpool, which storagecore.Install calls), or
// the system's temporary folder until one is set.
var pushSpoolDir atomic.Pointer[string]

// UsePushSpool makes dir where pushes spool their uploads, and returns
// what undoes it.
func UsePushSpool(dir string) (restore func()) {
	prev := pushSpoolDir.Swap(&dir)
	return func() { pushSpoolDir.Store(prev) }
}

func spoolDir() string {
	if d := pushSpoolDir.Load(); d != nil && *d != "" {
		return *d
	}
	return os.TempDir()
}

// The spool's file and the disk's free space, swapped by tests.
var (
	createSpool = os.CreateTemp
	spoolFree   = func(dir string) (uint64, error) {
		_, free, err := health.DiskUsage(dir)
		return free, err
	}
)

// errSpoolTimeout is a push whose upload did not finish within
// pushSpoolTimeout.
var errSpoolTimeout = errors.New("receive-pack: the upload did not finish in time")

// spoolPush reads the client's upload, up to pushSpoolMax, into a file
// before the push takes the repo's lease, and returns what receive-pack
// reads: the file, then whatever of the body is left. A client uploading
// at a megabyte a second held every other writer of the repo up for as
// long as its upload took (the performance doc, "The core against the
// budgets"); now the lease covers receive-pack's own work.
//
//   - A body that fails partway (the request's size cap, a dropped
//     client) reaches git as it would have: the bytes that came, then
//     the error, so git answers as it did (receive.maxInputSize's message
//     for a pack over the cap).
//   - A spool disk with less than pushSpoolMax and pushSpoolMargin free
//     spools nothing, and the push streams under the lease as before.
//   - A failed write to the spool (the disk filled after all) is a server
//     error, returned before the lease is taken, never handed to git as
//     the client's upload.
//   - An upload still arriving after pushSpoolTimeout is errSpoolTimeout.
//
// The file is unlinked at once, so nothing is left behind should the
// server die.
func spoolPush(ctx context.Context, in io.Reader) (_ io.Reader, done func(), err error) {
	dir := spoolDir()
	if free, err := spoolFree(dir); err != nil || free < uint64(pushSpoolMax+pushSpoolMargin) {
		log.WarnContext(ctx, "receive-pack: too little room to spool the upload; it streams under the lease",
			"dir", dir, "free_bytes", free, "err", err)
		return in, func() {}, nil
	}
	f, err := createSpool(dir, "gitstack-push-*")
	if err != nil {
		return nil, nil, fmt.Errorf("receive-pack: spool the upload: %w", err)
	}
	done = func() { _ = f.Close() }
	if err := os.Remove(f.Name()); err != nil {
		done()
		return nil, nil, fmt.Errorf("receive-pack: spool the upload: %w", err)
	}
	// The copy runs on its own so the timeout can end the wait: a read of
	// the request body cannot be cut short from here. Once this returns,
	// the handler's return closes the body and the copy ends.
	type copied struct {
		n    int64
		read error
	}
	w := &spoolWriter{w: f}
	got := make(chan copied, 1)
	go func() {
		n, err := io.Copy(w, io.LimitReader(in, pushSpoolMax))
		got <- copied{n, err}
	}()
	timer := time.NewTimer(pushSpoolTimeout)
	defer timer.Stop()
	var c copied
	select {
	case c = <-got:
	case <-timer.C:
		done()
		return nil, nil, fmt.Errorf("%w (%s)", errSpoolTimeout, pushSpoolTimeout)
	case <-ctx.Done():
		done()
		return nil, nil, ctx.Err()
	}
	// The client gone as the copy ended: the push takes no lease for it.
	if ctx.Err() != nil {
		done()
		return nil, nil, ctx.Err()
	}
	if w.err != nil {
		done()
		return nil, nil, fmt.Errorf("receive-pack: spool the upload: %w", w.err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		done()
		return nil, nil, fmt.Errorf("receive-pack: spool the upload: %w", err)
	}
	switch {
	case c.read != nil:
		return io.MultiReader(f, errorReader{c.read}), done, nil
	case c.n == pushSpoolMax:
		return io.MultiReader(f, in), done, nil
	}
	return f, done, nil
}

// spoolWriter is the spool's file, noting its first write error, so a
// failed write is told apart from a failed read of the body.
type spoolWriter struct {
	w   io.Writer
	err error
}

func (s *spoolWriter) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	if err != nil && s.err == nil {
		s.err = err
	}
	return n, err
}

// SetPushSpoolMax sets pushSpoolMax and returns what undoes it; 0 spools
// nothing, so the whole upload streams under the lease, as before
// spoolPush. For tests only: forbidigo refuses a call outside a _test.go
// file.
func SetPushSpoolMax(n int64) (restore func()) {
	prev := pushSpoolMax
	pushSpoolMax = n
	return func() { pushSpoolMax = prev }
}

// errorReader fails every read with err.
type errorReader struct{ err error }

func (r errorReader) Read([]byte) (int, error) { return 0, r.err }

// lockPush takes repo's write for a push's advertise or receive-pack,
// waiting at most pushLeaseWait. A wait that runs out is gitserver's
// ErrRepoBusy, which the app answers with a 503. The bound is per wait:
// a write that finds pushes to replay finishes them, ends, and waits for
// the lease again (repocache's replayThenBegin), so the whole can take up
// to twice pushLeaseWait plus the replays.
func lockPush(ctx context.Context, repo gitserver.RepoID, bare string) (repolock.Write, error) {
	wl, err := repolock.Acquire(repolock.WithLeaseWait(ctx, pushLeaseWait), repolock.Repo{ID: repo.ID, Bare: bare})
	if err == nil {
		return wl, nil
	}
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return nil, fmt.Errorf("%w: waited %s for the repository's write lease: %w", gitserver.ErrRepoBusy, pushLeaseWait, err)
	}
	return nil, lockErr(err)
}

// leaseHooks points a receive-pack run under a write lease at the lease's
// hooks folder, the only one gitcmd lets it run, which holds the same
// pre- and post-receive stubs as receive-pack's hooks folder beside the
// commit step's reference-transaction stub (stubs.InstallLeaseStubs).
// Without a lease it changes nothing.
func leaseHooks(ctx context.Context, opts gitcmd.Options) gitcmd.Options {
	if l := gitcmd.LeaseFrom(ctx); l != nil && opts.Hooks == gitcmd.HooksEnabled {
		opts.HooksDir = l.HooksDir()
	}
	return opts
}

// advertiseReceivePackUnderCore is AdvertiseRefs for a push under the
// storage core: the refs of the repo's cache, synced to the truth, so the
// client's push starts from the truth's values. It first looks, in a read
// view, for dangling patchset pins (issue #266), which receive-pack's
// connectivity check would refuse the push on before any hook could
// repair them. The pins are hidden from the push (receivePackHideConfig),
// but git 2.39's check walks hidden refs too (gitbehavior's
// TestReceivePackHiddenRefs), so the look stays. That almost always finds nothing, and the advertise is the read view's
// and takes no lease. Only when it finds something (or cannot tell) does
// the advertise take the repo's write, repair in it (which looks again
// under the lease) and advertise from it.
func (t *Transport) advertiseReceivePackUnderCore(ctx context.Context, req gitserver.TransportRequest, w io.Writer) (err error) {
	// The path only names the repo for repolock (Repo.Bare): whether the
	// repo exists is the lease's answer.
	bare, err := t.repos.path(req.Repo)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, SubprocessTimeout)
	defer cancel()
	v, err := t.repos.viewRepo(ctx, req.Repo)
	if err != nil {
		return err
	}
	repair, rerr := socket.PushStateToRepair(ctx, req.Repo.ID, v.Dir())
	if rerr != nil {
		log.WarnContext(ctx, "look for push state to repair before push", "repo", req.Repo.String(), "err", rerr)
	}
	if rerr == nil && !repair {
		defer v.Close()
		return t.advertiseReceivePack(ctx, req, v.Dir(), w)
	}
	v.Close()
	wl, err := lockPush(ctx, req.Repo, bare)
	if err != nil {
		return err
	}
	defer endWrite(ctx, wl, &err)
	// The repair of dangling patchset pins, in this write: one lease for
	// the advertise and its repair, not two. Best-effort.
	if rep, rerr := socket.ReconcileRepoPushStateIn(ctx, wl, req.Repo.ID); rerr != nil {
		log.WarnContext(ctx, "reconcile push state before push", "repo", req.Repo.String(), "err", rerr)
	} else if !rep.Empty() {
		defer t.repos.touchSize(req.Repo, wl.Dir())
	}
	return t.advertiseReceivePack(wl.Context(ctx), req, wl.Dir(), w)
}

// advertiseReceivePack writes receive-pack's ref advertisement of the
// cache at dir, under the write ctx carries if any.
func (t *Transport) advertiseReceivePack(ctx context.Context, req gitserver.TransportRequest, dir string, w io.Writer) error {
	cmd := gitcmd.Command(ctx, leaseHooks(ctx, smartHTTPOpts(req.Service, dir, t.hookSocket, requestEnv(req))),
		"receive-pack", "--stateless-rpc", "--advertise-refs", dir)
	fmt.Fprintf(w, "%04x# service=%s\n0000", len("# service="+req.Service+"\n")+4, req.Service)
	cmd.Stdout = w
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// ReceivePack runs receive-pack for one push, in the repo's cache inside
// the push's write. The hooks it runs do the accept/reject decision and
// record the push (hooks/socket). Its environment
// carries the repo, the pusher and the push's id (requestEnv and
// socket.PushTokenEnv), which the commit step keeps on the push's
// pending-push rows (repocache.PushEnv) for a replay, and
// repocache.ReceivePackEnv, which makes its ref transactions write those
// rows. Once receive-pack has exited the write ends, and only then do the
// events its hooks held go out. The PushResult is empty: the in-process
// hooks report to the client and the app themselves.
func (t *Transport) ReceivePack(ctx context.Context, req gitserver.ReceivePackRequest, in io.Reader, out io.Writer) (_ gitserver.PushResult, err error) {
	bare, err := t.repos.path(req.Repo)
	if err != nil {
		return gitserver.PushResult{}, err
	}
	// Every push is recorded by catch-up under the core, so its id is
	// required, as pre-receive requires it of a manifest push.
	pushToken, err := ulid.New()
	if err != nil {
		return gitserver.PushResult{}, fmt.Errorf("receive-pack: mint the push id: %w", err)
	}
	ctx, endSpan := tracing.Start(ctx, "gitserver.ReceivePack", attribute.String("repo", req.Repo.String()))
	defer endSpan()
	in, unspool, err := spoolPush(ctx, in)
	if err != nil {
		return gitserver.PushResult{}, err
	}
	defer unspool()
	wl, err := lockPush(ctx, req.Repo, bare)
	if err != nil {
		return gitserver.PushResult{}, err
	}
	dir := wl.Dir()
	wctx := wl.Context(ctx)
	token := gitcmd.LeaseFrom(wctx).Token()
	// Deferred, so a panic still ends the write and publishes: the write
	// ends before anything is published (the app's handlers write the repo
	// back, the CI sweep, and would wait on it), and PublishAfterWrite
	// closes the write's held events, so a hook still running once
	// receive-pack is gone publishes its own at once.
	defer func() {
		endErr := wl.End(context.WithoutCancel(ctx))
		socket.PublishAfterWrite(context.WithoutCancel(ctx), token)
		t.repos.reportSize(ctx, req.Repo, dir)
		if err == nil && endErr != nil {
			err = lockErr(endErr)
		}
	}()

	env := append(requestEnv(req.TransportRequest),
		socket.PushTokenEnv+"="+pushToken, repocache.ReceivePackEnv+"=1")
	if tp := tracing.Traceparent(ctx); tp != "" {
		env = append(env, socket.TraceparentEnv+"="+tp)
	}
	// A commit-step refusal reaches the client on the sideband, with its
	// reason (pushrefusal.go); an earlier operation's is forgotten first.
	_ = gitcmd.HookRefusal(wctx)
	caps := &capsReader{r: in}
	rep := newRefusalReporter(out, func() []string { return refusalLines(gitcmd.HookRefusal(wctx)) })
	rep.asked = caps.askedSideband
	err = t.rpc(wctx, "git-receive-pack", dir, env, req.MaxPackBytes, caps, rep)
	if ferr := rep.finish(); ferr != nil {
		log.WarnContext(ctx, "receive-pack: tell the client why the push was refused", "repo", req.Repo.String(), "err", ferr)
	}
	return gitserver.PushResult{}, err
}
