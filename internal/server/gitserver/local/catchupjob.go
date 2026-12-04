package local

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/errcount"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
	"github.com/alethi-dev/gitstack/internal/stackref"
)

// The catch-up job (docs/design/2026-10-20-review-data-in-postgres.md, A
// push, "Who catches up"): every minute, for every repo whose review data
// is in Postgres, it catches up each stacked branch whose manifest ref is
// not the manifest its records reflect. A push whose recording failed
// (Postgres was down, the push was cut off after git committed it) is
// recorded here when nothing else touches its branch. A branch whose
// catch-up keeps failing is tried again every pass, and each failure
// counts a strike (socket.CatchUpBranch).
//
// The same pass clears the strikes of a branch that is gone (nothing is
// owed any more), deletes the stack descriptions of branches that no
// longer exist (the branch delete's own clear is best effort), prunes
// the push log's old rows, and finishes the land journals left pending: a
// land whose base moved but whose records were never applied (Postgres
// went down between the two) otherwise stays half done, its reviews open,
// until someone reads one of them or lands again.
//
// It looks without the repo lock (one for-each-ref and two reads, in the
// repo's read view), and
// takes the lock only for a branch that owes something, one branch at a
// time, never holding a handle while it waits for the lock.
//
// Under the storage core the read view is the repo's cache, which the look
// would fill, so every cache would be filled again each minute, whatever
// the eviction dropped. So a repo whose truth has not moved since a pass
// that found nothing to do is skipped: one read of its version
// (repolock.Version) and one of its land journals, no cache. What the job
// is for stays covered:
//
//   - Every ref a push or any other write commits moves the version, so an
//     unrecorded push always shows as a version the job has not looked at.
//   - A pass marks a version clean only when the version was settled (no
//     pending-push rows, so no push whose post-receive is unfinished or
//     never ran, and no write of this server holding the cache, whose
//     reads may lag the truth) both before and after its look, and the
//     look found nothing owed, nothing gone, no description to delete, no
//     manifest behind its records, and no land left pending.
//   - A land journal can be left with no ref moved (the land died before
//     its commit), so a skip still reads the journals and looks when one
//     is pending.
//   - Each repo is looked at in full at least every catchUpFullLook:
//     drift in review data alone (a description for a deleted branch,
//     records a dead server rebase left ahead of the manifest, the push
//     log's pruning, whose rows are kept 24 hours) is caught by the
//     hourly look.
//
// The first pass runs as soon as the server is ready, and every pass
// looks at catchUpParallel repos at once, the most recently written first
// (repolock.RecentlyWritten). Under the storage core a new server's caches
// are empty and the first pass fills them all, so it is the warm-up after
// a deploy, in an order that serves people first. The server reports itself
// ready for traffic (readygate.Gate.WarmUp) once that first pass ends.
const catchUpInterval = time.Minute

// catchUpParallel is how many repos a pass looks at at once.
const catchUpParallel = 4

// catchUpFullLook is how long a repo's clean mark lets passes skip it.
const catchUpFullLook = time.Hour

// cleanMark is the version of a repo a pass found nothing to do at, and
// when.
type cleanMark struct {
	version int64
	at      time.Time
}

// StartReviewCatchUp runs the catch-up job over the registered repos under
// root. cb answers the repo's default branch and receives the events a
// catch-up publishes. warmed, when set, is called once the first pass ends,
// or at once when the job is unwired. No-op when root, registered or cb is
// unwired. Called once by the serve graft node.
func StartReviewCatchUp(ctx context.Context, r jobs.Runner, root string, registered func() []gitserver.RepoID, cb gitserver.Callbacks, warmed func()) {
	if warmed == nil {
		warmed = func() {}
	}
	if registered == nil || root == "" || cb == nil {
		warmed()
		return
	}
	j := &catchUpJob{srv: New(root), cb: cb, now: time.Now, clean: map[string]cleanMark{}}
	ran := false // passes never overlap
	r.Start(ctx, jobs.Job{
		Name:      "review-catchup",
		Scope:     jobs.PerRepo,
		Interval:  catchUpInterval,
		Immediate: true,
		Run: func(ctx context.Context) {
			if ran {
				j.runOnce(ctx, registered())
				return
			}
			ran = true
			// Only the first pass, the warm-up that fills every cache from
			// the bucket, gets a root span: the passes after it run every
			// minute, and the caches they fill are counted in server_health.
			wctx, end := tracing.Root(ctx, "job.review-catchup.warm-up")
			j.runOnce(wctx, registered())
			end()
			warmed()
		},
	})
}

// catchUpJob is the job's wiring: where repos live, the app, the clock,
// and the versions passes found nothing to do at (the storage core's
// skip). Its passes never overlap (jobs.Job); a pass's repos run side by
// side, so mu guards clean.
type catchUpJob struct {
	srv   *Server
	cb    gitserver.Callbacks
	now   func() time.Time
	mu    sync.Mutex
	clean map[string]cleanMark
}

// runOnce is one pass over repos, catchUpParallel at a time, the most
// recently written first. One repo's failure, or panic, logs and does not
// stop the rest; the pass rechecks ctx before each repo.
func (j *catchUpJob) runOnce(ctx context.Context, repos []gitserver.RepoID) {
	defer j.forgetUnregistered(repos)
	slots := make(chan struct{}, catchUpParallel)
	var wg sync.WaitGroup
	defer wg.Wait()
	for _, repo := range recentFirst(ctx, repos) {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		bare, err := gsrepo.Dir(j.srv.root, repo.ID)
		if err != nil {
			<-slots
			log.WarnContext(ctx, "review catch-up: repo path", "repo", repo.String(), "err", err)
			continue
		}
		wg.Go(func() {
			defer func() {
				<-slots
				if p := recover(); p != nil {
					errcount.Add(errcount.Panic)
					log.ErrorContext(ctx, "review catch-up panicked on a repo", "repo", repo.String(),
						"panic", fmt.Sprint(p), "stack", string(debug.Stack()))
				}
			}()
			j.catchUpRepo(ctx, repo, bare)
		})
	}
}

// recentFirst orders a pass's repos the most recently written first, then
// the ones the backend cannot date in their own order. When the listing
// fails, the order is kept.
func recentFirst(ctx context.Context, repos []gitserver.RepoID) []gitserver.RepoID {
	ids, err := repolock.RecentlyWritten(ctx)
	if err != nil {
		log.WarnContext(ctx, "review catch-up: recently written repos; keeping the listing's order", "err", err)
	}
	if err != nil || len(ids) == 0 {
		return repos
	}
	rank := make(map[string]int, len(ids))
	for i, id := range ids {
		rank[id] = i
	}
	out := slices.Clone(repos)
	slices.SortStableFunc(out, func(a, b gitserver.RepoID) int {
		ra, aok := rank[a.ID]
		rb, bok := rank[b.ID]
		switch {
		case aok && bok:
			return cmp.Compare(ra, rb)
		case aok:
			return -1
		case bok:
			return 1
		}
		return 0
	})
	return out
}

// branchState is what the job's look found for one repo.
type branchState struct {
	// owed are the branches whose manifest ref is not their recorded
	// manifest, and whose branch ref exists.
	owed []string
	// gone are branches that have strikes but no branch or manifest ref.
	gone []string
	// staleDescriptions are branches with a description and no branch ref.
	staleDescriptions []string
	// manifests is every stacked branch's manifest blob, as git has them.
	manifests map[string]string
	// serverMoved are branches that owe nothing whose manifest names a
	// tip an open review's server-written latest patchset moved past.
	serverMoved []string
}

// catchUpRepo is the pass over one repo. The look reads the repo where
// every read does (readRepo): the cache, synced to the truth.
func (j *catchUpJob) catchUpRepo(ctx context.Context, repo gitserver.RepoID, bare string) {
	lr := repolock.Repo{ID: repo.ID, Bare: bare}
	version, settled, verr := repolock.Version(ctx, lr)
	if verr == nil && settled && j.unchanged(ctx, repo, bare, version) {
		return
	}
	j.mu.Lock()
	delete(j.clean, repo.ID)
	j.mu.Unlock()
	st, err := readBare(ctx, j.srv, repo, func(dir string) (branchState, error) {
		return j.look(ctx, repo, dir)
	})
	if err != nil {
		log.WarnContext(ctx, "review catch-up: look", "repo", repo.String(), "err", err)
		return
	}
	if verr == nil && settled && !st.work() {
		// Read before finishLands, which may finish a land: a pass that
		// found one pending marks nothing.
		if pending, err := hasPendingLand(ctx, repo, bare); err == nil && !pending {
			defer func() {
				if after, settledAfter, err := repolock.Version(ctx, lr); err == nil && settledAfter && after == version {
					j.mu.Lock()
					if j.clean == nil {
						j.clean = map[string]cleanMark{}
					}
					j.clean[repo.ID] = cleanMark{version: version, at: j.now()}
					j.mu.Unlock()
				}
			}()
		}
	}
	if len(st.owed) > 0 {
		policy, err := j.cb.RepoPolicy(ctx, repo)
		if err != nil {
			log.WarnContext(ctx, "review catch-up: repo policy; trying again next pass", "repo", repo.String(), "err", err)
		} else {
			for _, branch := range st.owed {
				j.catchUpBranch(ctx, repo, bare, branch, policy.BaseBranch)
			}
		}
	}
	for _, branch := range st.gone {
		j.locked(ctx, repo, bare, func(ctx context.Context, bare string, h *store.Handle) error {
			if exists, err := branchExists(ctx, bare, branch); err != nil || exists {
				return err
			}
			return store.Apply(ctx, h, func(w store.Writer) error { return w.ClearCatchupFailures(ctx, branch) })
		})
	}
	for _, branch := range st.serverMoved {
		j.syncServerMoved(ctx, repo, bare, branch)
	}
	for _, branch := range st.staleDescriptions {
		j.locked(ctx, repo, bare, func(ctx context.Context, bare string, h *store.Handle) error {
			// Under the lock, as the branch-delete post-receive clears it: a
			// branch made again since the look keeps its description.
			head, err := refTipOrEmpty(ctx, bare, refs.StackTipRef(branch))
			if err != nil || head != "" {
				return err
			}
			return store.DeleteBranchDescription(ctx, h, branch)
		})
	}
	j.prune(ctx, repo, bare, st.manifests)
	j.finishLands(ctx, repo, bare)
}

// forgetUnregistered drops the clean marks of repos no longer registered.
func (j *catchUpJob) forgetUnregistered(repos []gitserver.RepoID) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.clean) == 0 {
		return
	}
	live := make(map[string]bool, len(repos))
	for _, r := range repos {
		live[r.ID] = true
	}
	for id := range j.clean {
		if !live[id] {
			delete(j.clean, id)
		}
	}
}

// unchanged reports whether a pass may skip repo: it is at the version a
// pass found nothing to do at, under catchUpFullLook ago, and no land
// journal of its is pending.
func (j *catchUpJob) unchanged(ctx context.Context, repo gitserver.RepoID, bare string, version int64) bool {
	j.mu.Lock()
	m, ok := j.clean[repo.ID]
	j.mu.Unlock()
	if !ok || m.version != version || j.now().Sub(m.at) >= catchUpFullLook {
		return false
	}
	pending, err := hasPendingLand(ctx, repo, bare)
	return err == nil && !pending
}

// work reports whether a look found anything for the pass to do.
func (st branchState) work() bool {
	return len(st.owed) > 0 || len(st.gone) > 0 || len(st.serverMoved) > 0 || len(st.staleDescriptions) > 0
}

// finishLands finishes or discards repo's pending land journals
// (landing.ReconcilePending), as a read of one of its reviews or the next
// land would. The pending check needs no lock; a repo with a journal takes
// the lock, opens a handle after it, catches up the branches the journals'
// reviews live on (catch-up first: the journal's records are applied over
// what those branches' pushes recorded), and reconciles. A live land holds
// the lock for its whole commit, so the reconcile never meets its journal
// mid-land.
func (j *catchUpJob) finishLands(ctx context.Context, repo gitserver.RepoID, bare string) {
	pending, err := hasPendingLand(ctx, repo, bare)
	if err != nil || !pending {
		if err != nil {
			log.WarnContext(ctx, "review catch-up: pending lands", "repo", repo.String(), "err", err)
		}
		return
	}
	var owed []gitserver.Event
	j.locked(ctx, repo, bare, func(ctx context.Context, bare string, h *store.Handle) error {
		ids, err := landing.PendingLandReviews(ctx, h)
		if err != nil {
			return err
		}
		if owed, err = catchUpReviews(ctx, h, repo, bare, "", ids...); err != nil {
			return err
		}
		if err := landing.ReconcilePending(ctx, h, bare); err != nil {
			return err
		}
		log.InfoContext(ctx, "review catch-up finished a land left pending", "repo", repo.String(), "reviews", ids)
		owed = append(owed, landedEvents(ctx, h, repo, ids)...)
		return nil
	})
	for _, ev := range owed {
		if err := j.cb.Publish(ctx, ev); err != nil {
			log.WarnContext(ctx, "review catch-up: publish", "repo", repo.String(), "err", err)
		}
	}
}

// landedEvents are the ReviewsChanged events for the reviews a finished
// land journal wrote, one per branch, as stack changes: the app tells open
// review and stack pages on those branches to read them again. A review
// that no longer loads is left out.
func landedEvents(ctx context.Context, h *store.Handle, repo gitserver.RepoID, ids []string) []gitserver.Event {
	byBranch := map[string][]gitserver.ReviewRecord{}
	var branches []string
	for _, id := range ids {
		rec, version, err := h.LoadReview(ctx, id)
		if err != nil {
			continue
		}
		if _, ok := byBranch[rec.BranchName]; !ok {
			branches = append(branches, rec.BranchName)
		}
		byBranch[rec.BranchName] = append(byBranch[rec.BranchName], gitserver.ReviewRecord{Review: *rec, Version: version})
	}
	events := make([]gitserver.Event, 0, len(branches))
	for _, b := range branches {
		events = append(events, gitserver.ReviewsChanged{EventHeader: eventHeader(repo), Cause: gitserver.CauseLand,
			Branch: b, Reviews: byBranch[b], StackChanged: true})
	}
	return events
}

// look reads, without the repo lock, which of repo's branches the pass has
// work for.
func (j *catchUpJob) look(ctx context.Context, repo gitserver.RepoID, bare string) (branchState, error) {
	h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
	if err != nil {
		return branchState{}, err
	}
	defer h.Close()
	manifests, heads, err := stackRefs(ctx, bare)
	if err != nil {
		return branchState{}, err
	}
	recorded, err := h.RecordedBranches(ctx)
	if err != nil {
		return branchState{}, err
	}
	descs, err := h.BranchDescriptions(ctx)
	if err != nil {
		return branchState{}, err
	}
	open, err := store.ListReviews(ctx, h, store.Filter{Status: store.StatusOpen})
	if err != nil {
		return branchState{}, err
	}
	openOn := map[string][]*store.Review{}
	for _, r := range open {
		openOn[r.BranchName] = append(openOn[r.BranchName], r)
	}
	st := branchState{manifests: manifests}
	for branch, blob := range manifests {
		switch rb := recorded[branch]; {
		case !heads[branch]:
		case rb.Manifest != blob:
			st.owed = append(st.owed, branch)
		case serverMovedPast(rb.Body, openOn[branch]):
			st.serverMoved = append(st.serverMoved, branch)
		}
	}
	for branch, rb := range recorded {
		if rb.Failures > 0 && (manifests[branch] == "" || !heads[branch]) {
			st.gone = append(st.gone, branch)
		}
	}
	for branch := range descs {
		if !heads[branch] {
			st.staleDescriptions = append(st.staleDescriptions, branch)
		}
	}
	return st, nil
}

// serverMovedPast reports whether the manifest body names, for one of
// open (the branch's open reviews), a tip the review's latest patchset
// moved past, where that patchset is the server's own (a server rebase or
// a land's restack): the records are ahead of the manifest. A push the
// manifest has not caught up with never counts.
func serverMovedPast(body []byte, open []*store.Review) bool {
	if len(body) == 0 || len(open) == 0 {
		return false
	}
	m, err := manifest.UnmarshalBlob(body)
	if err != nil {
		return false
	}
	tips := make(map[string]string, len(m.Reviews))
	for _, row := range m.Reviews {
		tips[row.ReviewID] = row.TipSHA
	}
	for _, r := range open {
		if len(r.Patchsets) == 0 {
			continue
		}
		latest := r.Patchsets[len(r.Patchsets)-1]
		if tip, ok := tips[r.ReviewID]; ok && tip != latest.TipSHA && strings.HasPrefix(latest.BranchPushID, serverPushIDPrefix) {
			return true
		}
	}
	return false
}

// syncServerMoved brings branch's manifest level with records the server
// moved past it (syncManifestToStore), under the repo lock, after catching
// the branch up. A server-side rebase or restack that stopped before its
// manifest write (the server was killed, the write lost a race) left the
// records, the pins and often the branch ref ahead of the manifest, and a
// land then refused. The rewrite happens only when the stack it writes is
// whole: each tip stacked on the one below and the top tip where the
// branch is. A rebase stopped between reviews (gs review rebase --stack
// interrupted) leaves the stack disconnected, which no rewrite can fix;
// finishing the rebase does, and the land refusal says so.
func (j *catchUpJob) syncServerMoved(ctx context.Context, repo gitserver.RepoID, bare, branch string) {
	var owed []gitserver.Event
	j.locked(ctx, repo, bare, func(ctx context.Context, bare string, h *store.Handle) error {
		var err error
		if owed, err = catchUpFirst(ctx, h, repo, bare, "", branch); err != nil {
			return err
		}
		synced, err := syncManifestToStore(ctx, h, bare, branch)
		if synced {
			log.InfoContext(ctx, "review catch-up brought a manifest level with records the server moved past it", "repo", repo.String(), "branch", branch)
		}
		return err
	})
	for _, ev := range owed {
		if err := j.cb.Publish(ctx, ev); err != nil {
			log.WarnContext(ctx, "review catch-up: publish", "repo", repo.String(), "err", err)
		}
	}
}

// catchUpBranch catches one branch up under the repo lock, then publishes
// what it recorded once the lock is released.
func (j *catchUpJob) catchUpBranch(ctx context.Context, repo gitserver.RepoID, bare, branch, repoDefault string) {
	var cu *socket.CatchUp
	j.locked(ctx, repo, bare, func(ctx context.Context, bare string, h *store.Handle) error {
		var err error
		cu, err = socket.CatchUpBranch(ctx, h, bare, branch, repoDefault, repo.String())
		return err
	})
	if cu != nil && cu.Recorded {
		log.InfoContext(ctx, "review catch-up recorded a push its post-receive did not",
			"repo", repo.String(), "branch", branch, "manifest", cu.Manifest, "patchsets", len(cu.Result.Patchsets))
	}
	for _, ev := range cu.Events(repo) {
		if err := j.cb.Publish(ctx, ev); err != nil {
			log.WarnContext(ctx, "review catch-up: publish", "repo", repo.String(), "err", err)
		}
	}
}

// locked runs fn under repo's write lock with a handle opened after it,
// handing it the write's context and folder to run git under, and logs
// what fails (CatchUpBranch already logged its own failure and counted its
// strike).
func (j *catchUpJob) locked(ctx context.Context, repo gitserver.RepoID, bare string, fn func(ctx context.Context, bare string, h *store.Handle) error) {
	wl, err := repolock.Acquire(ctx, repolock.Repo{ID: repo.ID, Bare: bare})
	if err != nil {
		log.WarnContext(ctx, "review catch-up: repo write lock", "repo", repo.String(), "err", err)
		return
	}
	defer func() {
		if err := wl.End(ctx); err != nil {
			log.WarnContext(ctx, "review catch-up: repo write lock", "repo", repo.String(), "err", err)
		}
	}()
	ctx, bare = wl.Context(ctx), wl.Dir()
	h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
	if err != nil {
		log.WarnContext(ctx, "review catch-up: open review data", "repo", repo.String(), "err", err)
		return
	}
	defer h.Close()
	if err := fn(ctx, bare, h); err != nil {
		log.WarnContext(ctx, "review catch-up", "repo", repo.String(), "err", err)
	}
}

// prune deletes the push log rows of repo that outlived their use. Push log
// rows are Postgres's alone, so it takes no repo lock.
func (j *catchUpJob) prune(ctx context.Context, repo gitserver.RepoID, bare string, manifests map[string]string) {
	h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
	if err != nil {
		return
	}
	defer h.Close()
	var n int
	if err := store.Apply(ctx, h, func(w store.Writer) error {
		var err error
		n, err = w.PrunePushes(ctx, j.now(), manifests)
		return err
	}); err != nil {
		log.WarnContext(ctx, "review catch-up: prune push rows", "repo", repo.String(), "err", err)
	} else if n > 0 {
		log.DebugContext(ctx, "review catch-up: pruned push rows", "repo", repo.String(), "rows", n)
	}
}

// stackRefs reads, in one for-each-ref, every manifest ref of the repo at
// bare (stack key to blob) and every stack tip that exists, owner branches
// and lanes alike (refs.Stack.Key).
func stackRefs(ctx context.Context, bare string) (manifests map[string]string, heads map[string]bool, err error) {
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare},
		"for-each-ref", "--format=%(objectname) %(refname)",
		"refs/heads/", "refs/gitstack/branches/", refs.LaneRefPrefix, refs.LaneManifestRefPrefix).Output()
	if err != nil {
		return nil, nil, err
	}
	manifests, heads = map[string]string{}, map[string]bool{}
	for line := range strings.Lines(string(out)) {
		sha, ref, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		if st, kind, ok, err := refs.ParseStackRef(ref); ok && kind == stackref.TipRef && err == nil {
			heads[st.Key()] = true
			continue
		}
		if st, kind, ok, err := refs.ParseStackRef(ref); ok && kind == stackref.ManifestRef && err == nil {
			manifests[st.Key()] = sha
		}
	}
	return manifests, heads, nil
}

// branchExists reports whether branch has both its branch ref and its
// manifest ref, as a catch-up needs.
func branchExists(ctx context.Context, bare, branch string) (bool, error) {
	head, err := refTipOrEmpty(ctx, bare, refs.StackTipRef(branch))
	if err != nil || head == "" {
		return false, err
	}
	mref, err := refs.ManifestRef(branch)
	if err != nil {
		return false, nil
	}
	m, err := refTipOrEmpty(ctx, bare, mref)
	return m != "", err
}

// refTipOrEmpty is what ref points at in the repo at bare, "" when it does
// not exist.
func refTipOrEmpty(ctx context.Context, bare, ref string) (string, error) {
	tip, err := refs.ReadTip(ctx, bare, ref)
	if errors.Is(err, refs.ErrNoSuchRef) {
		return "", nil
	}
	return tip, err
}
