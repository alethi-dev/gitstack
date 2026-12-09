package policy

import (
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Requested groups (docs/design/2026-12-09-review-reviewers.md, Groups). A
// review can request a group instead of a person: the repo's owners
// (store.GroupKeyOwners) or a named group() of the policy.star that judges
// it (store.PolicyGroupKey). The request names the group; its members are
// read from the policy each time the review is judged, and an active LGTM
// from any one member who can approve, other than the authors, meets it.

// ReviewerGroup is one group a review may request, with its members.
type ReviewerGroup struct {
	// Key is the group's reviewer key; Name is how pages name it
	// ("owners", "security").
	Key, Name string
	// Members are the ULIDs of the group's people who have an account,
	// in the order the group lists them (owners: as Approvers lists
	// them).
	Members []string
}

// GroupsInput is what reading and judging a review's group requests takes.
type GroupsInput struct {
	Repo       *registry.Repo
	OrgMembers []registry.OrgMember
	// Resolve maps a policy group's handle to an account.
	Resolve func(entry string) (ulid, handle string, ok bool)
	// Groups are the named groups of the review's policy.star run
	// (policyscript.Result.Groups); nil without a script.
	Groups []policyscript.Group
}

// ReviewerGroups are the groups a review may request: the owners, then
// each named group of its policy.star, in name order.
func ReviewerGroups(in GroupsInput) []ReviewerGroup {
	out := []ReviewerGroup{ownersGroupOf(in)}
	for _, g := range in.Groups {
		out = append(out, ReviewerGroup{Key: store.PolicyGroupKey(g.Name), Name: g.Name, Members: resolveHandles(in.Resolve, g.Handles)})
	}
	return out
}

// ReviewerGroupOf is the group key names; ok is false when it names none
// (a policy group the policy no longer defines).
func ReviewerGroupOf(in GroupsInput, key string) (ReviewerGroup, bool) {
	if key == store.GroupKeyOwners {
		return ownersGroupOf(in), true
	}
	name, ok := store.PolicyGroupName(key)
	if !ok {
		return ReviewerGroup{}, false
	}
	for _, g := range in.Groups {
		if g.Name == name {
			return ReviewerGroup{Key: key, Name: name, Members: resolveHandles(in.Resolve, g.Handles)}, true
		}
	}
	return ReviewerGroup{Key: key, Name: name}, false
}

func ownersGroupOf(in GroupsInput) ReviewerGroup {
	g := ReviewerGroup{Key: store.GroupKeyOwners, Name: store.GroupKeyOwners}
	for _, u := range Approvers(in.Repo, in.OrgMembers) {
		if isOwnerULID(in.Repo, in.OrgMembers, u) {
			g.Members = append(g.Members, u)
		}
	}
	return g
}

func resolveHandles(resolve func(string) (string, string, bool), handles []string) []string {
	var out []string
	for _, h := range handles {
		u, ok := h, true
		if resolve != nil {
			u, _, ok = resolve(h)
		}
		if ok && u != "" && !containsULID(out, u) {
			out = append(out, u)
		}
	}
	return out
}

// GroupRequest is how one requested group stands on a review.
type GroupRequest struct {
	ReviewerGroup
	// Exists: the policy defines the group. A group it no longer
	// defines is skipped, as a reader is.
	Exists bool
	// Eligible are the members who can approve the review: writers or
	// owners of the repo (or org members), other than its authors. A
	// group with none can't be met and is skipped.
	Eligible []string
	// MetBy is the eligible member whose active LGTM meets the request,
	// "" while it waits.
	MetBy string
}

// Met reports whether one member's LGTM meets the request.
func (g GroupRequest) Met() bool { return g.MetBy != "" }

// Waits reports whether the request holds the review up: the group
// exists, someone could meet it, and no one has.
func (g GroupRequest) Waits() bool { return g.Exists && len(g.Eligible) > 0 && !g.Met() }

// GroupRequests judges each group rev requests against its LGTMs; authors
// are its authors (ReviewAuthors).
func GroupRequests(in GroupsInput, rev *store.Review, lgtms map[string]projection.LGTM, authors []string) []GroupRequest {
	if rev == nil {
		return nil
	}
	counts := ApprovalInput{Repo: in.Repo, OrgMembers: in.OrgMembers}.counts
	var out []GroupRequest
	for _, key := range rev.ReviewerGroups {
		g, ok := ReviewerGroupOf(in, key)
		req := GroupRequest{ReviewerGroup: g, Exists: ok}
		for _, u := range g.Members {
			if containsULID(authors, u) || !counts(u) {
				continue
			}
			req.Eligible = append(req.Eligible, u)
			if req.MetBy == "" && lgtms[u].Status == "active" {
				req.MetBy = u
			}
		}
		out = append(out, req)
	}
	return out
}

// WaitsOnMember reports whether one of rev's group requests waits and
// viewer is one of its members who could meet it: the review is in their
// queue until a member's LGTM meets it.
func WaitsOnMember(in GroupsInput, rev *store.Review, lgtms map[string]projection.LGTM, authors []string, viewer string) bool {
	if rev == nil || len(rev.ReviewerGroups) == 0 {
		return false
	}
	for _, g := range GroupRequests(in, rev, lgtms, authors) {
		if g.Waits() && containsULID(g.Eligible, viewer) {
			return true
		}
	}
	return false
}

// ReturnsReviewers reports whether res asks for reviewers(), at any depth:
// the review's requested reviewers then gate its land, so only a repo
// admin may remove them.
func ReturnsReviewers(res policyscript.Result) bool {
	var walk func([]policyscript.Requirement) bool
	walk = func(rs []policyscript.Requirement) bool {
		for _, r := range rs {
			if r.Kind == policyscript.KindReviewers || walk(r.Children) {
				return true
			}
		}
		return false
	}
	return walk(res.Requirements)
}

// Reviewer roles (ApproverRole).
const (
	RoleOwner  = "owner"
	RoleWriter = "writer"
	RoleMember = "member"
)

// ApproverRole is ulid's role on rec as a reviewer picker shows it:
// RoleOwner (the repo's owner, an owner collaborator, or an owner or admin
// of its org), RoleWriter (a write collaborator), RoleMember (another
// member of its org); "" for anyone whose LGTM the policy does not count.
func ApproverRole(rec *registry.Repo, orgMembers []registry.OrgMember, ulid string) string {
	switch {
	case isOwnerULID(rec, orgMembers, ulid):
		return RoleOwner
	case isWriterOrOwnerULID(rec, ulid):
		return RoleWriter
	case orgRoleOf(orgMembers, ulid) != "":
		return RoleMember
	}
	return ""
}

// MayRemoveReviewers reports whether a may take requested reviewers off a
// review whose policy returns reviewers(): only a repo admin (an owner,
// or a site admin) may, since they are part of what the review must meet.
func (a *Approver) MayRemoveReviewers(rec *registry.Repo) bool {
	return a.owns(rec)
}
