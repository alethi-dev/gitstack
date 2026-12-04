package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/storage"
	"github.com/alethi-dev/gitstack/internal/server/errcount"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// Repo sizes (#303). The git side measures a repo after every operation
// that changes its size and publishes a gitserver.RepoSize event; the app
// sums the latest reports for storage quota instead of walking every repo
// folder in a namespace on each push.
//
// The measurement is the one quota has always used (diskusage.RepoBytes:
// apparent file bytes under the bare repo, git's transient scratch left
// out), so a report is exactly the number a walk would have given.
//
// TWO WAYS TO REPORT, by how much an operation writes and how often:
//
//   - reportSize measures and publishes before the operation returns. The
//     operations that can move a repo's size materially use it: a push, a
//     land (just after it returns, settleSizeAfter), a server rebase or
//     restack, an import or create, a GitHub pull,
//     prune or branch-delete follow, a PR fetch, and the repairs. It costs
//     one walk per operation, which is what the cache invalidation after a
//     push or fetch already cost (the next admission re-walked).
//   - touchSize schedules the measurement instead. The chatty metadata
//     writes use it (comments, LGTMs, review edits, stack descriptions,
//     carves, abandons, CI request markers, settings proposals), which add
//     a few hundred bytes each and never walked before. Touches coalesce:
//     the first measures after settleDelay, and later ones at most once per
//     minInterval per repo, so a burst of comments costs one walk, off the
//     request path. That keeps the number within minInterval of the disk,
//     the same staleness the old per-process cache allowed (storage.TTL).
//
// Reports for one repo are serialized (repoSize.measure), so they publish in
// the order their measurements started and the latest report is the newest
// measurement; each carries its start time as EventHeader.At.
// The state is process-wide and keyed by the repo's id (sizeKey), so every
// Server over the same root shares it.

const (
	// settleDelay is how long a touch waits before measuring, so a burst of
	// writes in one request settles into one walk.
	settleDelay = 2 * time.Second
	// minInterval bounds how often touches re-measure one repo.
	minInterval = storage.TTL
	// reportTimeout bounds a scheduled report's publish.
	reportTimeout = 30 * time.Second
)

// sizeTimings are the touch delays, a var so tests can shrink them.
var sizeTimings = struct{ settle, interval time.Duration }{settleDelay, minInterval}

// sizeAfterFunc arms a touch's timer, a var so a test can fire it itself.
var sizeAfterFunc = time.AfterFunc

// Publisher receives the git side's events: the app's in-process callbacks
// (gitcallbacks) or, later, the network outbox.
type Publisher interface {
	Publish(ctx context.Context, ev gitserver.Event) error
}

// WithPublisher sets where the Server publishes the repo sizes it measures.
// Without it the Server measures nothing.
func WithPublisher(p Publisher) Option {
	return func(o *options) { o.publisher = p }
}

// repoSize is one repo's report state.
type repoSize struct {
	// measure serializes a repo's measure-and-publish, so reports publish
	// in the order they started measuring.
	measure sync.Mutex

	mu        sync.Mutex
	dirty     bool // a touch is waiting for a measurement
	timer     *time.Timer
	lastStart time.Time
	repo      gitserver.RepoID
	pub       Publisher
}

var repoSizes = struct {
	mu sync.Mutex
	m  map[string]*repoSize
}{m: map[string]*repoSize{}}

// sizeWork counts the reports running or due in the background: armed
// touch timers and the measurements settleSizeAfter starts. A test waits
// it out (waitIdle) before it swaps repolock's backend, since a report
// measures through whichever backend is installed when it runs.
var sizeWork = newBackgroundWork()

// backgroundWork is a count of background jobs, with a wait for none.
type backgroundWork struct {
	mu   sync.Mutex
	idle sync.Cond
	n    int
}

func newBackgroundWork() *backgroundWork {
	w := &backgroundWork{}
	w.idle.L = &w.mu
	return w
}

func (w *backgroundWork) add() {
	w.mu.Lock()
	w.n++
	w.mu.Unlock()
}

func (w *backgroundWork) done() {
	w.mu.Lock()
	w.n--
	if w.n == 0 {
		w.idle.Broadcast()
	}
	w.mu.Unlock()
}

// waitIdle returns once no job is running or due.
func (w *backgroundWork) waitIdle() {
	w.mu.Lock()
	for w.n > 0 {
		w.idle.Wait()
	}
	w.mu.Unlock()
}

// stopTimer stops st's armed touch timer, if any, and counts its report
// as no longer due. The caller holds st.mu.
func (st *repoSize) stopTimer() {
	if st.timer != nil && st.timer.Stop() {
		sizeWork.done()
	}
	st.timer = nil
}

// sizeKey is what a repo's report state is kept under: its id, since the
// bare path its callers pass is the repo's folder or its cache's, and
// either may stand for the repo; the path when it has no id.
func sizeKey(repo gitserver.RepoID, bare string) string {
	if repo.ID != "" {
		return "repo:" + repo.ID
	}
	return bare
}

// sizeState is the report state kept under key (sizeKey), created on
// first use.
func sizeState(key string) *repoSize {
	repoSizes.mu.Lock()
	defer repoSizes.mu.Unlock()
	st, ok := repoSizes.m[key]
	if !ok {
		st = &repoSize{}
		repoSizes.m[key] = st
	}
	return st
}

// reportSize measures repo and publishes its size before returning, and
// returns the measurement. A pending touch is satisfied by it. A repo that
// is not on disk is not reported (0).
func (s *Server) reportSize(ctx context.Context, repo gitserver.RepoID, bare string) int64 {
	pub := s.opts.publisher
	if pub == nil {
		return 0
	}
	st := sizeState(sizeKey(repo, bare))
	st.mu.Lock()
	st.dirty = false
	st.mu.Unlock()
	// The operation is done; a caller that hangs up now must not drop its
	// report.
	return st.measureAndPublish(context.WithoutCancel(ctx), pub, repo, bare)
}

// touchSize schedules a measurement of repo after a small write. See the
// package notes above for the timing.
func (s *Server) touchSize(repo gitserver.RepoID, bare string) {
	pub := s.opts.publisher
	if pub == nil {
		return
	}
	st := sizeState(sizeKey(repo, bare))
	st.mu.Lock()
	defer st.mu.Unlock()
	st.dirty = true
	st.repo, st.pub = repo, pub
	if st.timer != nil {
		return
	}
	delay := sizeTimings.settle
	if next := time.Until(st.lastStart.Add(sizeTimings.interval)); next > delay {
		delay = next
	}
	sizeWork.add()
	st.timer = sizeAfterFunc(delay, func() {
		defer sizeWork.done()
		st.flush(bare)
	})
}

// flush runs a scheduled measurement if a touch is still waiting for one.
func (st *repoSize) flush(bare string) {
	st.mu.Lock()
	st.timer = nil
	if !st.dirty {
		st.mu.Unlock()
		return
	}
	st.dirty = false
	repo, pub := st.repo, st.pub
	st.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), reportTimeout)
	defer cancel()
	st.measureAndPublish(ctx, pub, repo, bare)
}

func (st *repoSize) measureAndPublish(ctx context.Context, pub Publisher, repo gitserver.RepoID, bare string) int64 {
	st.measure.Lock()
	defer st.measure.Unlock()
	start := time.Now().UTC()
	st.mu.Lock()
	st.lastStart = start
	st.mu.Unlock()
	n, ok := ownerRepoBytesOf(ctx, repo, bare)
	if !ok {
		return 0
	}
	hdr := eventHeader(repo)
	hdr.At = start
	if err := pub.Publish(ctx, gitserver.RepoSize{EventHeader: hdr, Bytes: n}); err != nil {
		log.WarnContext(ctx, "publish repo size", "repo", repo, "err", err)
	}
	return n
}

// settleSize reports repo's size after an operation that changes it
// materially: measured before returning when the operation succeeded,
// scheduled (touchSize) when it failed, since a failed operation rarely
// wrote much but may have written something. err points at the operation's
// result, for a deferred call.
func (s *Server) settleSize(ctx context.Context, repo gitserver.RepoID, bare string, err *error) {
	if *err == nil {
		s.reportSize(ctx, repo, bare)
		return
	}
	s.touchSize(repo, bare)
}

// settleSizeAfter is settleSize with the measurement made after the
// operation returns rather than before: its caller answers without waiting
// for the walk and the report's write. A land uses it (it adds only its
// squash and restacked commits). A crash before the report loses it until
// the repo's next report: the next push or land, or the size job, measures
// again.
func (s *Server) settleSizeAfter(repo gitserver.RepoID, bare string, err *error) {
	if *err != nil {
		s.touchSize(repo, bare)
		return
	}
	sizeWork.add()
	go func() {
		defer sizeWork.done()
		ctx, cancel := context.WithTimeout(context.Background(), reportTimeout)
		defer cancel()
		defer func() {
			if p := recover(); p != nil {
				errcount.Add(errcount.Panic)
				log.ErrorContext(ctx, "repo size: the report after an operation panicked", "repo", repo.String(),
					"panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			}
		}()
		s.reportSize(ctx, repo, bare)
	}()
}

// forgetSize publishes that repo is gone, after its directory was removed,
// and drops any scheduled measurement. It waits for a measurement already
// running, so the removal is the last word.
func (s *Server) forgetSize(ctx context.Context, repo gitserver.RepoID, bare string) {
	pub := s.opts.publisher
	st := sizeState(sizeKey(repo, bare))
	st.mu.Lock()
	st.dirty = false
	st.stopTimer()
	st.mu.Unlock()
	if pub == nil {
		return
	}
	st.measure.Lock()
	defer st.measure.Unlock()
	hdr := eventHeader(repo)
	ctx = context.WithoutCancel(ctx)
	if err := pub.Publish(ctx, gitserver.RepoSize{EventHeader: hdr, Deleted: true}); err != nil {
		log.WarnContext(ctx, "publish repo removal", "repo", repo, "err", err)
	}
}

// MeasureRepo implements gitserver.Lifecycle. It takes no lock and
// publishes nothing: the truth's measurement, the bytes of the repo's
// live packs, raw or not.
func (s *Server) MeasureRepo(ctx context.Context, req gitserver.MeasureRequest) (int64, error) {
	_, endSpan := tracing.Start(ctx, "gitserver.MeasureRepo")
	defer endSpan()
	bare, err := s.path(req.Repo)
	if err != nil {
		return 0, err
	}
	n, err := repolock.Bytes(ctx, repolock.Repo{ID: req.Repo.ID, Bare: bare})
	if errors.Is(err, repolock.ErrRepoGone) {
		return 0, gitserver.ErrRepoNotFound
	}
	return n, err
}

// ownerRepoBytesOf is the repo's size as its owner's storage counts it:
// the truth's measurement, the bytes of the repo's live packs in the
// bucket (repolock.Bytes, refstore.PackBytes), whatever folder bare names,
// less what only contributors' lanes hold, measured in the repo's read
// view (laneBytesOf). Lane objects count against the contributor, through
// the lane caps, until they land. ok is false when there is nothing to report: the
// repo is gone, or the truth could not be read (logged), so no report
// replaces the last good one with a zero.
func ownerRepoBytesOf(ctx context.Context, repo gitserver.RepoID, bare string) (n int64, ok bool) {
	stored, err := repolock.Bytes(ctx, repolock.Repo{ID: repo.ID, Bare: bare})
	if err != nil {
		if !errors.Is(err, repolock.ErrRepoGone) {
			log.WarnContext(ctx, "repo size: read the truth's packs", "repo", repo.String(), "err", err)
		}
		return 0, false
	}
	var lanes int64
	if v, err := repolock.OpenRead(ctx, repolock.Repo{ID: repo.ID, Bare: bare}); err == nil {
		lanes = laneBytesOf(ctx, repo, v.Dir())
		v.Close()
	}
	return max(stored-lanes, 0), true
}

// kept is nil when the truth has a live row for repo. Otherwise it is
// ErrRepoNotFound, or the truth's failure to answer.
func (s *Server) kept(ctx context.Context, repo gitserver.RepoID, bare string) error {
	err := repolock.Exists(ctx, repolock.Repo{ID: repo.ID, Bare: bare})
	if errors.Is(err, repolock.ErrRepoGone) {
		return gitserver.ErrRepoNotFound
	}
	return err
}

// laneBytesOf is the disk usage of the objects reachable from the repo's
// lanes and from nothing else: the lane tips and manifests, and the pins
// of lane reviews' patchsets (so a lane's older patchsets count for the
// contributor too), against every other ref (branches, tags, owner
// manifests, owner reviews' pins). The lane reviews come from the review
// store; if it cannot be read, their pins count as the owner's, as before.
// 0 when the repo has no lanes or git cannot say (the owner is then
// charged for everything, as before lanes).
func laneBytesOf(ctx context.Context, repo gitserver.RepoID, bare string) int64 {
	if !mayHaveLanes(bare) {
		return 0
	}
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "for-each-ref", "--format=%(objectname) %(refname)").Output()
	if err != nil {
		return 0
	}
	type ref struct{ sha, name string }
	var all []ref
	hasLanes := false
	for line := range strings.Lines(string(out)) {
		sha, name, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		all = append(all, ref{sha, name})
		if _, lane := refs.LaneOwnerOfRef(name); lane {
			hasLanes = true
		}
	}
	if !hasLanes {
		return 0
	}
	laneReviews := map[string]bool{}
	if repo.ID != "" {
		laneReviews = laneReviewIDs(ctx, repo, bare)
	}
	var in strings.Builder
	for _, r := range all {
		_, lane := refs.LaneOwnerOfRef(r.name)
		if id, isPin := pinReview(r.name); isPin && laneReviews[id] {
			lane = true
		}
		if !lane {
			in.WriteString("^")
		}
		in.WriteString(r.sha + "\n")
	}
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "rev-list", "--objects", "--disk-usage", "--stdin")
	cmd.Stdin = strings.NewReader(in.String())
	res, err := cmd.Output()
	if err != nil {
		log.WarnContext(ctx, "measure lane storage", "repo", bare, "err", err)
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(res)), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// pinReview is the review id of a patchset pin ref
// (refs/gitstack/reviews/<id>/patchsets/<n>).
func pinReview(name string) (string, bool) {
	rest, ok := strings.CutPrefix(name, "refs/gitstack/reviews/")
	if !ok {
		return "", false
	}
	id, tail, ok := strings.Cut(rest, "/")
	return id, ok && strings.HasPrefix(tail, "patchsets/")
}

// laneReviewIDs is the repo's lane reviews by id, read from its review
// store; empty when the store cannot be read.
func laneReviewIDs(ctx context.Context, repo gitserver.RepoID, bare string) map[string]bool {
	out := map[string]bool{}
	h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
	if err != nil {
		return out
	}
	defer h.Close()
	revs, err := store.ListReviews(ctx, h, store.Filter{Lanes: true})
	if err != nil {
		return out
	}
	for _, r := range revs {
		out[r.ReviewID] = true
	}
	return out
}

// mayHaveLanes reports whether bare could hold a lane tip or manifest,
// from the files alone: a loose lane ref directory, or a packed lane ref.
// Almost no repo has lanes, so the background size measurement and the
// lane list answer most repos without a git process. False only when
// there is certainly no lane.
func mayHaveLanes(bare string) bool {
	prefixes := []string{refs.LaneRefPrefix, refs.LaneManifestRefPrefix}
	for _, p := range prefixes {
		if _, err := os.Stat(filepath.Join(bare, strings.TrimSuffix(p, "/"))); err == nil {
			return true
		}
	}
	packed, err := os.ReadFile(filepath.Join(bare, "packed-refs"))
	if err != nil {
		return !os.IsNotExist(err)
	}
	for _, p := range prefixes {
		if bytes.Contains(packed, []byte(" "+p)) {
			return true
		}
	}
	return false
}
