package githubinbound

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/stackref"
)

// RepoResolver maps a GitHub repository id to a GitStack namespace/name.
// installationID is the GitHub App installation the delivery came from
// (its "installation" object; 0 when it carries none): a resolver answers
// ok only when that is the installation the repo is linked through, so a
// delivery about another installation's repository with the same id never
// lands on this repo.
type RepoResolver func(ctx context.Context, repoID, installationID int64) (ns, name string, ok bool)

// Receiver verifies webhook signatures and dispatches events to the store.
type Receiver struct {
	secret        string
	store         Store
	resolve       RepoResolver
	materialize   func(ctx context.Context, ns, name string, number int, push *gitserver.PullRequestPush) error
	notify        func(ctx context.Context, ns, name string, prNumber int)
	checkActivity func(ctx context.Context, ns, name, commitSHA string)
	branchSync    func(ctx context.Context, ns, name, ref, after string)
	branchDelete  func(ctx context.Context, ns, name, ref, before string)
	tagSync       func(ctx context.Context, ns, name, tag, after string)
	ownBot        string
	isEcho        func(ctx context.Context, ns, name, ref, after string) bool
	installChange func(ctx context.Context, installationID int64)
	ruleChange    func(ctx context.Context, installationID int64, owner, repo string)
	repoStats     func(ctx context.Context, ns, name string, stats githubapp.RepoStats)
	onApplied     func(ns, name string)
	prRedirect    func(ctx context.Context, ns, name string, pr PullRequest) bool
	actionsFork   func(ctx context.Context, ns, name, sha string, suiteID int64) (fork, known bool)
	actionsCheck  func(ctx context.Context, ns, name string, ck Check)
	orgMember     func(ctx context.Context, ev OrgMemberEvent) error
	repoMoved     func(ctx context.Context, ns, name, owner, repo string) error
}

// WithRepositoryMoved registers the hook a `repository` delivery about a
// rename or transfer on GitHub is handed to, with the GitStack repo linked
// to that repository (found by its id, as every event is) and its owner
// and name on GitHub now. The HTTP wiring records them on the link, so
// GitStack's calls by name reach the repository and not one created at
// its old name. An error asks the worker to retry. Nil-safe.
func (r *Receiver) WithRepositoryMoved(fn func(ctx context.Context, ns, name, owner, repo string) error) *Receiver {
	r.repoMoved = fn
	return r
}

// WithOrgMembership registers the hook an `organization` delivery about one
// member (member_added, member_removed) is handed to. The HTTP wiring uses
// it to remove a membership GitHub added once GitHub says the person left
// the org. An error asks the worker to retry the delivery. Nil-safe: with
// none registered the event is acked.
func (r *Receiver) WithOrgMembership(fn func(ctx context.Context, ev OrgMemberEvent) error) *Receiver {
	r.orgMember = fn
	return r
}

// WithActionsProvenance registers the lookup that says whether a GitHub
// Actions check run's suite ran a fork's code: its workflow run's head
// repository is not the repo (githubapp.ActionsProvenance). A check_run
// delivery's suite can't say for Actions, so applyCheck asks it; with none
// registered, every Actions run is a fork's. known false (GitHub named no
// run of the suite yet) has applyCheck read the check again later
// (actionsLookupRetries).
func (r *Receiver) WithActionsProvenance(fn func(ctx context.Context, ns, name, sha string, suiteID int64) (fork, known bool)) *Receiver {
	r.actionsFork = fn
	return r
}

// WithActionsCheck registers the callback a GitHub Actions check run is
// handed to once stored, before WithCheckActivity's: the HTTP wiring ties
// a run a GitHub builder's check request started to that request.
// Nil-safe.
func (r *Receiver) WithActionsCheck(fn func(ctx context.Context, ns, name string, ck Check)) *Receiver {
	r.actionsCheck = fn
	return r
}

// WithPRRedirect registers the redirect a newly opened or reopened pull
// request is offered first: on a repo that takes contributions through lanes,
// it closes the PR with a comment pointing at them and reports true, and the
// PR is then not materialized into a review. Nil-safe.
func (r *Receiver) WithPRRedirect(fn func(ctx context.Context, ns, name string, pr PullRequest) bool) *Receiver {
	r.prRedirect = fn
	return r
}

func NewReceiver(secret string, store Store, resolve RepoResolver) *Receiver {
	return NewReceiverWithMaterializer(secret, store, resolve, nil)
}

// NewReceiverWithMaterializer builds a Receiver with a PR materializer hook.
// The hook is nil-safe: NewReceiver passes nil and PR events still upsert the
// projection. The HTTP wiring passes the real Materializer.Materialize so a
// pull_request event projects a synthetic review. push is the head move a
// pull_request event reports (parsePullRequestPush), nil for any other
// prompt.
func NewReceiverWithMaterializer(secret string, store Store, resolve RepoResolver, materialize func(ctx context.Context, ns, name string, number int, push *gitserver.PullRequestPush) error) *Receiver {
	return &Receiver{secret: secret, store: store, resolve: resolve, materialize: materialize}
}

// WithReviewActivity registers a nil-safe callback fired after a PR conversation
// comment, review, or inline review comment is persisted. The HTTP wiring uses
// it to publish an SSE event on the affected PR's review topic so synced comments
// update live. prNumber is the GitHub issue/PR number; the callback resolves it
// to a review and ignores non-PR numbers.
func (r *Receiver) WithReviewActivity(fn func(ctx context.Context, ns, name string, prNumber int)) *Receiver {
	r.notify = fn
	return r
}

func (r *Receiver) notifyReviewActivity(ctx context.Context, ns, name string, prNumber int) {
	if r.notify != nil && prNumber > 0 {
		r.notify(ctx, ns, name, prNumber)
	}
}

// WithCheckActivity registers a nil-safe callback fired after a check_run or
// status event is persisted, with the commit it reports on. The HTTP wiring
// uses it to re-evaluate the repo's automerge-enabled stacks, which a CI
// change can make eligible, and to tell the pages showing that commit.
// Replaces the inline automerge trigger the synchronous handler used to run.
func (r *Receiver) WithCheckActivity(fn func(ctx context.Context, ns, name, commitSHA string)) *Receiver {
	r.checkActivity = fn
	return r
}

// WithBranchSync registers a nil-safe callback fired after a push to a branch
// (deletions and tag pushes are dropped before it runs). The HTTP wiring uses
// it to fast-forward the repo's default branch in the bare repo from GitHub,
// keeping the land base current. It fires for every branch push; the callback
// decides which branches to act on.
func (r *Receiver) WithBranchSync(fn func(ctx context.Context, ns, name, ref, after string)) *Receiver {
	r.branchSync = fn
	return r
}

// WithTagSync registers a nil-safe callback fired after a push event
// creates or deletes a tag on GitHub (refs/tags/<tag>). after is the object
// the tag names on GitHub (a commit, or an annotated tag object), or
// zeroSHA for a deletion. It fires for GitStack's own tag pushes echoed
// back too: the callback tells those apart by the object, which GitStack
// already has. The HTTP wiring uses it to bring a tag made on GitHub into
// GitStack and to record a tag the two sides disagree on.
func (r *Receiver) WithTagSync(fn func(ctx context.Context, ns, name, tag, after string)) *Receiver {
	r.tagSync = fn
	return r
}

// WithBranchDelete registers a nil-safe callback fired when a push event
// deletes a branch on GitHub. before is the tip the branch had when GitHub
// deleted it, the value a forge-side compare-and-delete must expect so the
// forge never drops commits GitHub did not have. Tag deletions and deletions
// that carry no before tip are dropped before it runs. The HTTP wiring uses
// it to delete the forge's copy of a branch merged and deleted on GitHub; the
// callback decides which branches are safe to act on.
func (r *Receiver) WithBranchDelete(fn func(ctx context.Context, ns, name, ref, before string)) *Receiver {
	r.branchDelete = fn
	return r
}

// WithOwnPushes names the login the server's own GitHub App pushes as
// ("<slug>[bot]") and registers isEcho, which reports whether the forge
// already matches a push: after is reachable from the forge's ref (its tip
// or an ancestor of it), or, for a deletion (after zeroSHA), the forge lacks
// the branch. A push event from that login
// that isEcho confirms is dropped before the branch-sync and branch-delete
// hooks. GitStack's own mirror pushes (lands, resyncs, mirrored deletes) are
// nearly every push delivery, and each would otherwise cost a fetch under the
// repo lock for commits the forge made itself. The App's pushes are not all
// echoes, though: a pull request merged from GitStack with the App's token is
// pushed on GitHub by the App too, and the forge still has to take that merge
// commit, hence the check rather than a skip by sender alone. An empty login
// or nil isEcho drops nothing.
func (r *Receiver) WithOwnPushes(login string, isEcho func(ctx context.Context, ns, name, ref, after string) bool) *Receiver {
	r.ownBot, r.isEcho = login, isEcho
	return r
}

// ownEcho reports whether ev is the echo of a push GitStack made itself.
func (r *Receiver) ownEcho(ctx context.Context, ev pushEvent, inst int64) bool {
	if r.ownBot == "" || r.isEcho == nil || !strings.EqualFold(ev.Sender, r.ownBot) {
		return false
	}
	ns, name, ok := r.resolve(ctx, ev.RepoID, inst)
	if !ok {
		return false
	}
	after := ev.After
	if ev.Deleted {
		after = zeroSHA
	}
	return r.isEcho(ctx, ns, name, ev.Ref, after)
}

// WithInstallationChange registers a nil-safe callback fired on an installation
// or installation_repositories event. The HTTP wiring uses it to drop the
// cached installation token so a permission change (e.g. newly-granted
// Workflows access) takes effect immediately, without a server restart.
func (r *Receiver) WithInstallationChange(fn func(ctx context.Context, installationID int64)) *Receiver {
	r.installChange = fn
	return r
}

// WithRuleChange registers a nil-safe callback fired on a repository_ruleset,
// branch_protection_rule, or branch_protection_configuration (all of a repo's
// branch protection turned on or off) event. The HTTP wiring uses it to drop the cached
// branch protection reading so the repo home's "GitHub will refuse GitStack's
// pushes" banner follows a rule change right away. owner and repo are "" for
// an organization ruleset, which can cover any repo of the installation.
func (r *Receiver) WithRuleChange(fn func(ctx context.Context, installationID int64, owner, repo string)) *Receiver {
	r.ruleChange = fn
	return r
}

// WithRepoStats registers a nil-safe callback fired with the star count and
// visibility a delivery reports for a linked repo. It runs before the event
// is dispatched, for every event type that carries the repository object,
// including deliveries dispatch then drops (an echo of GitStack's own push,
// a star event). The HTTP wiring uses it to keep the repo's displayed star
// count current. A retried or late delivery can report an older count; the
// next delivery or the reconcile poll corrects it.
func (r *Receiver) WithRepoStats(fn func(ctx context.Context, ns, name string, stats githubapp.RepoStats)) *Receiver {
	r.repoStats = fn
	return r
}

// applyRepoStats hands the repo stats in body to the repo-stats hook.
func (r *Receiver) applyRepoStats(ctx context.Context, body []byte, inst int64) {
	if r.repoStats == nil {
		return
	}
	repoID, stats, ok := parseRepoStats(body)
	if !ok {
		return
	}
	ns, name, ok := r.resolve(ctx, repoID, inst)
	if !ok {
		return
	}
	r.repoStats(ctx, ns, name, stats)
}

// WithApplied registers a nil-safe callback fired once per delivery that
// actually landed: after the store write returned nil, or (for a branch push
// or deletion) after the branch-sync or branch-delete hook ran. The HTTP
// wiring uses it to meter one sync operation per inbound mirror event.
//
// It hangs here rather than off the RepoResolver deliberately. resolve is a
// repo-identity lookup that every branch calls BEFORE its store write, so a
// delivery whose write fails resolves again on each of the worker's five retry
// attempts -- metering there charged a namespace five operations for one event
// that never persisted. Fired from the success paths only, one delivery costs
// at most one operation, for good: webhook_events.delivery_id is UNIQUE with
// ON CONFLICT DO NOTHING, so a GitHub redelivery never re-enqueues.
//
// A branch deletion handed to the branch-delete hook counts as applied, the
// same unit as a branch push handed to the branch-sync hook: each hook decides
// for itself whether to move a ref (branch sync ignores every branch but the
// default one; branch delete keeps a branch that still has open reviews), and
// both run their ref work off the processing path, so the receiver meters the
// event it forwarded, not the ref that moved.
//
// Deliberately NOT fired on the paths that drop the event: an unresolved repo,
// a check with no commit SHA or check name, a push event for a non-branch ref
// or one that only echoes GitStack's own push (WithOwnPushes),
// a deletion with no before tip or no branch-delete hook wired, and
// check_suite/ping/unknown.
func (r *Receiver) WithApplied(fn func(ns, name string)) *Receiver {
	r.onApplied = fn
	return r
}

// applied fires the onApplied hook. Nil-safe, and never called on a path that
// dropped the event.
func (r *Receiver) applied(ns, name string) {
	if r.onApplied != nil {
		r.onApplied(ns, name)
	}
}

// Verify reports whether body carries a valid HMAC signature. Cheap; the async
// HTTP handler calls it before enqueuing so a bad-signature delivery is
// rejected without persisting anything.
func (r *Receiver) Verify(body []byte, signature string) bool {
	return r.validSignature(body, signature)
}

// Handle verifies the signature and applies one event, returning the HTTP
// status the caller should send. A nil error with status 200 means handled
// (including intentionally-dropped events for untracked repos). Used by the
// synchronous fallback path; the async path verifies in the handler and calls
// Process from the background worker.
func (r *Receiver) Handle(ctx context.Context, event string, body []byte, signature string) (int, error) {
	if !r.validSignature(body, signature) {
		return 401, fmt.Errorf("invalid signature")
	}
	return r.Process(ctx, event, body)
}

// Process parses and applies one already-verified event. The background webhook
// worker calls it after claiming a persisted delivery. A 400/500 status with a
// non-nil error tells the worker to retry; 200 with nil means handled.
func (r *Receiver) Process(ctx context.Context, event string, body []byte) (int, error) {
	// The installation the delivery came from: every repository lookup
	// below is for it alone. A body that does not parse fails its event's
	// own parse below.
	inst, _ := parseInstallationEvent(body)
	r.applyRepoStats(ctx, body, inst)
	switch event {
	case "issues":
		repoID, issue, err := parseIssueEvent(body)
		if err != nil {
			return 400, err
		}
		ns, name, ok := r.resolve(ctx, repoID, inst)
		if !ok {
			return 200, nil
		}
		issue.Namespace, issue.Name = ns, name
		if err := r.store.UpsertIssue(ctx, issue); err != nil {
			return 500, err
		}
		r.applied(ns, name)
		return 200, nil
	case "issue_comment":
		// Issue and PR conversation comments share gh_issue_comments, keyed by number.
		repoID, c, err := parseIssueCommentEvent(body)
		if err != nil {
			return 400, err
		}
		ns, name, ok := r.resolve(ctx, repoID, inst)
		if !ok {
			return 200, nil
		}
		c.Namespace, c.Name = ns, name
		if err := r.store.UpsertComment(ctx, c); err != nil {
			return 500, err
		}
		r.applied(ns, name)
		r.notifyReviewActivity(ctx, ns, name, c.IssueNumber)
		return 200, nil
	case "pull_request":
		repoID, pr, err := parsePullRequestEvent(body)
		if err != nil {
			return 400, err
		}
		ns, name, ok := r.resolve(ctx, repoID, inst)
		if !ok {
			return 200, nil
		}
		pr.Namespace, pr.Name = ns, name
		if err := r.store.UpsertPullRequest(ctx, pr); err != nil {
			return 500, err
		}
		push := parsePullRequestPush(body)
		if action := parsePullRequestAction(body); r.prRedirect != nil && (action == "opened" || action == "reopened") &&
			r.prRedirect(ctx, ns, name, pr) {
			r.applied(ns, name)
			return 200, nil
		}
		// A failed materialize is retried by the queue when the event
		// reports a push: this delivery is the only record of who pushed
		// it. Any other event is best-effort; the reconciliation poll is
		// the backstop.
		if r.materialize != nil {
			if err := r.materialize(ctx, ns, name, pr.Number, push); err != nil {
				if push != nil {
					return 500, fmt.Errorf("materialize pr %d: %w", pr.Number, err)
				}
				log.WarnContext(ctx, "githubinbound: pr materialize failed", "repo", ns+"/"+name, "pr", pr.Number, "err", err)
			}
		}
		r.applied(ns, name)
		return 200, nil
	case "pull_request_review":
		repoID, rev, err := parsePullRequestReviewEvent(body)
		if err != nil {
			return 400, err
		}
		ns, name, ok := r.resolve(ctx, repoID, inst)
		if !ok {
			return 200, nil
		}
		rev.Namespace, rev.Name = ns, name
		if err := r.store.UpsertPRReview(ctx, rev); err != nil {
			return 500, err
		}
		// A submitted review takes its author off GitHub's requested list,
		// and GitHub sends no pull_request event for that. Refresh the list
		// from the review event's PR object (before applied, so a retry
		// after a failed write still meters once) and re-materialize when
		// it changed, so the reviewer leaves their queue now rather than on
		// the next reconcile poll.
		reviewersChanged := false
		if reviewers, updatedAt, ok := parseReviewEventReviewers(body); ok && rev.PRNumber > 0 {
			changed, err := r.store.SetPullRequestRequestedReviewers(ctx, ns, name, rev.PRNumber, reviewers, updatedAt)
			if err != nil {
				return 500, err
			}
			reviewersChanged = changed
		}
		r.applied(ns, name)
		if reviewersChanged && r.materialize != nil {
			if err := r.materialize(ctx, ns, name, rev.PRNumber, nil); err != nil {
				log.WarnContext(ctx, "githubinbound: pr materialize after review failed", "repo", ns+"/"+name, "pr", rev.PRNumber, "err", err)
			}
		}
		r.notifyReviewActivity(ctx, ns, name, rev.PRNumber)
		return 200, nil
	case "pull_request_review_comment":
		repoID, c, err := parsePullRequestReviewCommentEvent(body)
		if err != nil {
			return 400, err
		}
		ns, name, ok := r.resolve(ctx, repoID, inst)
		if !ok {
			return 200, nil
		}
		c.Namespace, c.Name = ns, name
		if err := r.store.UpsertPRReviewComment(ctx, c); err != nil {
			return 500, err
		}
		r.applied(ns, name)
		r.notifyReviewActivity(ctx, ns, name, c.PRNumber)
		return 200, nil
	case "check_run":
		repoID, ck, err := parseCheckRunEvent(body)
		if err != nil {
			return 400, err
		}
		return r.applyCheck(ctx, repoID, inst, ck)
	case "status":
		repoID, ck, err := parseStatusEvent(body)
		if err != nil {
			return 400, err
		}
		return r.applyCheck(ctx, repoID, inst, ck)
	case "push":
		ev, err := parsePushEvent(body)
		if err != nil {
			return 400, err
		}
		if strings.HasPrefix(ev.Ref, "refs/tags/") {
			return r.applyTagPush(ctx, ev, inst), nil
		}
		if !strings.HasPrefix(ev.Ref, "refs/heads/") || r.ownEcho(ctx, ev, inst) {
			return 200, nil
		}
		branch := strings.TrimPrefix(ev.Ref, "refs/heads/")
		if stackref.IsLaneKey(branch) {
			// "@<ulid>/<branch>" is how GitStack names a contributor's lane;
			// an owner branch spelled that way would collide with one.
			log.WarnContext(ctx, "githubinbound: ignoring a push to a branch whose name starts with @ (reserved for lanes)", "ref", ev.Ref)
			return 200, nil
		}
		if gitserver.IsPRBranch(branch) {
			// Only the materializer writes the forge's gh-pr/<n> branches; a
			// GitHub branch of that name neither moves nor deletes one.
			log.WarnContext(ctx, "githubinbound: ignoring a push to a branch under gh-pr/ (reserved for pull requests)", "ref", ev.Ref)
			return 200, nil
		}
		if ev.Deleted || ev.After == zeroSHA {
			return r.applyBranchDelete(ctx, ev, inst), nil
		}
		if ev.After == "" {
			return 200, nil
		}
		ns, name, ok := r.resolve(ctx, ev.RepoID, inst)
		if !ok {
			return 200, nil
		}
		if r.branchSync != nil {
			r.branchSync(ctx, ns, name, ev.Ref, ev.After)
		}
		r.applied(ns, name)
		return 200, nil
	case "installation", "installation_repositories":
		installationID, err := parseInstallationEvent(body)
		if err != nil {
			return 400, err
		}
		if r.installChange != nil && installationID != 0 {
			r.installChange(ctx, installationID)
		}
		return 200, nil
	case "repository_ruleset", "branch_protection_rule", "branch_protection_configuration":
		installationID, owner, repo, err := parseProtectionEvent(body)
		if err != nil {
			return 400, err
		}
		if r.ruleChange != nil && installationID != 0 {
			r.ruleChange(ctx, installationID, owner, repo)
		}
		return 200, nil
	case "organization":
		ev, ok, err := parseOrgMemberEvent(body)
		if err != nil {
			return 400, err
		}
		if !ok || r.orgMember == nil {
			return 200, nil
		}
		if err := r.orgMember(ctx, ev); err != nil {
			return 500, err
		}
		return 200, nil
	case "repository":
		repoID, owner, repo, ok, err := parseRepositoryMoved(body)
		if err != nil {
			return 400, err
		}
		if !ok || r.repoMoved == nil {
			return 200, nil
		}
		ns, name, found := r.resolve(ctx, repoID, inst)
		if !found {
			return 200, nil
		}
		if err := r.repoMoved(ctx, ns, name, owner, repo); err != nil {
			return 500, err
		}
		return 200, nil
	case "check_suite", "ping", "star":
		// A star event's only news is the count applyRepoStats recorded.
		return 200, nil
	default:
		return 200, nil
	}
}

// applyBranchDelete hands a branch deletion to the branch-delete hook. It is
// dropped when no hook is wired or the event carries no before tip, since the
// hook's compare-and-delete would have nothing to compare against. Always 200:
// nothing here is worth a retry.
func (r *Receiver) applyBranchDelete(ctx context.Context, ev pushEvent, inst int64) int {
	if r.branchDelete == nil || ev.Before == "" || ev.Before == zeroSHA {
		return 200
	}
	ns, name, ok := r.resolve(ctx, ev.RepoID, inst)
	if !ok {
		return 200
	}
	r.branchDelete(ctx, ns, name, ev.Ref, ev.Before)
	r.applied(ns, name)
	return 200
}

// applyTagPush hands a tag create or delete to the tag-sync hook. Always
// 200: the hook is best effort, and `gs repo pull-github --tags` backstops a
// delivery it missed.
func (r *Receiver) applyTagPush(ctx context.Context, ev pushEvent, inst int64) int {
	tag := strings.TrimPrefix(ev.Ref, "refs/tags/")
	after := ev.After
	if ev.Deleted {
		after = zeroSHA
	}
	if r.tagSync == nil || tag == "" || after == "" {
		return 200
	}
	ns, name, ok := r.resolve(ctx, ev.RepoID, inst)
	if !ok {
		return 200
	}
	r.tagSync(ctx, ns, name, tag, after)
	r.applied(ns, name)
	return 200
}

// actionsLookupRetries is how long applyCheck waits, in turn, before it
// reads again a GitHub Actions check run whose suite GitHub named no run
// of yet. GitHub lists a workflow run a few seconds after it starts, so a
// run's first events usually find none; until a read does, the run counts
// as a fork's and answers no check request.
var actionsLookupRetries = []time.Duration{3 * time.Second, 10 * time.Second, 30 * time.Second}

// actionsRetryTimeout bounds one delayed read of a check run.
const actionsRetryTimeout = 30 * time.Second

func (r *Receiver) applyCheck(ctx context.Context, repoID, inst int64, ck Check) (int, error) {
	return r.applyCheckAttempt(ctx, repoID, inst, ck, 0)
}

// applyCheckAttempt is applyCheck's attempt-th read of ck. A read whose
// Actions suite had no answer stores the check as a fork's, which fails
// closed, and reads it again after actionsLookupRetries[attempt], off the
// delivery worker so other deliveries don't wait. A newer event of the
// run, or a newer run, wins over the delayed read: the stores keep the
// newest report.
func (r *Receiver) applyCheckAttempt(ctx context.Context, repoID, inst int64, ck Check, attempt int) (int, error) {
	ns, name, ok := r.resolve(ctx, repoID, inst)
	if !ok {
		return 200, nil
	}
	if ck.CommitSHA == "" || ck.CheckName == "" {
		log.Debug("githubinbound: check missing sha or name, dropping")
		return 200, nil
	}
	ck.Namespace, ck.Name = ns, name
	known := true
	if ck.ActionsSuiteID != 0 {
		ck.FromFork = true
		if r.actionsFork != nil {
			ck.FromFork, known = r.actionsFork(ctx, ns, name, ck.CommitSHA, ck.ActionsSuiteID)
		}
	}
	if !known && attempt < len(actionsLookupRetries) {
		retry := context.WithoutCancel(ctx)
		time.AfterFunc(actionsLookupRetries[attempt], func() {
			ctx, cancel := context.WithTimeout(retry, actionsRetryTimeout)
			defer cancel()
			if _, err := r.applyCheckAttempt(ctx, repoID, inst, ck, attempt+1); err != nil {
				log.WarnContext(ctx, "githubinbound: read an Actions check run again", "repo", ns+"/"+name,
					"check", ck.CheckName, "attempt", attempt+1, "err", err)
			}
		})
	}
	if err := r.store.UpsertCheck(ctx, ck); err != nil {
		return 500, err
	}
	r.applied(ns, name)
	if ck.ActionsSuiteID != 0 && r.actionsCheck != nil {
		r.actionsCheck(ctx, ns, name, ck)
	}
	if r.checkActivity != nil {
		r.checkActivity(ctx, ns, name, ck.CommitSHA)
	}
	return 200, nil
}

func (r *Receiver) validSignature(body []byte, signature string) bool {
	return VerifySignature(r.secret, body, signature)
}

// VerifySignature reports whether signature is a valid GitHub
// X-Hub-Signature-256 HMAC of body under secret. Exposed so the HTTP handler
// can verify a delivery before enqueuing it without constructing a Receiver.
func VerifySignature(secret string, body []byte, signature string) bool {
	if secret == "" || signature == "" {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(want), []byte(signature))
}
