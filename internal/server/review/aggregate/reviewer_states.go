package aggregate

import (
	"context"
	"slices"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Reviewer states (ReviewerState.State), in the words of
// docs/design/2026-12-09-review-reviewers.md (States and words).
const (
	// ReviewerApproved: an active LGTM the policy counts (for a group,
	// one member's).
	ReviewerApproved = "approved"
	// ReviewerOutdated: a content patchset withdrew the LGTM; the author
	// may ask again.
	ReviewerOutdated = "outdated"
	// ReviewerCommented: no LGTM, but they commented on the review.
	ReviewerCommented = "commented"
	// ReviewerWaiting: requested, able to approve, nothing yet.
	ReviewerWaiting = "waiting"
	// ReviewerCannotApprove: their LGTM would not count (no write access,
	// an author, an unknown handle, or a group with no one who can).
	ReviewerCannotApprove = "cannot_approve"
)

// ReviewerState is one entry of the review's reviewers as the page shows
// it: someone or a group requested on the review, or someone holding an
// LGTM on it.
type ReviewerState struct {
	// Key is the reviewer key: a user's ULID, a group key ("owners",
	// "policy:<name>"), or a requested handle that names no user.
	Key string `json:"key"`
	// Kind is "person" or "group".
	Kind string `json:"kind"`
	// Person is set for a person, Group for a group.
	Person *Identity      `json:"person,omitempty"`
	Group  *ReviewerGroup `json:"group,omitempty"`
	// Requested: on the review's reviewer list. Off for someone who
	// holds an LGTM without being asked.
	Requested bool   `json:"requested"`
	State     string `json:"state"`
	// LGTMPatchset and LGTMClientKind describe the LGTM behind approved
	// or outdated: the patchset it was given on and the client that gave
	// it ("web", "cli", "agent"; "system" when the server withdrew it).
	LGTMPatchset   int    `json:"lgtm_patchset,omitempty"`
	LGTMClientKind string `json:"lgtm_client_kind,omitempty"`
	// OpenThreads counts the unresolved threads they started (for a
	// group, the member who met it).
	OpenThreads int `json:"open_threads"`
	// Source is "github" when GitHub requested them on the pull request
	// the review mirrors, else "gitstack".
	Source string `json:"source"`
	// Override is this review's own "add" or "remove" for the key, apart
	// from its stack's list; "" when it follows the stack.
	Override string `json:"override,omitempty"`
	// MetBy is the member whose LGTM met a group request.
	MetBy *Identity `json:"met_by,omitempty"`
	// Groups names the groups a person is in among those the review may
	// request (the owners, its policy.star's named groups), so a page can
	// list them under the LGTM need of a group they could meet.
	Groups []string `json:"groups,omitempty"`
}

// ReviewerGroup names a group in the API: its key, its name, and how many
// people are in it.
type ReviewerGroup struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	Size int    `json:"size"`
}

// reviewerStates lists rev's reviewers for the page: its requested
// people in list order, then its requested groups, then anyone else
// holding an active or outdated LGTM. groups are the named groups of its
// policy.star run (nil without one).
func reviewerStates(ctx context.Context, deps Deps, rec *registry.Repo, orgMembers []registry.OrgMember,
	rev *store.Review, lgtms map[string]projection.LGTM, comments []projection.Comment,
	effective map[string]projection.ThreadResolution, groups []policyscript.Group,
) []ReviewerState {
	out := []ReviewerState{}
	if rev == nil {
		return out
	}
	resolve := deps.resolveUser(ctx)
	authors := reviewpolicy.ReviewAuthors(rev, deps.prAuthorsOf(rev))
	commented := map[string]bool{}
	open := map[string]int{}
	for _, c := range comments {
		commented[c.Author] = true
		if c.ParentID == "" && !effective[c.ID].Resolved {
			open[c.Author]++
		}
	}
	canApprove := func(u string) bool {
		return u != "" && !slices.Contains(authors, u) && reviewpolicy.ApproverRole(rec, orgMembers, u) != ""
	}
	gin := reviewpolicy.GroupsInput{Repo: rec, OrgMembers: orgMembers, Resolve: resolve, Groups: groups}
	memberOf := map[string][]string{}
	for _, g := range reviewpolicy.ReviewerGroups(gin) {
		for _, u := range g.Members {
			if !slices.Contains(memberOf[u], g.Name) {
				memberOf[u] = append(memberOf[u], g.Name)
			}
		}
	}
	seen := map[string]bool{}
	person := func(key, u string, requested bool) ReviewerState {
		id := resolveReviewer(ctx, deps, key)
		st := ReviewerState{Key: key, Kind: "person", Person: &id, Requested: requested,
			Source: "gitstack", Override: rev.ReviewerOverrides[key], OpenThreads: open[u], Groups: memberOf[u]}
		if slices.Contains(rev.GitHubReviewerULIDs, key) {
			st.Source = "github"
		}
		l, has := lgtms[u]
		switch {
		case !canApprove(u):
			st.State = ReviewerCannotApprove
		case has && l.Status == "active":
			st.State = ReviewerApproved
		case has && l.ClientKind == "system":
			st.State = ReviewerOutdated
		case commented[u]:
			st.State = ReviewerCommented
		default:
			st.State = ReviewerWaiting
		}
		if has && (l.Status == "active" || l.ClientKind == "system") {
			st.LGTMPatchset, st.LGTMClientKind = l.GrantedAtPatchset, l.ClientKind
		}
		return st
	}
	for _, key := range rev.ReviewerULIDs {
		u, _, ok := resolve(key)
		if !ok {
			u = ""
		}
		if seen[key] || (u != "" && seen[u]) {
			continue
		}
		seen[key], seen[u] = true, true
		out = append(out, person(key, u, true))
	}
	for _, g := range reviewpolicy.GroupRequests(gin, rev, lgtms, authors) {
		st := ReviewerState{Key: g.Key, Kind: "group", Requested: true, Source: "gitstack",
			Group: &ReviewerGroup{Key: g.Key, Name: g.Name, Size: len(g.Members)}, Override: rev.ReviewerOverrides[g.Key]}
		switch {
		case g.Met():
			id := resolveIdentity(ctx, deps, g.MetBy)
			l := lgtms[g.MetBy]
			st.State, st.MetBy, st.OpenThreads = ReviewerApproved, &id, open[g.MetBy]
			st.LGTMPatchset, st.LGTMClientKind = l.GrantedAtPatchset, l.ClientKind
		case !g.Exists || len(g.Eligible) == 0:
			st.State = ReviewerCannotApprove
		default:
			st.State = ReviewerWaiting
			for _, u := range g.Eligible {
				if l, ok := lgtms[u]; ok && l.ClientKind == "system" {
					st.State, st.LGTMPatchset, st.LGTMClientKind = ReviewerOutdated, l.GrantedAtPatchset, l.ClientKind
					break
				}
			}
		}
		out = append(out, st)
	}
	var others []string
	for u, l := range lgtms {
		if !seen[u] && !slices.Contains(authors, u) && (l.Status == "active" || l.ClientKind == "system") {
			others = append(others, u)
		}
	}
	slices.Sort(others)
	for _, u := range others {
		out = append(out, person(u, u, false))
	}
	return out
}
