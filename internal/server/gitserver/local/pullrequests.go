package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/redact"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/repos/mirrorgit"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// originGitHubPR is the Review.Origin value flagging a PR-synced review.
const originGitHubPR = "github-pr"

// prClosedReason is the AbandonedReason of a review whose PR was closed
// unmerged. The review store only validates open/landed/abandoned, so a
// closed-unmerged PR maps onto "abandoned" with this reason.
const prClosedReason = "github_pr_closed"

// PullRequests is the in-process git side of gitserver.PullRequests: it
// turns a PR projection row into a gh-pr/<n> branch ref plus a synthetic
// review (Origin github-pr) backed by a branch manifest. Each operation
// holds the repo lock for its whole run, PR projection reads and writes
// (through cb) and the PR head fetch included.
type PullRequests struct {
	srv     *Server
	botULID string
	cb      gitserver.PullRequestCallbacks
	runGit  func(ctx context.Context, bare string, args ...string) ([]byte, error)
}

var _ gitserver.PullRequests = (*PullRequests)(nil)

// NewPullRequests returns the PR operations over the repos under root.
// botULID authors the synthetic reviews and their patchsets.
func NewPullRequests(root, botULID string, cb gitserver.PullRequestCallbacks, opts ...Option) *PullRequests {
	return &PullRequests{srv: New(root, opts...), botULID: botULID, cb: cb, runGit: defaultPRRunGit}
}

// SetRunGit overrides the git-exec seam the fetch, rev-parse, rev-list,
// merge-base and branch prune go through (tests and the demo seed
// intercept the GitHub fetch with it). Wiring-time only.
func (p *PullRequests) SetRunGit(fn func(ctx context.Context, bare string, args ...string) ([]byte, error)) {
	p.runGit = fn
}

func defaultPRRunGit(ctx context.Context, bare string, args ...string) ([]byte, error) {
	// The only network verb materialize issues is fetch. Validate its remote
	// (args[1]); mirrorgit.Fetch applies the transport protocol allowlist.
	// Injected test runners bypass this default and target a throwaway local
	// bare, so no network policy is imposed on them.
	if len(args) > 1 && args[0] == "fetch" {
		if err := gitcmd.ValidateRemote(args[1]); err != nil {
			return nil, err
		}
		return nil, mirrorgit.Fetch(ctx, bare, args[1:]...)
	}
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, args...)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		// args can carry a tokenized remote URL (x-access-token:<token>@…);
		// redact before it reaches a log.
		return out.Bytes(), fmt.Errorf("git %s: %w\n%s", redact.URLCreds(strings.Join(args, " ")), err, redact.URLCreds(errb.String()))
	}
	return out.Bytes(), nil
}

// prRepo is one operation's repo: its id, its ns/name for messages and
// records, and its bare path.
type prRepo struct {
	id       gitserver.RepoID
	ns, name string
	bare     string
	// h is the repo's review store handle, opened once the call holds the
	// repo lock (nil before).
	h *store.Handle
}

func (p *PullRequests) open(repo gitserver.RepoID, op string) (prRepo, error) {
	ns, name := repo.Namespace, repo.Name
	bare, err := p.srv.path(repo)
	if err != nil {
		return prRepo{}, fmt.Errorf("%s: no bare repo for %s/%s", op, ns, name)
	}
	return prRepo{id: repo, ns: ns, name: name, bare: bare}, nil
}

// MaterializePR implements gitserver.PullRequests. Safe to call
// repeatedly: it is a no-op when the head is unchanged and the PR is still
// open.
func (p *PullRequests) MaterializePR(ctx context.Context, repo gitserver.RepoID, number int, push *gitserver.PullRequestPush) (_ gitserver.StackChange, err error) {
	r, err := p.open(repo, "materialize")
	if err != nil {
		return gitserver.StackChange{}, err
	}
	// Hold the repo write lock for the whole call. Materialize writes review
	// records, the gh-pr branch ref and its manifest, so it must serialize
	// with pushes, lands and abandons on the same repo. The same lock also
	// keeps the backfill poller and a webhook from racing the "create if no
	// review yet" check below and minting two review ids for one PR. The PR
	// head fetch runs under it too, like the GitHub branch syncs do.
	defer p.srv.touchSize(repo, r.bare)
	var owed []gitserver.Event
	defer func() { p.srv.publishOwed(ctx, owed) }()
	wl, err := lockRepo(ctx, repo, r.bare)
	if err != nil {
		return gitserver.StackChange{}, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, r.bare = wl.Context(ctx), wl.Dir()
	if r.h, err = store.Open(ctx, store.Repo{ID: repo.ID, Bare: r.bare}); err != nil {
		return gitserver.StackChange{}, err
	}
	defer r.h.Close()
	// The PR's branch is the server's own, but a write to it that died
	// before recording itself leaves it owed like any other.
	if owed, err = catchUpFirst(ctx, r.h, repo, r.bare, "", prBranch(number)); err != nil {
		return gitserver.StackChange{}, fmt.Errorf("materialize: %w", catchUpRefusal(err))
	}

	pr, ok, err := p.cb.PullRequest(ctx, repo, number)
	if err != nil {
		return gitserver.StackChange{}, fmt.Errorf("materialize: get pr %s/%s#%d: %w", r.ns, r.name, number, err)
	}
	if !ok {
		return gitserver.StackChange{}, fmt.Errorf("materialize: pr %s/%s#%d not found", r.ns, r.name, number)
	}
	if err := validatePRSHAs(r, pr); err != nil {
		return gitserver.StackChange{}, err
	}
	// GitHub's text is kept, never refused: a title holding what review data
	// cannot store (a NUL character, invalid UTF-8) is scrubbed to U+FFFD,
	// so the PR still syncs.
	pr.Title = ops.ClampTitle(pr.Title)

	branch := prBranch(number)
	change := gitserver.StackChange{Branch: branch}

	// Heal any duplicate reviews a prior create race left behind, and adopt the
	// surviving review as the PR's pointer for the rest of this call.
	canonical, err := p.dedupeReviews(ctx, r, pr)
	if err != nil {
		return gitserver.StackChange{}, err
	}
	pr.ReviewID = canonical

	// Lifecycle: a merged or closed-unmerged PR is terminal. Finalize an existing
	// review (abandon/land it and prune the gh-pr branch); when no review exists
	// yet, skip rather than fall through to create() — a PR first seen already
	// closed/merged must not mint a live open review + branch for a dead PR.
	// (Backfilling a repo whose PRs are already closed/merged hits this.)
	// Terminal states need no head fetch.
	if pr.Merged {
		if pr.ReviewID == "" {
			return change, nil
		}
		return change, p.finishMerged(ctx, r, branch, pr, &change)
	}
	if pr.State == "closed" {
		if pr.ReviewID == "" {
			return change, nil
		}
		return change, p.finishClosed(ctx, r, branch, pr, &change)
	}

	// Open (or reopened): ensure the head ref exists and points at pr.HeadSHA,
	// and that the PR's base commit is present locally.
	headSHA, err := p.fetchHeadAndBase(ctx, r, branch, pr)
	if err != nil {
		return gitserver.StackChange{}, err
	}

	if pr.ReviewID == "" {
		return change, p.create(ctx, r, branch, pr, headSHA, push, &change)
	}
	return change, p.sync(ctx, r, branch, pr, headSHA, push, &change)
}

// validatePRSHAs refuses a projection row whose GitHub-supplied object ids
// are not full hex SHAs. pr.BaseSHA is stored verbatim as Patchset.BaseSHA
// and pr.HeadSHA as the landed commit of a merged PR, and both feed git
// subcommands downstream, so they are held to the same rule the review
// store enforces (store.ValidSHA) before anything is fetched or persisted.
// GitHub only ever emits hex today; this is the same check at the boundary.
func validatePRSHAs(r prRepo, pr gitserver.PullRequestFacts) error {
	for _, f := range []struct{ name, val string }{
		{"base_sha", pr.BaseSHA},
		{"head_sha", pr.HeadSHA},
	} {
		if f.val != "" && !store.ValidSHA(f.val) {
			return fmt.Errorf("materialize: pr %s/%s#%d: %s %q is not a full hex object id",
				r.ns, r.name, pr.Number, f.name, f.val)
		}
	}
	return nil
}

// fetchHeadAndBase fetches refs/pull/<n>/head from the base remote into
// refs/heads/<branch> and returns the resolved head SHA. It also fetches the
// PR's base branch into a dedicated tracking ref so buildPatchset can resolve
// pr.BaseSHA.
//
// The base fetch matters because the server's bare is a point-in-time mirror
// from import: only PR heads are fetched on demand afterward, never the base
// branch's new commits. GitHub reports a PR's base.sha as the current head of
// the base branch, so once that branch advances past the import snapshot the
// base commit is absent locally — and a PR head that forked from an older base
// does not carry it. Without it, tree(base) fails and the PR never materializes.
//
// The base fetch is best-effort: when the base is already present (a low-churn
// repo) it is a cheap no-op, and when it genuinely cannot be fetched the
// downstream tree(base) error still surfaces — so this never regresses a PR that
// materialized before.
func (p *PullRequests) fetchHeadAndBase(ctx context.Context, r prRepo, branch string, pr gitserver.PullRequestFacts) (string, error) {
	if err := p.srv.refuseGitHub(ctx, r.id); err != nil {
		return "", fmt.Errorf("materialize: fetch pr head: %w", err)
	}
	// Both fetches below write objects into the bare repo just like a push
	// does, so they must pass the same admission checks (size cap, disk
	// headroom) as the rest of the inbound fetch paths. Those checks are the
	// app's.
	if err := p.cb.AdmitPullRequestFetch(ctx, r.id); err != nil {
		return "", fmt.Errorf("materialize: fetch pr head refused: %w", err)
	}
	// Past the gate a fetch will be attempted, so tell the app on every exit
	// path from here on (deferred: even a failed fetch can have written
	// objects).
	defer p.cb.PullRequestFetchDone(ctx, r.id)
	// The fetches are the bulk of what materialize writes: report the size
	// once they are done (still under the repo lock; the review records
	// written after them are covered by MaterializePR's touch).
	defer p.srv.reportSize(ctx, r.id, r.bare)
	remote, err := p.cb.PullRequestRemote(ctx, r.id)
	if err != nil {
		return "", fmt.Errorf("materialize: remote url %s/%s: %w", r.ns, r.name, err)
	}
	headRefspec := fmt.Sprintf("+refs/pull/%d/head:refs/heads/%s", pr.Number, branch)
	if _, err := p.runGit(ctx, r.bare, "fetch", remote, headRefspec); err != nil {
		return "", fmt.Errorf("materialize: fetch pr head: %w", err)
	}
	if pr.BaseBranch != "" {
		baseRefspec := fmt.Sprintf("+refs/heads/%s:%s", pr.BaseBranch, baseTrackingRef(pr.BaseBranch))
		_, _ = p.runGit(ctx, r.bare, "fetch", remote, baseRefspec)
	}
	out, err := p.runGit(ctx, r.bare, "rev-parse", "refs/heads/"+branch)
	if err != nil {
		return "", fmt.Errorf("materialize: rev-parse %s: %w", branch, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// baseTrackingRef is the ref a PR's base branch is fetched into. It lives off
// refs/heads/* (so it never shadows the served default branch) and off
// refs/gitstack/reviews/* (so ListReviews ignores it); its only job is to keep
// the base commit reachable for buildPatchset.
func baseTrackingRef(baseRef string) string {
	return "refs/gitstack/github-base/" + baseRef
}

// create allocates the review id + first patchset, saves the synthetic review,
// writes the branch manifest, and points the projection row at the new review.
func (p *PullRequests) create(ctx context.Context, r prRepo, branch string, pr gitserver.PullRequestFacts, headSHA string, push *gitserver.PullRequestPush, change *gitserver.StackChange) error {
	pushedBy, pushedByGitHub, err := p.pusher(ctx, push, true, "", headSHA)
	if err != nil {
		return err
	}
	num, err := store.AllocateReviewID(ctx, r.h)
	if err != nil {
		return fmt.Errorf("materialize: allocate review id: %w", err)
	}
	reviewID := fmt.Sprintf("R%d", num)

	ps, err := p.buildPatchset(ctx, r.bare, r.h, reviewID, 1, store.PatchsetKindInitial, headSHA, pr.BaseSHA, "")
	if err != nil {
		return err
	}
	ps.PushedByULID, ps.PushedByGitHubID = pushedBy, pushedByGitHub
	reviewers, githubReviewers := mergePRReviewers(nil, nil, pr.Reviewers)
	rev := &store.Review{
		ReviewID:         reviewID,
		Repo:             r.ns + "/" + r.name,
		BranchName:       branch,
		BaseBranch:       pr.BaseBranch,
		PositionInStack:  1,
		AuthorULID:       p.botULID,
		Title:            pr.Title,
		Status:           store.StatusOpen,
		CreatedAt:        nowRFC3339(),
		DefaultMergeKind: store.MergeKindSquash,
		Origin:           originGitHubPR,
		OriginRef:        strconv.Itoa(pr.Number),
		OriginAuthor:     pr.AuthorLogin,
		OriginAuthorID:   pr.AuthorID,
		ReviewerULIDs:    reviewers,
		Patchsets:        []store.Patchset{ps},
		// The reviewers all came from GitHub here.
		GitHubReviewerULIDs: githubReviewers,
	}
	version, err := store.SaveReview(ctx, r.h, rev, "")
	if err != nil {
		return fmt.Errorf("materialize: save review: %w", err)
	}
	if err := writePRPin(ctx, r.bare, reviewID, 1, headSHA); err != nil {
		return err
	}
	if err := writePRManifest(ctx, r.h, r.bare, branch, reviewID, headSHA); err != nil {
		return err
	}
	if err := p.cb.SetPullRequestReview(ctx, r.id, pr.Number, reviewID); err != nil {
		return fmt.Errorf("materialize: set pr review id: %w", err)
	}
	change.Reviews = append(change.Reviews, gitserver.ReviewRecord{Review: *rev, Version: version})
	change.Patchsets = append(change.Patchsets, gitserver.PatchsetAllocated{ReviewID: reviewID, Num: 1, Kind: ps.Kind})
	return nil
}

// sync handles an existing review: appends a patchset when the head advanced,
// re-points the branch ref + manifest, and is a no-op when the head is
// unchanged. Either way it names the pusher of a patchset that has none
// when push vouches for its move.
func (p *PullRequests) sync(ctx context.Context, r prRepo, branch string, pr gitserver.PullRequestFacts, headSHA string, push *gitserver.PullRequestPush, change *gitserver.StackChange) error {
	rev, _, err := r.h.LoadReview(ctx, pr.ReviewID)
	if errors.Is(err, store.ErrNotFound) {
		// The projection points at a review that no longer exists (e.g. ref
		// pruned). Re-create from scratch by clearing the pointer first.
		return p.create(ctx, r, branch, pr, headSHA, push, change)
	}
	if err != nil {
		return fmt.Errorf("materialize: load review %s: %w", pr.ReviewID, err)
	}
	metaChanged, err := syncPRReviewMeta(ctx, r.h, rev, pr)
	if err != nil {
		return err
	}
	// The record goes into change once, at its final version, when the
	// sync moved anything a viewer sees: reviewers, author, or the status.
	recordChanged := metaChanged
	defer func() {
		if !recordChanged {
			return
		}
		if rec, version, err := r.h.LoadReview(ctx, pr.ReviewID); err == nil {
			change.Reviews = append(change.Reviews, gitserver.ReviewRecord{Review: *rec, Version: version})
		}
	}()
	named, err := p.namePusher(ctx, r.h, rev, push)
	if err != nil {
		return err
	}
	recordChanged = recordChanged || named

	last := highestPatchset(rev)
	if last != nil && last.TipSHA == headSHA {
		// Reopened review may have a non-open status; flip it back to open.
		if rev.Status != store.StatusOpen {
			if err := reopenPRReview(ctx, r.h, pr.ReviewID); err != nil {
				return err
			}
			recordChanged = true
		}
		return nil // head unchanged → no append
	}

	oldTip := ""
	num := 1
	if last != nil {
		oldTip = last.TipSHA
		num = last.Num + 1
	}
	pushedBy, pushedByGitHub, err := p.pusher(ctx, push, last == nil, oldTip, headSHA)
	if err != nil {
		return err
	}
	kind := store.PatchsetKindForcePush
	if oldTip != "" {
		// The kind is only a label: every head move withdraws the LGTMs, so
		// a git failure here must not hold up the patchset.
		extends, err := isAncestor(ctx, r.bare, oldTip, headSHA)
		if err != nil {
			log.WarnContext(ctx, "materialize: compare pull request heads", "review", pr.ReviewID, "old", oldTip, "new", headSHA, "err", err)
		}
		if extends {
			kind = store.PatchsetKindFastForward
		}
	}
	ps, err := p.buildPatchset(ctx, r.bare, r.h, pr.ReviewID, num, kind, headSHA, pr.BaseSHA, oldTip)
	if err != nil {
		return err
	}
	ps.PushedByULID, ps.PushedByGitHubID = pushedBy, pushedByGitHub
	// A new head can change what reviewers approved, so any head move
	// withdraws the review's LGTMs. That is coarser than a push, which
	// keeps them across a rebase that leaves the content alone: a PR head
	// is only ever fast_forward or force_push here.
	if err := socket.AppendServerPatchset(ctx, r.h, pr.ReviewID, ps); err != nil {
		return fmt.Errorf("materialize: append patchset: %w", err)
	}
	change.Patchsets = append(change.Patchsets, gitserver.PatchsetAllocated{ReviewID: pr.ReviewID, Num: num, Kind: kind})
	if rev.Status != store.StatusOpen {
		if err := reopenPRReview(ctx, r.h, pr.ReviewID); err != nil {
			return err
		}
		recordChanged = true
	}
	if err := writePRPin(ctx, r.bare, pr.ReviewID, num, headSHA); err != nil {
		return err
	}
	if err := writePRManifest(ctx, r.h, r.bare, branch, pr.ReviewID, headSHA); err != nil {
		return err
	}
	return nil
}

// syncPRReviewMeta brings an open PR's review up to date with the PR's
// requested reviewers and author on GitHub, and reports whether it wrote.
// Nothing is written when both already match. A PR row with no author
// login or id (one written before they were carried) leaves the recorded
// one alone.
func syncPRReviewMeta(ctx context.Context, h *store.Handle, rev *store.Review, pr gitserver.PullRequestFacts) (bool, error) {
	author := rev.OriginAuthor
	if pr.AuthorLogin != "" {
		author = pr.AuthorLogin
	}
	authorID := rev.OriginAuthorID
	if pr.AuthorID != 0 {
		authorID = pr.AuthorID
	}
	reviewers, githubReviewers := mergePRReviewers(rev.ReviewerULIDs, rev.GitHubReviewerULIDs, pr.Reviewers)
	if author == rev.OriginAuthor && authorID == rev.OriginAuthorID && slices.Equal(reviewers, rev.ReviewerULIDs) &&
		slices.Equal(githubReviewers, rev.GitHubReviewerULIDs) {
		return false, nil
	}
	err := store.Mutate(ctx, h, rev.ReviewID, func(rec *store.Review) error {
		// Merge against the record as stored now, not as loaded above.
		before := slices.Clone(rec.ReviewerULIDs)
		rec.ReviewerULIDs, rec.GitHubReviewerULIDs = mergePRReviewers(rec.ReviewerULIDs, rec.GitHubReviewerULIDs, pr.Reviewers)
		if !slices.Equal(rec.ReviewerULIDs, before) {
			rec.MarkEdited(time.Now())
		}
		rec.OriginAuthor = author
		rec.OriginAuthorID = authorID
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("materialize: sync reviewers: %w", err)
	}
	return true, nil
}

// mergePRReviewers reconciles a PR-synced review's reviewers (current,
// of which prevGitHub came from GitHub) with the GitStack accounts GitHub
// requests now. It returns the new reviewer list and which of its entries
// came from GitHub.
//
// The rule for reviewers from both sides:
//   - GitHub is the source of truth for the reviewers it supplied. One it
//     no longer requests (the request was removed, or they submitted a
//     review on GitHub) is removed; one it still requests is put back if
//     it was removed in GitStack.
//   - Reviewers added in GitStack (gs review reviewers --add) are kept: a
//     sync never removes them, even when GitHub stops requesting the same
//     person.
//   - Someone already listed in GitStack (by ULID or handle) when GitHub
//     requests them stays GitStack's, so a later removal on GitHub does
//     not drop them.
//
// GitHub-supplied entries are always ULIDs; GitStack ones are stored as
// typed, usually a handle.
func mergePRReviewers(current, prevGitHub []string, requested []gitserver.PullRequestReviewer) (reviewers, fromGitHub []string) {
	want := make(map[string]bool, len(requested))
	for _, r := range requested {
		want[r.ULID] = true
	}
	for _, e := range current {
		if slices.Contains(prevGitHub, e) && !want[e] {
			continue // GitHub stopped requesting someone it supplied
		}
		reviewers = append(reviewers, e)
	}
	for _, r := range requested {
		switch {
		case slices.Contains(reviewers, r.ULID):
			if slices.Contains(prevGitHub, r.ULID) {
				fromGitHub = append(fromGitHub, r.ULID)
			}
		case r.Handle != "" && slices.ContainsFunc(reviewers, func(e string) bool { return strings.EqualFold(e, r.Handle) }):
			// Already listed by handle in GitStack: theirs.
		default:
			reviewers = append(reviewers, r.ULID)
			fromGitHub = append(fromGitHub, r.ULID)
		}
	}
	return reviewers, fromGitHub
}

func reopenPRReview(ctx context.Context, h *store.Handle, reviewID string) error {
	return store.Mutate(ctx, h, reviewID, func(r *store.Review) error {
		r.Status = store.StatusOpen
		r.LandedAt = ""
		r.LandedCommitSHA = ""
		r.LandedBaseSHA = ""
		r.LandedMergeKind = ""
		r.LandedByULID = ""
		r.LandID = ""
		r.AbandonedAt = ""
		r.AbandonedReason = ""
		return nil
	})
}

// finishMerged lands a merged PR's review and prunes its branch. A review
// that was not landed already goes into change, so only the transition is
// announced, not every later sync of the merged PR.
func (p *PullRequests) finishMerged(ctx context.Context, r prRepo, branch string, pr gitserver.PullRequestFacts, change *gitserver.StackChange) error {
	mergeSHA := pr.HeadSHA
	was := ""
	rec, version, err := store.MutateRecord(ctx, r.h, pr.ReviewID, func(rec *store.Review) error {
		was = rec.Status
		rec.Status = store.StatusLanded
		rec.LandedCommitSHA = mergeSHA
		rec.LandedMergeKind = store.MergeKindSquash
		if pr.MergedAt != "" {
			rec.LandedAt = pr.MergedAt
		} else {
			rec.LandedAt = nowRFC3339()
		}
		return nil
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("materialize: mark landed: %w", err)
	}
	if was != store.StatusLanded {
		change.Reviews = append(change.Reviews, gitserver.ReviewRecord{Review: *rec, Version: version})
	}
	return p.pruneBranch(ctx, r.bare, branch)
}

// finishClosed abandons a closed PR's review and prunes its branch, putting
// the review in change only on the transition, as finishMerged does.
func (p *PullRequests) finishClosed(ctx context.Context, r prRepo, branch string, pr gitserver.PullRequestFacts, change *gitserver.StackChange) error {
	was := ""
	rec, version, err := store.MutateRecord(ctx, r.h, pr.ReviewID, func(rec *store.Review) error {
		was = rec.Status
		rec.Status = store.StatusAbandoned
		if pr.ClosedAt != "" {
			rec.AbandonedAt = pr.ClosedAt
		} else {
			rec.AbandonedAt = nowRFC3339()
		}
		rec.AbandonedReason = prClosedReason
		return nil
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("materialize: mark closed: %w", err)
	}
	if was != store.StatusAbandoned {
		change.Reviews = append(change.Reviews, gitserver.ReviewRecord{Review: *rec, Version: version})
	}
	return p.pruneBranch(ctx, r.bare, branch)
}

// EjectPR implements gitserver.PullRequests: it clears Origin/OriginRef,
// renames the branch off gh-pr/* (to pr-<n>-synced), repoints the branch
// ref + writes the manifest under the new branch, and nulls the projection
// pointer. Idempotent (already-native → no-op) and irreversible (no
// re-adopt path: the projection pointer is cleared and never repaired).
func (p *PullRequests) EjectPR(ctx context.Context, repo gitserver.RepoID, reviewID string) (_ gitserver.StackChange, err error) {
	r, err := p.open(repo, "eject")
	if err != nil {
		return gitserver.StackChange{}, err
	}
	// Eject rewrites the review record, branch refs and manifest refs, so it
	// holds the repo write lock like MaterializePR and every other writer.
	defer p.srv.touchSize(repo, r.bare)
	var owed []gitserver.Event
	defer func() { p.srv.publishOwed(ctx, owed) }()
	wl, err := lockRepo(ctx, repo, r.bare)
	if err != nil {
		return gitserver.StackChange{}, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, r.bare = wl.Context(ctx), wl.Dir()
	if r.h, err = store.Open(ctx, store.Repo{ID: repo.ID, Bare: r.bare}); err != nil {
		return gitserver.StackChange{}, err
	}
	defer r.h.Close()
	if owed, err = catchUpReviews(ctx, r.h, repo, r.bare, "", reviewID); err != nil {
		return gitserver.StackChange{}, fmt.Errorf("eject: %w", catchUpRefusal(err))
	}
	rev, _, err := r.h.LoadReview(ctx, reviewID)
	if errors.Is(err, store.ErrNotFound) {
		return gitserver.StackChange{}, nil
	}
	if err != nil {
		return gitserver.StackChange{}, fmt.Errorf("eject: load review %s: %w", reviewID, err)
	}
	if rev.Origin == "" {
		return gitserver.StackChange{Branch: rev.BranchName}, nil // already native — idempotent no-op
	}

	oldBranch := rev.BranchName
	newBranch := fmt.Sprintf("pr-%s-synced", rev.OriginRef)
	// The eject writes newBranch's manifest: a stack someone pushed there
	// is recorded first, not overwritten unrecorded.
	more, err := catchUpFirst(ctx, r.h, repo, r.bare, "", newBranch)
	owed = append(owed, more...)
	if err != nil {
		return gitserver.StackChange{}, fmt.Errorf("eject: %w", catchUpRefusal(err))
	}
	tip := ""
	if last := highestPatchset(rev); last != nil {
		tip = last.TipSHA
	}

	if err := store.Mutate(ctx, r.h, reviewID, func(rec *store.Review) error {
		rec.Origin = ""
		rec.OriginRef = ""
		rec.BranchName = newBranch
		// No PR sync touches the review again: the reviewers GitHub
		// supplied become ordinary GitStack reviewers. OriginAuthor stays,
		// it is still who wrote the change.
		rec.GitHubReviewerULIDs = nil
		return nil
	}); err != nil {
		return gitserver.StackChange{}, fmt.Errorf("eject: clear origin: %w", err)
	}

	// Re-point refs under the native branch name; best-effort prune of the old
	// gh-pr/* ref. Skip git ref churn when there is no tip (degenerate review).
	if tip != "" {
		if err := refs.UpdateRef(ctx, r.bare, "refs/heads/"+newBranch, tip, ""); err != nil && !isRefExists(err) {
			return gitserver.StackChange{}, fmt.Errorf("eject: point new branch ref: %w", err)
		}
		if err := writePRManifest(ctx, r.h, r.bare, newBranch, reviewID, tip); err != nil {
			return gitserver.StackChange{}, err
		}
	}
	if oldBranch != "" && oldBranch != newBranch {
		_ = p.pruneBranch(ctx, r.bare, oldBranch)
		_ = socket.DeleteManifestRef(ctx, r.h, r.bare, oldBranch)
	}

	if err := p.cb.SetPullRequestReview(ctx, r.id, prNumberFromRef(rev.OriginRef), ""); err != nil {
		return gitserver.StackChange{}, fmt.Errorf("eject: clear pr pointer: %w", err)
	}
	return gitserver.StackChange{Branch: newBranch}, nil
}

// --- pushers -----------------------------------------------------------------

// pusher is who pushed a patchset moving the pull request's head from
// oldTip to tip (first: to its first head), as push vouches for it
// (vouches): the GitStack account linked to its sender, the bot's when
// there is none, and the sender's GitHub id. Without push's word it is the
// bot and 0, a pusher GitStack can't name, which the approval policy
// treats as any approver (policy.UnknownPusher). A failed account read
// fails the materialize, as a failed read of the PR's reviewers does.
func (p *PullRequests) pusher(ctx context.Context, push *gitserver.PullRequestPush, first bool, oldTip, tip string) (string, int64, error) {
	if !vouches(push, first, oldTip, tip) {
		return p.botULID, 0, nil
	}
	ulid, err := p.cb.PullRequestPusher(ctx, push.SenderID)
	if err != nil {
		return "", 0, fmt.Errorf("materialize: account of pusher %d: %w", push.SenderID, err)
	}
	if ulid == "" {
		ulid = p.botULID
	}
	return ulid, push.SenderID, nil
}

// vouches reports whether push describes exactly the move from oldTip to
// tip: the opened event for the first head (whose commits are put down to
// the opener, gitserver.PullRequestPush), or a synchronize from oldTip.
// Anything else (no event, a head that moved again before the fetch, a
// pull request first seen on a later push) may carry pushes by others.
func vouches(push *gitserver.PullRequestPush, first bool, oldTip, tip string) bool {
	if push == nil || push.SenderID == 0 || push.After == "" || push.After != tip {
		return false
	}
	if first {
		return push.Opened
	}
	return !push.Opened && oldTip != "" && push.Before == oldTip
}

// namePusher records push's sender as the pusher of ps, any of the
// review's patchsets whose exact move push reports, when ps has none
// (synced before its webhook was handled, by the poller or another event).
// It reports whether it wrote.
func (p *PullRequests) namePusher(ctx context.Context, h *store.Handle, rev *store.Review, push *gitserver.PullRequestPush) (bool, error) {
	var ps store.Patchset
	found := false
	for _, q := range rev.Patchsets {
		if q.Kind != store.PatchsetKindRebase && q.PushedByGitHubID == 0 && q.PushedByULID == p.botULID && vouches(push, q.Num == 1, q.OldTipSHA, q.TipSHA) {
			ps, found = q, true
			break
		}
	}
	if !found {
		return false, nil
	}
	reviewID := rev.ReviewID
	ulid, githubID, err := p.pusher(ctx, push, ps.Num == 1, ps.OldTipSHA, ps.TipSHA)
	if err != nil {
		return false, err
	}
	err = store.Mutate(ctx, h, reviewID, func(rec *store.Review) error {
		for i := range rec.Patchsets {
			if q := &rec.Patchsets[i]; q.Num == ps.Num && q.TipSHA == ps.TipSHA && q.PushedByGitHubID == 0 && q.PushedByULID == p.botULID {
				q.PushedByULID, q.PushedByGitHubID = ulid, githubID
			}
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("materialize: name pusher of %s patchset %d: %w", reviewID, ps.Num, err)
	}
	return true, nil
}

// --- patchset / ref / manifest helpers -------------------------------------

// buildPatchset assembles a store.Patchset, deriving the tip/base tree SHAs and
// the commit list via git plumbing so the synthetic review renders a real diff
// (mirrors hooks/socket.snapshotPatchset).
func (p *PullRequests) buildPatchset(ctx context.Context, bare string, h *store.Handle, reviewID string, num int, kind, tipSHA, baseSHA, oldTip string) (store.Patchset, error) {
	tipTree, err := p.treeOf(ctx, bare, tipSHA)
	if err != nil {
		return store.Patchset{}, fmt.Errorf("materialize: tree(tip): %w", err)
	}
	baseTree := ""
	if baseSHA != "" {
		baseTree, err = p.treeOf(ctx, bare, baseSHA)
		if err != nil {
			return store.Patchset{}, fmt.Errorf("materialize: tree(base): %w", err)
		}
	}
	commits, err := p.commitSHAsBetween(ctx, bare, baseSHA, tipSHA)
	if err != nil {
		return store.Patchset{}, fmt.Errorf("materialize: rev-list: %w", err)
	}
	pid, err := store.AllocatePushID(ctx, h)
	if err != nil {
		return store.Patchset{}, fmt.Errorf("materialize: allocate push id: %w", err)
	}
	ps := store.Patchset{
		Num:          num,
		Kind:         kind,
		TipSHA:       tipSHA,
		TipTreeSHA:   tipTree,
		BaseSHA:      baseSHA,
		BaseTreeSHA:  baseTree,
		CommitSHAs:   commits,
		OldTipSHA:    oldTip,
		BranchPushID: fmt.Sprintf("P%d", pid),
		CreatedAt:    nowRFC3339(),
		PushedByULID: p.botULID,
	}
	if num > 1 {
		ps.Predecessor = fmt.Sprintf("%s/%d", reviewID, num-1)
	}
	return ps, nil
}

func writePRPin(ctx context.Context, bare, reviewID string, num int, tipSHA string) error {
	// Materialization runs outside any receive-pack quarantine (the objects
	// were fetched from GitHub into the main object store), so the pin goes
	// through the ordinary update-ref-backed helper.
	if err := store.WritePatchsetPin(ctx, bare, reviewID, num, tipSHA); err != nil {
		return fmt.Errorf("materialize: write patchset pin: %w", err)
	}
	return nil
}

func writePRManifest(ctx context.Context, h *store.Handle, bare, branch, reviewID, tipSHA string) error {
	man := &manifest.Manifest{
		Branch:    branch,
		BranchTip: tipSHA,
		Reviews:   []manifest.ManifestRow{{ReviewID: reviewID, TipSHA: tipSHA}},
	}
	body, err := manifest.MarshalBlob(man)
	if err != nil {
		return fmt.Errorf("materialize: marshal manifest: %w", err)
	}
	blobSHA, err := refs.HashObject(ctx, bare, body)
	if err != nil {
		return fmt.Errorf("materialize: hash manifest: %w", err)
	}
	// The manifest ref is rewritten on every sync; force the update rather than
	// CAS so re-points don't fail on contention with the prior blob. The socket
	// primitive also invalidates the pre-receive gate's record for the branch.
	if err := socket.ForceRewriteManifestRef(ctx, h, bare, branch, blobSHA); err != nil {
		return fmt.Errorf("materialize: update manifest ref: %w", err)
	}
	return nil
}

func (p *PullRequests) pruneBranch(ctx context.Context, bare, branch string) error {
	if _, err := p.runGit(ctx, bare, "update-ref", "-d", "refs/heads/"+branch); err != nil {
		// update-ref -d is benign if the ref already vanished; surface other
		// errors so a genuine failure isn't masked.
		if strings.Contains(err.Error(), "does not exist") {
			return nil
		}
		return fmt.Errorf("materialize: prune branch %s: %w", branch, err)
	}
	return nil
}

func (p *PullRequests) treeOf(ctx context.Context, bare, sha string) (string, error) {
	out, err := p.runGit(ctx, bare, "rev-parse", sha+"^{tree}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (p *PullRequests) commitSHAsBetween(ctx context.Context, bare, baseSHA, tipSHA string) ([]string, error) {
	if tipSHA == "" {
		return nil, nil
	}
	args := []string{"rev-list", "--reverse", tipSHA}
	if baseSHA != "" {
		args = append(args, "^"+baseSHA)
	}
	out, err := p.runGit(ctx, bare, args...)
	if err != nil {
		return nil, err
	}
	var commits []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		commits = append(commits, line)
	}
	return commits, nil
}

// dedupeReviews collapses duplicate github-pr reviews for one PR down to a
// single canonical review and returns its id ("" when the PR has no review
// yet). A race between the backfill poller and a webhook can run create() twice
// before either persists the projection pointer, minting two review ids for one
// PR (each create allocates a distinct id, so neither collides). It keeps the
// review the projection already points at — or, when that pointer is stale or
// empty, the earliest-created one — deletes the rest, and repairs the projection
// pointer and branch manifest to reference the survivor.
func (p *PullRequests) dedupeReviews(ctx context.Context, r prRepo, pr gitserver.PullRequestFacts) (string, error) {
	branch := prBranch(pr.Number)
	originRef := strconv.Itoa(pr.Number)
	all, err := store.ListReviews(ctx, r.h, store.Filter{
		Repo:   r.ns + "/" + r.name,
		Branch: branch,
	})
	if err != nil {
		return "", fmt.Errorf("materialize: list reviews: %w", err)
	}
	var mine []*store.Review
	for _, rev := range all {
		if rev.Origin == originGitHubPR && rev.OriginRef == originRef {
			mine = append(mine, rev)
		}
	}
	if len(mine) == 0 {
		return "", nil
	}

	canonical := canonicalReviewID(mine, pr.ReviewID)
	for _, rev := range mine {
		if rev.ReviewID != canonical {
			if err := store.DeleteReview(ctx, r.h, r.bare, rev.ReviewID); err != nil {
				return "", fmt.Errorf("materialize: delete duplicate review %s: %w", rev.ReviewID, err)
			}
		}
	}

	// Repair the projection pointer + manifest when they referenced a removed
	// duplicate, or were never set (a create that failed before SetReviewID).
	if pr.ReviewID != canonical {
		if err := p.cb.SetPullRequestReview(ctx, r.id, pr.Number, canonical); err != nil {
			return "", fmt.Errorf("materialize: repoint pr review id: %w", err)
		}
		if tip := canonicalTipSHA(mine, canonical); tip != "" {
			if err := writePRManifest(ctx, r.h, r.bare, branch, canonical, tip); err != nil {
				return "", err
			}
		}
	}
	return canonical, nil
}

// canonicalReviewID picks the review to keep: the one the projection already
// points at when it is still present, otherwise the earliest-created (tie-broken
// by ascending review-id number) for a deterministic choice.
func canonicalReviewID(reviews []*store.Review, pointer string) string {
	if pointer != "" {
		for _, r := range reviews {
			if r.ReviewID == pointer {
				return pointer
			}
		}
	}
	best := reviews[0]
	for _, r := range reviews[1:] {
		if reviewBefore(r, best) {
			best = r
		}
	}
	return best.ReviewID
}

func canonicalTipSHA(reviews []*store.Review, id string) string {
	for _, r := range reviews {
		if r.ReviewID == id {
			if ps := highestPatchset(r); ps != nil {
				return ps.TipSHA
			}
		}
	}
	return ""
}

// reviewBefore orders reviews by CreatedAt, then by ascending numeric review id.
func reviewBefore(a, b *store.Review) bool {
	if a.CreatedAt != b.CreatedAt {
		return a.CreatedAt < b.CreatedAt
	}
	return reviewNumber(a.ReviewID) < reviewNumber(b.ReviewID)
}

func prBranch(number int) string { return fmt.Sprintf("%s%d", gitserver.PRBranchPrefix, number) }

func prNumberFromRef(originRef string) int {
	n, _ := strconv.Atoi(originRef)
	return n
}

// highestPatchset is the review's patchset with the highest number, nil
// when it has none.
func highestPatchset(r *store.Review) *store.Patchset {
	if r == nil || len(r.Patchsets) == 0 {
		return nil
	}
	last := &r.Patchsets[0]
	for i := range r.Patchsets {
		if r.Patchsets[i].Num > last.Num {
			last = &r.Patchsets[i]
		}
	}
	return last
}

func isRefExists(err error) bool {
	return err != nil && strings.Contains(err.Error(), "already exists")
}

// SeedPR implements gitserver.PullRequests: MaterializePR with the PR head
// fetch answered by pointing the gh-pr branch at headSHA, which the seed
// already wrote (left as it is when it already points there, so a later
// SeedPR syncs the review). Every other git command runs as it always
// does; the base fetch, which names no branch, fails and is ignored as a
// best-effort base fetch always is.
func (p *PullRequests) SeedPR(ctx context.Context, repo gitserver.RepoID, number int, headSHA string, push *gitserver.PullRequestPush) (gitserver.StackChange, error) {
	seeded := *p
	runGit := p.runGit
	seeded.runGit = func(ctx context.Context, bare string, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "fetch" {
			branch := seededFetchBranch(args)
			if branch == "" {
				return nil, fmt.Errorf("seed pr: unexpected fetch args %v", args)
			}
			// A branch already at headSHA is from an earlier seed: the
			// materialize then only syncs the review it made.
			if tip, err := refs.ReadTip(ctx, bare, branch); err == nil && tip == headSHA {
				return nil, nil
			}
			if err := refs.UpdateRef(ctx, bare, branch, headSHA, ""); err != nil {
				return nil, fmt.Errorf("seed pr: point %s at %s: %w", branch, headSHA, err)
			}
			return nil, nil
		}
		return runGit(ctx, bare, args...)
	}
	return seeded.MaterializePR(ctx, repo, number, push)
}

// seededFetchBranch is the destination branch of a fetch refspec argument
// "+refs/pull/<n>/head:refs/heads/gh-pr/<n>", or "".
func seededFetchBranch(args []string) string {
	for _, a := range args {
		if _, dst, ok := strings.Cut(a, ":"); ok && strings.HasPrefix(dst, "refs/heads/") {
			return dst
		}
	}
	return ""
}
