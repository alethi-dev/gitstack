package server

import (
	"net/url"
	"strconv"

	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

// reviewersEdit is the review page's reviewer picker for user, or nil when
// they see the reviewers read-only. It follows the reviewer endpoints'
// gates: adding needs write on the repo (POST .../reviewers), removing a
// repo owner (DELETE .../reviewers/{ulid}). Only an open review of GitStack's
// own is offered: a landed or abandoned review's reviewers are history, a
// pull request's come from GitHub, and an archived repo takes no writes.
func reviewersEdit(user *users.User, rec *registry.Repo, agg *aggregate.Aggregate) *views.ReviewersEdit {
	if user == nil || rec == nil || agg == nil || rec.Archived() ||
		agg.Status != "open" || agg.Capabilities.IsPRSynced || !authz.CanWrite(user, rec) {
		return nil
	}
	repoAPI := "/api/v1/repos/" + url.PathEscape(rec.Namespace) + "/" + url.PathEscape(rec.Name)
	return &views.ReviewersEdit{
		API:        repoAPI + "/reviews/" + url.PathEscape(agg.ReviewID),
		Candidates: repoAPI + "/reviewer-candidates",
		AuthorULID: agg.Author.ULID,
		CanRemove:  authz.CanAdmin(user, rec),
		ReviewID:   agg.ReviewID,
		Draft:      reviewIsDraft(agg),
		Suggested:  reviewerSuggestions(agg),
	}
}

// reviewIsDraft reports whether an open review sits above its stack's
// ready line: its requested reviewers have not been told yet.
func reviewIsDraft(agg *aggregate.Aggregate) bool {
	return agg.Status == store.StatusOpen && agg.StackReady != nil && !agg.Ready
}

// reviewApprovers is who can approve agg's review (reviewpolicy.Approvers),
// or nil when the aggregate read no repo record and so cannot say.
func reviewApprovers(rec *registry.Repo, agg *aggregate.Aggregate) map[string]bool {
	if rec == nil || agg.OrgApprovers == nil {
		return nil
	}
	out := map[string]bool{}
	for _, u := range reviewpolicy.Approvers(rec, *agg.OrgApprovers) {
		out[u] = true
	}
	return out
}

// reviewerEntries are the people a review's Reviewers lists, each with the
// state every list draws (views.ReviewerEntry): the requested reviewers in
// the order they were asked, then whoever approved without being asked or
// had an LGTM a new patch cleared. approvers, when not nil, is who can
// approve; a requested reviewer outside it reads "can't approve".
//
// The words: an active LGTM is "approved"; one a later patch with new
// content withdrew (a system withdrawal) is "cleared"; a requested
// reviewer with neither who commented is "commented", else "waiting", or
// "queued" on a draft, whose reviewers have not been notified.
func reviewerEntries(agg *aggregate.Aggregate, approvers map[string]bool) []views.ReviewerEntry {
	if agg == nil {
		return nil
	}
	draft := reviewIsDraft(agg)
	lgtms := map[string]aggregate.LGTM{}
	for _, l := range agg.LGTMs {
		if l.Reviewer.ULID != "" {
			lgtms[l.Reviewer.ULID] = l
		}
	}
	reReview := map[string]bool{}
	for _, rr := range agg.ReReviewRequests {
		reReview[rr.Addressee.ULID] = true
	}
	commented := map[string]bool{}
	openThreads := map[string]int{}
	for _, c := range agg.Comments {
		commented[c.Author.ULID] = true
		if c.ParentID == "" && !c.Thread.Resolved && !c.Hidden {
			openThreads[c.Author.ULID]++
		}
	}
	selfApproved := map[string]bool{}
	if agg.Approval != nil {
		for _, h := range agg.Approval.SelfApproved {
			selfApproved[h] = true
		}
	}

	entry := func(id aggregate.Identity, requested bool) views.ReviewerEntry {
		e := views.ReviewerEntry{Person: reviewIdentityRow(id), Requested: requested, State: "none"}
		l, has := lgtms[id.ULID]
		active := has && l.Status == "active" && !l.Withdrawn
		cleared := has && !active && l.ClientKind == "system"
		cant := l.NonMember || (approvers != nil && id.ULID != "" && !approvers[id.ULID])
		switch {
		case active && cant:
			e.State, e.Word, e.CantApprove = "noted", "can't approve", true
			e.Detail = "LGTM on patch " + strconv.Itoa(l.GrantedAtPatchset) + ", not counted"
		case active:
			e.State, e.Word = "lgtm", "approved"
			e.Detail = "LGTM on patch " + strconv.Itoa(l.GrantedAtPatchset)
			if l.ClientKind == "agent" {
				e.Detail += " from an agent"
			}
			if selfApproved[id.Handle] {
				e.Detail += " (self, agent-written)"
			}
		case cant:
			e.Word, e.CantApprove = "can't approve", true
			e.Detail = "Can't approve this review"
		case cleared:
			e.State, e.Word = "rereview", "cleared"
			e.Detail = "LGTM on patch " + strconv.Itoa(l.GrantedAtPatchset) + ", " + clearedBy(agg.Patchsets, l.GrantedAtPatchset)
		case commented[id.ULID]:
			e.Word = "commented"
			switch n := openThreads[id.ULID]; n {
			case 0:
				e.Detail = "Commented, no LGTM"
			case 1:
				e.Detail = "1 open thread, no LGTM"
			default:
				e.Detail = strconv.Itoa(n) + " open threads, no LGTM"
			}
		case draft:
			e.Word = "queued"
			e.Detail = "Notified when " + agg.ReviewID + " is ready"
		default:
			e.Word = "waiting"
			e.Detail = "No LGTM yet"
		}
		if reReview[id.ULID] {
			e.Detail += ", asked to look again"
		}
		if !requested {
			e.Detail += ", not requested"
		}
		return e
	}

	var out []views.ReviewerEntry
	seen := map[string]bool{}
	for _, id := range agg.Reviewers {
		key := id.ULID + "\x00" + id.Handle
		if seen[key] {
			continue
		}
		seen[key] = true
		seen[id.ULID] = true
		out = append(out, entry(id, true))
	}
	for _, l := range agg.LGTMs {
		if l.Reviewer.ULID == "" || seen[l.Reviewer.ULID] || l.Reviewer.Bot {
			continue
		}
		active := l.Status == "active" && !l.Withdrawn
		if !active && l.ClientKind != "system" {
			continue
		}
		seen[l.Reviewer.ULID] = true
		out = append(out, entry(l.Reviewer, false))
	}
	return out
}

// clearedBy names the patch that cleared an LGTM given on patch granted:
// the first later patch with new content ("cleared by patch 3"). A rebase
// keeps LGTMs, so it never clears one.
func clearedBy(patchsets []aggregate.Patchset, granted int) string {
	for _, ps := range patchsets {
		if ps.Num > granted && store.ResetsLGTMs(ps.Kind) {
			return "cleared by patch " + strconv.Itoa(ps.Num)
		}
	}
	return "cleared by a later patch"
}

// reviewerSuggestions are the people the picker suggests: whoever commented
// on this review, then on another review of its stack, each once, with the
// review they commented on as the reason. The author and the requested
// reviewers are left out.
func reviewerSuggestions(agg *aggregate.Aggregate) []views.ReviewerSuggestion {
	skip := map[string]bool{"": true, agg.Author.ULID: true}
	for _, id := range agg.Reviewers {
		skip[id.ULID] = true
	}
	var out []views.ReviewerSuggestion
	add := func(id aggregate.Identity, reason string) {
		if skip[id.ULID] || id.Bot {
			return
		}
		skip[id.ULID] = true
		out = append(out, views.ReviewerSuggestion{ULID: id.ULID, Reason: reason})
	}
	for _, c := range agg.Comments {
		add(c.Author, "Commented on "+agg.ReviewID)
	}
	for _, t := range agg.StackThreads {
		add(t.Author, "Commented on "+t.ReviewID)
	}
	return out
}
