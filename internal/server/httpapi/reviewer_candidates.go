package httpapi

import (
	"net/http"
	"sort"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

// maxReviewerCandidateQuery caps ?q=; a handle or display name prefix
// longer than this matches nobody worth listing.
const maxReviewerCandidateQuery = 100

// handleReviewerCandidates serves GET .../reviewer-candidates: the people a
// reviewer picker should offer on this repo, so a client that may request
// reviewers (PermWrite, the gate on POST .../reviewers) need not read the
// admin-only collaborator list. A candidate is someone whose LGTM the
// approval policy counts (reviewpolicy.Approvers: the owner, owner
// collaborators, writers and, on an org repo, the org's members), so a
// requested reviewer from this list can both meet lgtms(n) and satisfy
// reviewers() in a policy.star. Disabled accounts and grants naming no user
// are left out. The caller is included;
// a client hides them (or a review's author) itself.
//
// Each candidate is {ulid, handle, name, avatar_url} and nothing else,
// sorted by handle. ?q= keeps those whose handle or display name starts
// with it, ignoring case.
func (s *Server) handleReviewerCandidates(w http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	if len(q) > maxReviewerCandidateQuery {
		writeErr(w, 400, "bad_request", "q is too long")
		return
	}
	out := []aggregate.Identity{}
	rec := ctxRepo(r)
	for _, ulid := range reviewpolicy.Approvers(rec, s.orgApprovers(r.Context(), rec)) {
		u, ok := s.users.ByULID(r.Context(), ulid)
		if !ok || u == nil || u.Disabled {
			continue
		}
		if q != "" && !strings.HasPrefix(strings.ToLower(u.Handle), q) &&
			!strings.HasPrefix(strings.ToLower(u.DisplayName), q) {
			continue
		}
		out = append(out, aggregate.Identity{ULID: u.ULID, Handle: u.Handle, Name: u.DisplayName, AvatarURL: u.GitHubAvatarURL})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Handle < out[j].Handle })
	writeJSON(w, 200, out)
}
