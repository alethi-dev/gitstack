package server

import (
	"context"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

// "Your queue": the dashboard's list of things that need the viewer, derived
// from review and branch state rather than reviewer assignment alone, so it
// works for a solo developer too. Each open stack is evaluated once per
// request (evaluateDashboardRepo) and yields both the queue items and the
// per-stack status the repo table's stack chips show.

// queueReason is why an item is in the queue. The order is the priority: a
// stack or review appears once, under its first matching reason, and the
// queue sorts by reason before recency.
type queueReason int

const (
	// reasonLand: the viewer's stack passes the landing gate.
	reasonLand queueReason = iota
	// reasonFail: the top review of the viewer's stack has failing checks.
	reasonFail
	// reasonUncovered: the viewer's branch has commits no review covers.
	reasonUncovered
	// reasonRequested: the viewer is a requested reviewer and hasn't
	// approved.
	reasonRequested
	// reasonUpdated: the review changed since the viewer's LGTM.
	reasonUpdated
	// reasonContribution: a contributor's lane review in a repo the viewer
	// can write that no one who counts has LGTM'd.
	reasonContribution
	// reasonUnreviewed: someone else's review in a repo the viewer owns has
	// sat without an LGTM for a day and the approval policy still wants one.
	reasonUnreviewed
)

// unreviewedAfter is how long a review in a repo the viewer owns may wait
// without an LGTM before it lands in their queue.
const unreviewedAfter = 24 * time.Hour

// queueItem is one queue entry before rendering.
type queueItem struct {
	Reason    queueReason
	At        time.Time // what the card's age counts from
	Repo      *registry.Repo
	Branch    string
	ReviewID  string // "" for a stack- or branch-level item
	Title     string
	TitleURL  string
	Detail    string
	Action    string
	ActionURL string
}

// Stack statuses for the repo table's chips, in chip sort order.
const (
	stackStatusNeedsYou = views.DashboardStackNeedsYou
	stackStatusFailing  = views.DashboardStackFailing
	stackStatusPending  = views.DashboardStackPending
	stackStatusReview   = views.DashboardStackReview
	stackStatusReady    = views.DashboardStackReady
)

// stackStatusRank orders chips: stacks that need the viewer first.
var stackStatusRank = map[string]int{
	stackStatusNeedsYou: 0,
	stackStatusFailing:  1,
	stackStatusPending:  2,
	stackStatusReview:   3,
	stackStatusReady:    4,
}

// stackView is one open stack's evaluated state, for a repo-table chip and
// a stacks page row.
type stackView struct {
	Branch   string
	Title    string
	URL      string // the stack's first review needing attention
	Status   string
	Reviews  int
	Approved int
	// LGTMd counts the reviews that meet the approval policy with at least
	// one LGTM: what the "approved" counts show. A policy that needs no LGTM
	// approves reviews nobody looked at, so Approved can exceed it.
	LGTMd int
	At    time.Time
	// Mine marks a stack the viewer authored.
	Mine bool
	// Muted marks a stack in a repo the viewer keeps out of their queue
	// (queue_mutes.go): it is neither waiting on them nor one they wait on.
	Muted bool
	// Entries are the stack's reviews bottom-up as the repo home's stack
	// rows and cards read them: LGTM, whether each waits on the viewer, and
	// the top review's CI.
	Entries []views.RepoHomeReview
	// Author is the base review's author ULID, AuthorName how a queue card
	// names them (queueAuthor); Created is when the base review was
	// created.
	Author     string
	AuthorName string
	Created    time.Time
	// NeedsYou: some review waits on the viewer (the queue's reviewer
	// reasons). Ready: the stack passes the landing gate as a whole.
	// NeedsRebase: some review has a pending rebase. TopCheck is the top
	// review's CI roll-up, which speaks for the stack.
	NeedsYou    bool
	Ready       bool
	NeedsRebase bool
	TopCheck    checks.State
	// Approval is what the lowest unapproved review still needs under the
	// approval policy ("R3: needs 1 more LGTM (1 of 2)"); "" when every
	// review is approved. ApprovalShort is its status-column form ("Needs
	// 1 more LGTM", "Waiting on dev2"), "" for the default "needs an LGTM".
	Approval      string
	ApprovalShort string
	// WaitingOn names the requested reviewers of the lowest unapproved
	// review who have not given it an active LGTM, as handles. Requested
	// reports that some unapproved review has a requested reviewer at all.
	WaitingOn []string
	Requested bool
	// Bypass: the stack is the viewer's, some review is unapproved, and the
	// viewer may land past the approval policy (a repo owner, unless the
	// policy.star sets OWNERS_BYPASS = False, or a site admin), so its
	// approvals do not hold it back for them; its status follows its
	// checks.
	Bypass bool
}

// dashboardRepoState is everything the evaluation reads for one repo: the
// cached git facts plus the live LGTM and CI state of its open reviews.
type dashboardRepoState struct {
	Rec   *registry.Repo
	Facts *repoFacts
	// LGTM maps review id to reviewer ULID to that reviewer's LGTM state.
	LGTM map[string]map[string]projection.LGTM
	// Checks maps a review tip SHA to its reported checks.
	Checks map[string][]checks.Check
	// ChecksWired reports that check ingestion is configured at all; an
	// enabled check policy without it can never pass (the land gate fails
	// closed the same way).
	ChecksWired bool
	// ResolveUser resolves requested reviewers (stored as ULIDs or
	// handles) for the approval policy; nil takes entries as ULIDs.
	ResolveUser func(entry string) (ulid, handle string, ok bool)
	// OrgMembers are the members of the org that owns the repo whose LGTM
	// the approval policy counts (orgApprovers); nil for a personal repo.
	OrgMembers []registry.OrgMember
	// OrgMembersErr is the error of OrgMembers' read: with one, no one is
	// the repo's only owner (reviewpolicy.ApprovalInput.OrgMembersUnread).
	OrgMembersErr error
	// PRAuthors lists, by review id, the accounts linked to a PR-synced
	// review's GitHub author (readPRAuthors): its authors with AuthorULID,
	// whose LGTM does not count on it.
	PRAuthors map[string][]string
	// Users is the users the evaluation names, read for every repo at once
	// (loadDashboardUsers); nil reads each alone.
	Users *dashboardUsers
	// Scripts runs each review's policy.star (factsScripts); nil runs
	// none.
	Scripts scriptsOf
	// Requested reads the repo's builders and their requests on the
	// stacks' tips, once, which a policy.star's checks gate on
	// (checkpolicy.EvaluateRequested); nil reads none.
	Requested func() (checks.BuilderRequests, error)
	// ReadyOnly shows the viewer only the ready reviews of other people's
	// stacks (docs/design/2026-12-05-policy-star-checks.md, The ready
	// line): the dashboard and the queue, whose cards are how requested
	// reviewers learn of a review, so a review notifies them when it
	// becomes ready. The viewer's own stacks show whole, as do pages
	// about one repo's stacks.
	ReadyOnly bool
	// GitHubPRs is the viewer's GitHub activity on the repo's imported PRs,
	// by review id; nil when their PR queue mode does not need it
	// (dashboard_queue_github.go).
	GitHubPRs map[string]githubinbound.PRQueueActivity
}

// authors is who counts as rv's author (reviewpolicy.ReviewAuthors): its
// AuthorULID and its PR author's accounts.
func (st dashboardRepoState) authors(rv *store.Review) []string {
	return reviewpolicy.ReviewAuthors(rv, st.PRAuthors[rv.ReviewID])
}

// evaluateDashboardRepo evaluates every open stack and uncovered branch in
// one repo for viewer: the queue items it contributes and the per-stack chip
// states. handleOf renders a user ULID as a handle. A nil viewer (a logged-out
// visitor on an org home) gets the chip states alone: nothing is theirs or
// waits on them.
func evaluateDashboardRepo(viewer *users.User, st dashboardRepoState, handleOf func(string) string, now time.Time) ([]queueItem, []stackView) {
	if st.Rec == nil || st.Facts == nil {
		return nil, nil
	}
	if viewer == nil {
		viewer = &users.User{}
	}
	signedIn := viewer.ULID != ""
	rec := st.Rec
	canWrite := authz.CanWrite(viewer, rec)
	// A site admin's queue is not every repo's: only owning the repo
	// lists its unreviewed reviews.
	ownsRepo := reviewpolicy.IsRepoOwner(rec, &users.User{ULID: viewer.ULID, OrgMemberships: viewer.OrgMemberships})
	approver := reviewpolicy.ApproverOf(viewer)
	policy := st.Facts.landingPolicy()

	var items []queueItem
	var stacks []stackView
	handled := map[string]bool{}
	for _, stack := range st.Facts.Stacks {
		reviews := stack.Reviews
		if st.ReadyOnly && !(signedIn && len(reviews) > 0 && reviews[0].AuthorULID == viewer.ULID) {
			reviews = readyPrefix(stack)
		}
		if len(reviews) == 0 {
			continue
		}
		title := dashboardStackTitle(stack)
		// OWNERS_BYPASS is the same for every review, so the bottom
		// review's script run answers for the stack.
		bypasses := signedIn && canWrite && reviewpolicy.Bypasses(policy, rec, approver, st.Scripts.of(reviews[0]).Script)
		// approved is the approval policy's verdict with no owner bypass,
		// the same for every viewer: what a chip's fill and the approved
		// counts show.
		approved := make([]bool, len(reviews))
		approvals := make([]reviewpolicy.ApprovalStatus, len(reviews))
		nApproved, nLGTMd := 0, 0
		needsRebase := false
		approvalNoteText, approvalShort := "", ""
		var waitingOn []string
		requested := false
		var latestAt time.Time
		for i, rv := range reviews {
			approvals[i] = factsApproval(rec, st.Facts, st.LGTM, st.ResolveUser, st.OrgMembers, st.OrgMembersErr, st.PRAuthors, st.Scripts, rv, nil, false)
			approved[i] = approvals[i].Approved()
			if approved[i] {
				nApproved++
				if approvals[i].LGTMs > 0 {
					nLGTMd++
				}
			} else {
				requested = requested || len(rv.ReviewerULIDs) > 0
				if approvalNoteText == "" {
					approvalNoteText = rv.ReviewID + ": " + approvals[i].Summary()
					approvalShort = approvalStatusShort(approvals[i])
					waitingOn = append(pendingReviewers(rv, st.authors(rv), st.LGTM[rv.ReviewID], st.ResolveUser, handleOf),
						pendingGroups(st, rv)...)
				}
			}
			if at := reviewLatestAt(rv); at.After(latestAt) {
				latestAt = at
			}
			needsRebase = needsRebase || rv.NeedsRebase
		}
		// Only the top review's CI speaks for the stack. CI runs on whatever
		// was the top when a push landed, so a lower review's own tip keeps
		// the stale results from when it was the top; the land gate checks
		// only the batch boundary.
		top := len(reviews) - 1
		topCheck := checks.RollUp(st.Checks[reviewTip(reviews[top])])
		approvedLabel := strconv.Itoa(nLGTMd) + " of " + strconv.Itoa(len(reviews)) + " approved"

		// The land gate from the viewer's seat: the longest bottom prefix
		// the land policy would accept (role rule, the approval policy for
		// this viewer, which an owner may bypass, no pending rebase), then
		// the required-check policy on that prefix's top tip, the batch
		// boundary a land would check. A prefix that changes policy.star
		// lands past a policy.star failing on its reviews when the viewer
		// is an owner (the fix, ScriptFix), so a prefix that fails without
		// it may land once a longer one carries the fix.
		landable := 0
		okPlain, okFix, fix := true, true, false
		for i, rv := range reviews {
			ok := !rv.NeedsRebase && reviewpolicy.CanLandReview(rec, rv, viewer, canWrite)
			plain, withFix := false, false
			if ok {
				st0 := factsApproval(rec, st.Facts, st.LGTM, st.ResolveUser, st.OrgMembers, st.OrgMembersErr, st.PRAuthors, st.Scripts, rv, approver, false)
				plain, withFix = st0.Approved(), st0.Approved()
				if !plain && st0.ScriptFailed {
					withFix = factsApproval(rec, st.Facts, st.LGTM, st.ResolveUser, st.OrgMembers, st.OrgMembersErr, st.PRAuthors, st.Scripts, rv, approver, true).Approved()
				}
			}
			okPlain, okFix = okPlain && plain, okFix && withFix
			if pc, has := st.Facts.policyChange(rv.ReviewID); has && pc.TouchesScript {
				fix = true
			}
			if (fix && okFix) || (!fix && okPlain) {
				landable = i + 1
			}
			if !okFix {
				break
			}
		}
		gateOK := landable > 0 && dashboardChecksAllowLand(st, reviews[:landable])

		// Reviewer-side reasons, one per review of someone else's.
		needsYou := false
		entry := make([]views.RepoHomeReview, len(reviews))
		for i, rv := range reviews {
			entry[i] = views.RepoHomeReview{ReviewID: rv.ReviewID, Title: rv.Title, URL: dashboardReviewURL(rec, rv.ReviewID),
				PRNumber: prNumber(rv.Origin, rv.OriginRef), TipSHA: reviewTip(rv),
				HasLGTM: approved[i], LGTMs: approvals[i].LGTMs, Approval: approvalNote(approvals[i])}
			// Nothing of the viewer's own waits on them, a pull request
			// they wrote on GitHub included.
			if !signedIn || rv.AuthorULID == viewer.ULID || reviewpolicy.IsPRAuthor(rv, viewer.GitHubID, viewer.GitHubLogin) {
				continue
			}
			item, ok := reviewerQueueItem(viewer, st, rv, ownsRepo, canWrite, approved[i], approvedLabel, handleOf, now)
			if !ok {
				continue
			}
			item.Repo, item.Branch = rec, stack.Branch
			items = append(items, item)
			entry[i].NeedsViewer = true
			needsYou = true
		}
		entry[top].CheckState = string(topCheck)
		// A stack opens on its first review needing attention, by the same
		// rule as the repo home's stack rows.
		stackURL := entry[0].URL
		if r, ok := views.StackEntryReview(entry); ok {
			stackURL = r.URL
		}

		// Author-side reasons, one card per branch.
		author := reviews[0].AuthorULID
		mine := signedIn && author == viewer.ULID
		if mine {
			switch {
			case gateOK:
				detail := approvedLabel
				if dashboardTopChecksPassed(st, reviews[:landable]) {
					detail += " · checks passed"
				}
				// The boundary review's Land button lands the whole
				// landable prefix.
				items = append(items, queueItem{
					Reason: reasonLand, At: latestAt, Repo: rec, Branch: stack.Branch,
					Title: title, TitleURL: stackURL, Detail: detail,
					Action: dashboardLandAction(reviews, landable), ActionURL: dashboardReviewURL(rec, reviews[landable-1].ReviewID),
				})
				handled[stack.Branch] = true
			case topCheck == checks.StateFailure:
				rv := reviews[top]
				items = append(items, queueItem{
					Reason: reasonFail, At: latestAt, Repo: rec, Branch: stack.Branch, ReviewID: rv.ReviewID,
					Title: title, TitleURL: stackURL, Detail: "checks failed on " + rv.ReviewID,
					Action: "View checks", ActionURL: dashboardReviewURL(rec, rv.ReviewID),
				})
				handled[stack.Branch] = true
			}
		}

		// Ready: the viewer could land the whole stack now, or every review
		// has an LGTM and the top's checks pass. A pending rebase blocks
		// either way.
		allApproved := nApproved == len(reviews)
		ready := !needsRebase && ((mine && gateOK && landable == len(reviews)) ||
			(allApproved && dashboardChecksAllowLand(st, reviews[:top+1])))
		status := stackStatusReview
		switch {
		case needsYou:
			status = stackStatusNeedsYou
		case topCheck == checks.StateFailure:
			status = stackStatusFailing
		case topCheck == checks.StatePending:
			status = stackStatusPending
		case ready:
			status = stackStatusReady
		}
		created, _ := time.Parse(time.RFC3339, reviews[0].CreatedAt)
		stacks = append(stacks, stackView{
			Branch: stack.Branch, Title: title, URL: stackURL, Status: status,
			Reviews: len(reviews), Approved: nApproved, LGTMd: nLGTMd, At: latestAt, Mine: mine,
			Entries: entry, Author: author, AuthorName: queueAuthor(reviews[0], handleOf), Created: created,
			NeedsYou: needsYou, Ready: ready, NeedsRebase: needsRebase, TopCheck: topCheck,
			Approval: approvalNoteText, ApprovalShort: approvalShort,
			WaitingOn: waitingOn, Requested: requested,
			Bypass: mine && bypasses && nApproved < len(reviews),
		})
	}

	// Commits pushed above the stack on the viewer's own branches.
	for branch, u := range st.Facts.Uncovered {
		if !signedIn || handled[branch] || u.AuthorULID != viewer.ULID || u.Segment.CommitCount == 0 {
			continue
		}
		items = append(items, queueItem{
			Reason: reasonUncovered, At: u.TipAt, Repo: rec, Branch: branch,
			Title:    pluralCount(u.Segment.CommitCount, "commit", "commits") + " on " + views.StackLabelOf(branch, handleOf),
			TitleURL: dashboardUncoveredURL(rec, branch, handleOf), Detail: "pushed, not in a review",
			Action: "Create review", ActionURL: dashboardUncoveredURL(rec, branch, handleOf),
		})
	}
	sort.SliceStable(stacks, func(i, j int) bool {
		a, b := stacks[i], stacks[j]
		if stackStatusRank[a.Status] != stackStatusRank[b.Status] {
			return stackStatusRank[a.Status] < stackStatusRank[b.Status]
		}
		return a.At.After(b.At)
	})
	return items, stacks
}

// readyPrefix is the stack's ready reviews, bottom first. They are a
// prefix of the stack, as the line is, except that a review synced from a
// pull request is ready on its own (store.ReadyFlags), and the prefix
// stops at the first review that is not ready.
func readyPrefix(stack stackFacts) []*store.Review {
	n := 0
	for _, ready := range stack.ready() {
		if !ready {
			break
		}
		n++
	}
	return stack.Reviews[:n]
}

// reviewerQueueItem decides whether someone else's review needs the viewer:
// they were asked to review it and haven't approved, it changed since they
// approved, or it has sat unreviewed in a repo they own. approved is the
// approval policy's verdict on rv: a review the policy already approves
// (no policy.star, the default) never counts as waiting on an owner's review.
func reviewerQueueItem(viewer *users.User, st dashboardRepoState, rv *store.Review, ownsRepo, canWrite, approved bool, approvedLabel string, handleOf func(string) string, now time.Time) (queueItem, bool) {
	reviewURL := dashboardReviewURL(st.Rec, rv.ReviewID)
	title := rv.Title
	if title == "" {
		title = rv.ReviewID
	}
	item := queueItem{At: reviewLatestAt(rv), ReviewID: rv.ReviewID, Title: title, TitleURL: reviewURL, ActionURL: reviewURL}
	if it, in, decided := githubPRQueueItem(viewer, st, rv, item, now); decided {
		return it, in
	}
	state := st.LGTM[rv.ReviewID]
	mine, hasMine := state[viewer.ULID]
	latest := reviewLatestNum(rv)
	switch {
	case (isRequestedReviewer(rv, viewer) && (!hasMine || mine.Status != "active")) || groupWaitsOnViewer(st, rv, viewer):
		item.Reason = reasonRequested
		item.Detail = "from " + queueAuthor(rv, handleOf) + " · " + approvedLabel
		item.Action = "Review " + rv.ReviewID
	case hasMine && lgtmOutdated(mine, rv):
		item.Reason = reasonUpdated
		item.Detail = "patchset " + strconv.Itoa(latest) + ", you approved " + strconv.Itoa(mine.GrantedAtPatchset)
		item.Action = "Re-review " + rv.ReviewID
	case canWrite && refs.IsLaneKey(rv.BranchName) && !hasCountedLGTM(st, state, rv):
		// A contribution waits on a maintainer even when the policy
		// approves it with no LGTM: only a writer starts its land.
		item.Reason = reasonContribution
		owner, _, _ := strings.Cut(views.StackLabelOf(rv.BranchName, handleOf), "/")
		item.Detail = "from " + owner + " · " + approvedLabel
		item.Action = "Review " + rv.ReviewID
	case ownsRepo && !approved && !hasNonAuthorLGTM(state, st.authors(rv)) && now.Sub(item.At) >= unreviewedAfter:
		item.Reason = reasonUnreviewed
		item.Detail = "by " + queueAuthor(rv, handleOf) + " · no LGTM in " + strconv.Itoa(int(now.Sub(item.At)/(24*time.Hour))) + "d"
		item.Action = "Review " + rv.ReviewID
	default:
		return queueItem{}, false
	}
	return item, true
}

// dashboardLandAction labels the Land button of a stack whose bottom
// landable reviews the viewer may land: the whole stack, or the prefix by
// its review ids ("Land R22", "Land R22-R23").
func dashboardLandAction(reviews []*store.Review, landable int) string {
	switch {
	case landable >= len(reviews):
		return "Land stack"
	case landable == 1:
		return "Land " + reviews[0].ReviewID
	default:
		return "Land " + reviews[0].ReviewID + "-" + reviews[landable-1].ReviewID
	}
}

// pendingReviewers names rv's requested reviewers, other than its authors
// (dashboardRepoState.authors), who hold no active LGTM on it. Entries are
// ULIDs or handles (see isRequestedReviewer); resolve maps either to a user
// when it can.
func pendingReviewers(rv *store.Review, authors []string, lgtms map[string]projection.LGTM, resolve func(string) (string, string, bool), handleOf func(string) string) []string {
	var out []string
	seen := map[string]bool{}
	for _, entry := range rv.ReviewerULIDs {
		id, handle := entry, ""
		if resolve != nil {
			if u, h, ok := resolve(entry); ok {
				id, handle = u, h
			}
		}
		switch {
		case handle != "":
		case len(id) == 26: // an unresolved ULID
			handle = handleOf(id)
		default: // a handle as typed
			handle = id
		}
		if slices.Contains(authors, id) || seen[id] || lgtms[id].Status == "active" {
			continue
		}
		seen[id] = true
		out = append(out, handle)
	}
	return out
}

// requestedGroups judges the groups rv requests (reviewpolicy.GroupRequests),
// their members read from its policy.star run when the base has one.
func requestedGroups(st dashboardRepoState, rv *store.Review) []reviewpolicy.GroupRequest {
	if len(rv.ReviewerGroups) == 0 {
		return nil
	}
	var groups []policyscript.Group
	if fn := st.Scripts.of(rv).Script; fn != nil {
		if res, err := fn(); err == nil {
			groups = res.Groups
		}
	}
	gin := reviewpolicy.GroupsInput{Repo: st.Rec, OrgMembers: st.OrgMembers, Resolve: st.ResolveUser, Groups: groups}
	return reviewpolicy.GroupRequests(gin, rv, st.LGTM[rv.ReviewID], st.authors(rv))
}

// groupWaitsOnViewer reports whether a group rv requests waits on viewer,
// one of its members who could meet it: every member has the review in
// their queue until one member's LGTM meets the request, and again once a
// content patchset clears that LGTM.
func groupWaitsOnViewer(st dashboardRepoState, rv *store.Review, viewer *users.User) bool {
	for _, g := range requestedGroups(st, rv) {
		if g.Waits() && slices.Contains(g.Eligible, viewer.ULID) {
			return true
		}
	}
	return false
}

// pendingGroups names the groups rv requests that no member's LGTM has
// met yet.
func pendingGroups(st dashboardRepoState, rv *store.Review) []string {
	var out []string
	for _, g := range requestedGroups(st, rv) {
		if g.Waits() {
			out = append(out, g.Name)
		}
	}
	return out
}

// queueAuthor names who wrote rv on a queue card. A review mirrored from a
// GitHub PR is authored by the server's bot, so it names the PR's author by
// their GitHub login instead (a login, not a GitStack handle).
func queueAuthor(rv *store.Review, handleOf func(string) string) string {
	if rv.OriginAuthor != "" {
		return rv.OriginAuthor + " on GitHub"
	}
	return handleOf(rv.AuthorULID)
}

// isRequestedReviewer reports whether rv names viewer as a reviewer. The
// list is meant to hold ULIDs, but gs review reviewers --add stores whatever
// the author typed, usually a handle, so both spellings count. A review
// mirrored from a GitHub PR lists the PR's requested reviewers as ULIDs
// (see the PR materializer's mergePRReviewers).
func isRequestedReviewer(rv *store.Review, viewer *users.User) bool {
	for _, r := range rv.ReviewerULIDs {
		if r == viewer.ULID || (viewer.Handle != "" && strings.EqualFold(r, viewer.Handle)) {
			return true
		}
	}
	return false
}

// lgtmOutdated reports whether the viewer's LGTM predates new content: it was
// granted at an older patchset, is still active or was withdrawn by the
// server's sticky-LGTM reset (a revising push), and a later patchset changed
// content. Patchsets that only rebase (restacks after a land) keep an LGTM
// by design and don't count, or every land would flood reviewers' queues.
func lgtmOutdated(l projection.LGTM, rv *store.Review) bool {
	if l.GrantedAtPatchset <= 0 || l.GrantedAtPatchset >= reviewLatestNum(rv) {
		return false
	}
	if l.Status != "active" && l.ClientKind != "system" {
		return false // the viewer withdrew it themselves
	}
	for _, ps := range rv.Patchsets {
		if ps.Num > l.GrantedAtPatchset && ps.Kind != store.PatchsetKindRebase {
			return true
		}
	}
	return false
}

// hasNonAuthorLGTM reports an active LGTM from anyone but the authors.
func hasNonAuthorLGTM(state map[string]projection.LGTM, authors []string) bool {
	for reviewer, l := range state {
		if !slices.Contains(authors, reviewer) && l.Status == "active" {
			return true
		}
	}
	return false
}

// dashboardChecksAllowLand mirrors the land handler's CI gate
// (checksAllowLand) on a land of batch, a stack's bottom-up prefix: a
// disabled policy passes; an enabled one needs its required checks (with a
// policy.star, the batch's check(...) names, batchChecksPolicy) green on
// the exact batch-boundary tip, the batch's top.
func dashboardChecksAllowLand(st dashboardRepoState, batch []*store.Review) bool {
	policy := batchChecksPolicy(st.Facts, st.Scripts, batch)
	if !policy.Enabled {
		return true
	}
	if !st.ChecksWired {
		return false
	}
	top := reviewTip(batch[len(batch)-1])
	var br checks.BuilderRequests
	if policy.Requested() && st.Requested != nil {
		var err error
		if br, err = st.Requested(); err != nil {
			return false
		}
	}
	return checkpolicy.EvaluateFor(policy, st.Checks[top], br, top).State == checkpolicy.StateSuccess
}

// dashboardTopChecksPassed reports whether the boundary tip of batch has
// green checks to point at: the required ones when a policy is on, else
// any reported.
func dashboardTopChecksPassed(st dashboardRepoState, batch []*store.Review) bool {
	if batchChecksPolicy(st.Facts, st.Scripts, batch).Enabled {
		return dashboardChecksAllowLand(st, batch)
	}
	return checks.RollUp(st.Checks[reviewTip(batch[len(batch)-1])]) == checks.StateSuccess
}

// dashboardStackTitle names a stack: the first line of its description, else
// its base review's title, else the branch.
func dashboardStackTitle(stack stackFacts) string {
	if stack.Description != "" {
		return stack.Description
	}
	if len(stack.Reviews) > 0 && stack.Reviews[0].Title != "" {
		return stack.Reviews[0].Title
	}
	return stack.Branch
}

func reviewTip(rv *store.Review) string {
	if rv == nil || len(rv.Patchsets) == 0 {
		return ""
	}
	latest := rv.Patchsets[0]
	for _, ps := range rv.Patchsets {
		if ps.Num > latest.Num {
			latest = ps
		}
	}
	return latest.TipSHA
}

func reviewLatestNum(rv *store.Review) int {
	n := 0
	for _, ps := range rv.Patchsets {
		n = max(n, ps.Num)
	}
	return n
}

// reviewLatestAt is when the review's newest patchset was pushed.
func reviewLatestAt(rv *store.Review) time.Time {
	var at time.Time
	for _, ps := range rv.Patchsets {
		if t, err := time.Parse(time.RFC3339, ps.CreatedAt); err == nil && t.After(at) {
			at = t
		}
	}
	return at
}

// dashboardReviewURL is a review's page.
func dashboardReviewURL(rec *registry.Repo, reviewID string) string {
	return "/" + rec.Namespace + "/" + rec.Name + "/reviews/" + url.PathEscape(reviewID)
}

// dashboardUncoveredURL is the uncovered-commits page for a branch, where
// the viewer turns the commits into a review.
func dashboardUncoveredURL(rec *registry.Repo, branch string, handleOf func(string) string) string {
	if views.IsLane(branch) {
		// A lane has no branch pages; its stacks are on the stacks page.
		return stackPageURL(rec.Namespace, rec.Name, branch, views.StackLabelOf(branch, handleOf))
	}
	return "/" + url.PathEscape(rec.Namespace) + "/" + url.PathEscape(rec.Name) + "/branches/" + url.PathEscape(branch) + "/uncovered"
}

func pluralCount(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// sortQueue orders items by reason priority, then newest first, with a
// stable tiebreak so equal items never shuffle between renders.
func sortQueue(items []queueItem) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.Reason != b.Reason {
			return a.Reason < b.Reason
		}
		if !a.At.Equal(b.At) {
			return a.At.After(b.At)
		}
		ka := a.Repo.QualifiedName() + "\x00" + a.Branch + "\x00" + a.ReviewID
		kb := b.Repo.QualifiedName() + "\x00" + b.Branch + "\x00" + b.ReviewID
		return ka < kb
	})
}

// loadDashboardStates reads each repo's facts (one batched RepoFacts call)
// plus the LGTM and CI state of its open reviews. However many repos there
// are, the LGTMs of every repo's open reviews are one read (SignalsOf), the
// checks on their tips one database query, the users they name one query
// (loadDashboardUsers), and an org's members whose LGTM counts one read
// per org (orgApprovers). A GitHub-linked repo with an imported PR adds
// one database query for viewer's GitHub reviews of it when their PR queue
// mode reads them (githubPRActivity), and a PR-synced review its author's
// accounts (readPRAuthors). A repo that can't be read is logged and
// skipped.
func (s *Server) loadDashboardStates(ctx context.Context, viewer *users.User, recs []registry.Repo) map[string]dashboardRepoState {
	facts, errs := s.loadRepoFactsBatch(ctx, recs)
	out := make(map[string]dashboardRepoState, len(recs))
	ids := make([][]string, len(recs))
	tips := make([][]string, len(recs))
	var sigReqs []gitserver.SignalsRequest
	var sigAt []int
	var checkReqs []checks.RepoCommits
	var checkAt []int
	for i := range recs {
		if errs[i] != nil {
			logRepoFactsErr(ctx, &recs[i], errs[i])
			continue
		}
		for _, stack := range facts[i].Stacks {
			for _, rv := range stack.Reviews {
				ids[i] = append(ids[i], rv.ReviewID)
				if tip := reviewTip(rv); tip != "" {
					tips[i] = append(tips[i], tip)
				}
			}
		}
		if len(ids[i]) > 0 {
			sigReqs = append(sigReqs, gitserver.SignalsRequest{Repo: recs[i].RepoID(), ReviewIDs: ids[i]})
			sigAt = append(sigAt, i)
		}
		if len(tips[i]) > 0 && s.opts.Checks != nil {
			checkReqs = append(checkReqs, checks.RepoCommits{Namespace: recs[i].Namespace, Name: recs[i].Name, SHAs: tips[i]})
			checkAt = append(checkAt, i)
		}
	}
	lgtms := make([]map[string]map[string]projection.LGTM, len(recs))
	if len(sigReqs) > 0 {
		sigs, err := s.reviews().SignalsOf(ctx, sigReqs)
		if err != nil {
			log.WarnContext(ctx, "dashboard lgtm state: read each repo's own", "repos", len(sigReqs), "err", err)
		}
		for j, i := range sigAt {
			switch {
			case err == nil && j < len(sigs):
				lgtms[i] = signalLGTMs(sigs[j])
			default:
				// Each repo's own, so one that cannot be read costs only its own.
				if lgtms[i], err = s.reviewLGTMs(ctx, recs[i].RepoID(), ids[i]); err != nil {
					log.WarnContext(ctx, "dashboard lgtm state", "repo", recs[i].QualifiedName(), "err", err)
				}
			}
		}
	}
	reported := make([]map[string][]checks.Check, len(recs))
	if len(checkReqs) > 0 {
		got, err := s.opts.Checks.ChecksForRepoCommits(ctx, checkReqs)
		if err != nil {
			log.WarnContext(ctx, "dashboard checks", "repos", len(checkReqs), "err", err)
		}
		for j, i := range checkAt {
			if err == nil && j < len(got) {
				reported[i] = got[j]
			}
		}
	}
	people := s.loadDashboardUsers(ctx, facts, lgtms)
	// An org's members, once for all of its repos.
	orgMembers := map[string][]registry.OrgMember{}
	orgMembersErr := map[string]error{}
	for _, i := range sigAt {
		ns := recs[i].Namespace
		if _, ok := orgMembers[ns]; !ok {
			ms, err := s.orgApproversChecked(ctx, &recs[i])
			if err != nil {
				log.WarnContext(ctx, "approval policy: org members", "repo", recs[i].QualifiedName(), "err", err)
			}
			orgMembers[ns], orgMembersErr[ns] = ms, err
		}
	}
	prAuthors := reviewpolicy.NewPRAuthors(s.opts.Users)
	var mu sync.Mutex
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(dashboardRepoParallelism)
	for i := range recs {
		if errs[i] != nil {
			continue
		}
		rec, facts := recs[i], facts[i]
		g.Go(func() error {
			st := dashboardRepoState{Rec: &rec, Facts: facts, ChecksWired: s.opts.Checks != nil,
				ResolveUser: people.resolve, Users: people, LGTM: lgtms[i], Checks: reported[i]}
			if len(ids[i]) > 0 {
				st.OrgMembers, st.OrgMembersErr = orgMembers[rec.Namespace], orgMembersErr[rec.Namespace]
				st.PRAuthors = readPRAuthors(gctx, prAuthors.WithReviews(s.reviewLoader(rec.RepoID())), facts)
			}
			// The request's ctx, not gctx: the scripts run after the
			// group is done, which cancels gctx.
			st.Scripts = factsScripts(ctx, facts, people.resolve, st.PRAuthors, s.fullPolicyChange(ctx, rec.RepoID()), s.scriptChecks(ctx, &rec))
			st.Requested = s.factsRequested(ctx, &rec, facts)
			primeFactsScripts(ctx, facts, st.Scripts)
			st.GitHubPRs = s.githubPRActivity(gctx, viewer, &rec, facts)
			mu.Lock()
			out[rec.QualifiedName()] = st
			mu.Unlock()
			return nil
		})
	}
	_ = g.Wait()
	return out
}

// signalLGTMs is each review's LGTM state (reviewer ULID to LGTM) from its
// signals.
func signalLGTMs(signals map[string]gitserver.ReviewSignals) map[string]map[string]projection.LGTM {
	out := make(map[string]map[string]projection.LGTM, len(signals))
	for id, sig := range signals {
		out[id] = sig.LGTMs
	}
	return out
}

// reviewLGTMs is each review's LGTM state (reviewer ULID to LGTM), from the
// git side's batched review signals.
func (s *Server) reviewLGTMs(ctx context.Context, repo gitserver.RepoID, ids []string) (map[string]map[string]projection.LGTM, error) {
	signals, err := s.reviews().Signals(ctx, repo, ids)
	if err != nil {
		return nil, err
	}
	return signalLGTMs(signals), nil
}

// evalHandles is dashboardUsers.handleOf over the users ev read.
func (s *Server) evalHandles(ctx context.Context, ev dashboardEvaluation) func(string) string {
	return s.stateHandles(ctx, dashboardRepoState{Users: ev.Users})
}

// stateHandles is dashboardUsers.handleOf over the users st's evaluation
// read, or over the users store when it read none.
func (s *Server) stateHandles(ctx context.Context, st dashboardRepoState) func(string) string {
	if st.Users != nil {
		return st.Users.handleOf
	}
	return (&dashboardUsers{ctx: ctx, us: s.opts.Users}).handleOf
}

// dashboardEvaluation is one request's evaluation of the viewer's repos.
type dashboardEvaluation struct {
	// Users is the users the evaluation read for its repos.
	Users *dashboardUsers
	Queue []queueItem
	// Stacks maps a repo's qualified name to its open stacks, chip order.
	Stacks map[string][]stackView
}

// evaluateDashboard evaluates recs for viewer: the sorted queue and every
// repo's stack states. Archived repos are left out before anything is read
// (see evaluateDashboardStates).
func (s *Server) evaluateDashboard(ctx context.Context, viewer *users.User, recs []registry.Repo) dashboardEvaluation {
	recs = slices.DeleteFunc(slices.Clone(recs), func(rec registry.Repo) bool { return rec.Archived() })
	return s.evaluateDashboardStates(ctx, viewer, recs, s.loadDashboardStates(ctx, viewer, recs))
}

// evaluateDashboardStates is evaluateDashboard over states already loaded
// for recs. An archived repo contributes nothing: its open stacks cannot
// be reviewed, landed or abandoned until it is unarchived, so they are not
// waiting on anyone. Its own pages still list them. A repo the viewer muted
// keeps its stacks (its chips, the Mine and All open filters) and adds
// nothing to the queue.
func (s *Server) evaluateDashboardStates(ctx context.Context, viewer *users.User, recs []registry.Repo, states map[string]dashboardRepoState) dashboardEvaluation {
	now := time.Now()
	ev := dashboardEvaluation{Stacks: map[string][]stackView{}}
	var muted map[string]bool
	if len(states) > 0 {
		muted = s.queueMutedRepos(ctx, viewer)
	}
	for _, rec := range recs {
		st, ok := states[rec.QualifiedName()]
		if !ok || rec.Archived() {
			continue
		}
		ev.Users = st.Users
		st.ReadyOnly = true
		items, stacks := evaluateDashboardRepo(viewer, st, s.stateHandles(ctx, st), now)
		if muted[rec.ID] {
			items = nil
			for i := range stacks {
				stacks[i].Muted = true
			}
		}
		ev.Queue = append(ev.Queue, items...)
		if len(stacks) > 0 {
			ev.Stacks[rec.QualifiedName()] = stacks
		}
	}
	sortQueue(ev.Queue)
	return ev
}

// hasCountedLGTM reports whether rv holds an active LGTM the landing
// policy counts: from a writer or an org member other than its authors.
func hasCountedLGTM(st dashboardRepoState, state map[string]projection.LGTM, rv *store.Review) bool {
	approvers := reviewpolicy.Approvers(st.Rec, st.OrgMembers)
	authors := st.authors(rv)
	for reviewer, l := range state {
		if l.Status == "active" && slices.Contains(approvers, reviewer) && !slices.Contains(authors, reviewer) {
			return true
		}
	}
	return false
}
