package server

import (
	"context"
	"net/url"
	"strconv"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

// Why a viewer may not take a reviewer off (ReviewersEdit.RemoveLock,
// ReviewerEntry.Lock). The reviewers endpoint decides: a repo admin
// removes anyone; the author removes unless the review's policy.star
// returns reviewers(); nobody removes a reviewer GitHub requested.
const (
	lockGitHub       = "Requested on GitHub; remove it there"
	lockPolicyAuthor = "This review's policy requires its reviewers; only a repo admin can remove them"
	lockPolicy       = "Only a repo admin can remove a reviewer"
	lockWriter       = "Only the author or a repo admin can remove a reviewer"
)

// reviewersEdit is the review page's reviewer picker for user, or nil when
// they see the reviewers read-only. Adding takes write on the repo; only an
// open review takes changes, and an archived repo none. openInStack counts
// the stack's open reviews: with more than one the picker offers "This
// review | Whole stack".
func reviewersEdit(user *users.User, rec *registry.Repo, agg *aggregate.Aggregate, openInStack int) *views.ReviewersEdit {
	if user == nil || rec == nil || agg == nil || rec.Archived() ||
		agg.Status != store.StatusOpen || !authz.CanWrite(user, rec) {
		return nil
	}
	repoAPI := "/api/v1/repos/" + url.PathEscape(rec.Namespace) + "/" + url.PathEscape(rec.Name)
	api := repoAPI + "/reviews/" + url.PathEscape(agg.ReviewID)
	e := &views.ReviewersEdit{
		API:        api,
		Candidates: repoAPI + "/reviewer-candidates",
		ResetAPI:   api + "/reviewer-overrides",
		MeAPI:      "/api/v1/me",
		ScopeAPI:   "/api/v1/me/reviewer-scope",
		AuthorULID: agg.Author.ULID,
		RemoveLock: removeLock(user, rec, agg),
		ReviewID:   agg.ReviewID,
		Draft:      reviewIsDraft(agg),
		Scoped:     openInStack > 1 && !agg.Capabilities.IsPRSynced,
	}
	e.DefaultScope = store.ScopeStack
	if agg.Capabilities.IsPRSynced {
		e.DefaultScope = store.ScopeReview
	}
	if a := agg.Approval; a != nil && !a.Approved {
		e.OwnerNeeded = a.OwnerLGTMNeeded
		for _, n := range a.Needs {
			if !n.Block {
				e.Needs = append(e.Needs, n.Text)
			}
		}
	}
	return e
}

// removeLock says why user may not take off a reviewer GitStack requested
// on agg's review, "" when they may.
func removeLock(user *users.User, rec *registry.Repo, agg *aggregate.Aggregate) string {
	author := user.ULID == agg.Author.ULID
	switch {
	case authz.CanAdmin(user, rec):
		return ""
	case author && !agg.PolicyReviewers:
		return ""
	case author:
		return lockPolicyAuthor
	case agg.PolicyReviewers:
		return lockPolicy
	}
	return lockWriter
}

// openStackReviews counts rows' open reviews.
func openStackReviews(rows []views.OpenReviewRow) int {
	n := 0
	for _, r := range rows {
		if r.Status == store.StatusOpen {
			n++
		}
	}
	return n
}

// reviewIsDraft reports whether an open review sits above its stack's
// ready line: its requested reviewers have not been told yet.
func reviewIsDraft(agg *aggregate.Aggregate) bool {
	return agg.Status == store.StatusOpen && agg.StackReady != nil && !agg.Ready
}

// reviewerEntries are the people and groups a review's Reviewers lists,
// in the order the server gives them (aggregate.ReviewerState): requested
// people, requested groups, then whoever holds an LGTM unasked. Each gets
// the word every list draws and the detail its hover title adds. edit,
// when not nil, is the viewer's picker: requested entries carry why they
// may not take them off.
//
// The words: an LGTM that counts is "approved"; one a later patch with new
// content withdrew is "outdated"; a requested reviewer with neither who
// commented is "commented", else "waiting", or "queued" on a draft, whose
// reviewers have not been notified; someone whose LGTM would not count
// "can't approve".
func reviewerEntries(agg *aggregate.Aggregate, edit *views.ReviewersEdit) []views.ReviewerEntry {
	if agg == nil {
		return nil
	}
	draft := reviewIsDraft(agg)
	reReview := map[string]bool{}
	for _, rr := range agg.ReReviewRequests {
		reReview[rr.Addressee.ULID] = true
	}
	selfApproved := map[string]bool{}
	if agg.Approval != nil {
		for _, h := range agg.Approval.SelfApproved {
			selfApproved[h] = true
		}
	}
	var out []views.ReviewerEntry
	for _, st := range agg.ReviewerStates {
		e := views.ReviewerEntry{Key: st.Key, Requested: st.Requested, State: "none", GitHub: st.Source == "github"}
		group := st.Kind == "group" && st.Group != nil
		name := ""
		switch {
		case group:
			name = st.Group.Name
			e.Group, e.GroupSize = true, st.Group.Size
			e.Person = views.ReviewIdentityRow{Handle: name}
		case st.Person != nil:
			if st.Person.Bot {
				continue
			}
			e.Person = reviewIdentityRow(*st.Person)
			name = st.Person.Handle
		default:
			e.Person = views.ReviewIdentityRow{Handle: st.Key}
		}
		lgtm := "LGTM on patch " + strconv.Itoa(st.LGTMPatchset)
		switch st.State {
		case aggregate.ReviewerApproved:
			e.State, e.Word = "lgtm", "approved"
			e.Detail = lgtm
			if group && st.MetBy != nil {
				e.Detail = "Met by " + st.MetBy.Handle + ", " + lgtm
			}
			if st.LGTMClientKind == "agent" {
				e.Detail += " from an agent"
			}
			if !group && selfApproved[name] {
				e.Detail += " (self, agent-written)"
			}
		case aggregate.ReviewerOutdated:
			e.State, e.Word = "rereview", "outdated"
			e.Detail = lgtm + "; " + outdatedBy(agg.Patchsets, st.LGTMPatchset)
		case aggregate.ReviewerCannotApprove:
			e.Word, e.CantApprove = "can't approve", true
			switch {
			case group:
				e.Detail = "No one in " + name + " can approve this review"
			case st.LGTMPatchset > 0 && st.LGTMClientKind != "system":
				e.State = "noted"
				e.Detail = lgtm + ", not counted"
			default:
				e.Detail = "Can't approve this review"
			}
		case aggregate.ReviewerCommented:
			e.Word = "commented"
			switch n := st.OpenThreads; n {
			case 0:
				e.Detail = "Commented, no LGTM"
			case 1:
				e.Detail = "1 open thread, no LGTM"
			default:
				e.Detail = strconv.Itoa(n) + " open threads, no LGTM"
			}
		case aggregate.ReviewerWaiting:
			switch {
			case draft:
				e.Word, e.Detail = "queued", "Notified when "+agg.ReviewID+" is ready"
			case group:
				e.Word, e.Detail = "waiting", groupDetail(name, st.Group.Size)
			default:
				e.Word, e.Detail = "waiting", "No LGTM yet"
			}
		}
		if e.GitHub && st.Requested {
			e.Detail += ", requested on GitHub"
		}
		if !group && st.Person != nil && reReview[st.Person.ULID] {
			e.Detail += ", asked to look again"
		}
		if !st.Requested {
			e.Detail += ", not requested"
		}
		if st.Override == store.OverrideAdd {
			e.Tag = "only here"
		}
		if edit != nil && st.Requested {
			e.Lock = edit.RemoveLock
			if e.GitHub {
				e.Lock = lockGitHub
			}
		}
		out = append(out, e)
	}
	return out
}

// groupDetail is a requested group's hover title while no member has met
// it: "Any 1 of 3 people in security".
func groupDetail(name string, size int) string {
	people := strconv.Itoa(size) + " people"
	if size == 1 {
		people = "1 person"
	}
	return "Any 1 of " + people + " in " + name
}

// outdatedBy names the patch that made an LGTM given on patch granted
// outdated: the first later patch with new content ("patch 3 changed the
// code"). A rebase keeps LGTMs, so it never outdates one.
func outdatedBy(patchsets []aggregate.Patchset, granted int) string {
	for _, ps := range patchsets {
		if ps.Num > granted && store.ResetsLGTMs(ps.Kind) {
			return "patch " + strconv.Itoa(ps.Num) + " changed the code"
		}
	}
	return "a later patch changed the code"
}

// notHereEntries are the people and groups the stack's list asks for that
// this review leaves out (rows' LeftOff for reviewID), which the picker
// lists unchecked under Requested with a "not here" tag. A failed lookup
// of who they are shows their key.
func (s *Server) notHereEntries(ctx context.Context, rows []views.OpenReviewRow, reviewID string) []views.ReviewerEntry {
	var keys, people []string
	for _, r := range rows {
		if r.ReviewID == reviewID {
			keys = r.LeftOff
		}
	}
	for _, key := range keys {
		if !store.IsGroupKey(key) {
			people = append(people, key)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	var accounts map[string]*users.User
	if len(people) > 0 && s.opts.Users != nil {
		var err error
		accounts, err = s.opts.Users.ByULIDs(ctx, people)
		if err != nil {
			log.WarnContext(ctx, "review page: reviewers left off", "review", reviewID, "err", err)
		}
	}
	out := make([]views.ReviewerEntry, 0, len(keys))
	for _, key := range keys {
		e := views.ReviewerEntry{Key: key, State: "none", Tag: "not here", Detail: "On the stack's list, left off " + reviewID}
		switch name, isPolicy := store.PolicyGroupName(key); {
		case key == store.GroupKeyOwners:
			e.Group, e.Person = true, views.ReviewIdentityRow{Handle: "owners"}
		case isPolicy:
			e.Group, e.Person = true, views.ReviewIdentityRow{Handle: name}
		default:
			e.Person = views.ReviewIdentityRow{Handle: key, ULID: key}
			if u := accounts[key]; u != nil {
				e.Person = views.ReviewIdentityRow{Handle: u.Handle, Name: u.DisplayName, ULID: u.ULID, AvatarURL: u.GitHubAvatarURL}
			}
		}
		out = append(out, e)
	}
	return out
}
