package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// maxReviewerCandidateQuery caps ?q=; a handle or display name fragment
// longer than this matches nobody worth listing.
const maxReviewerCandidateQuery = 100

// Candidate limits: ?limit= defaults to defaultCandidateLimit and is
// capped at maxCandidateLimit.
const (
	defaultCandidateLimit = 8
	maxCandidateLimit     = 100
)

// frequentReviewsRead is how many of the author's most recent reviews
// the author_reviewer reason reads.
const frequentReviewsRead = 20

// Candidate reasons (candidateReason.Kind).
const (
	reasonPolicy         = "policy"
	reasonAuthorReviewer = "author_reviewer"
)

// reviewerCandidates is GET .../reviewer-candidates's answer.
type reviewerCandidates struct {
	// Total counts the people who match, before limit and offset.
	Total  int                      `json:"total"`
	Groups []reviewerCandidateGroup `json:"groups"`
	People []reviewerCandidate      `json:"people"`
}

type reviewerCandidateGroup struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	Size int    `json:"size"`
}

type reviewerCandidate struct {
	ULID      string `json:"ulid"`
	Handle    string `json:"handle"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatar_url"`
	// Role is reviewpolicy.ApproverRole: owner, writer or member; ""
	// for a group member whose LGTM would not count.
	Role   string           `json:"role"`
	Reason *candidateReason `json:"reason,omitempty"`
}

// candidateReason says why a candidate is suggested for the review.
type candidateReason struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// handleReviewerCandidates serves GET .../reviewer-candidates: whom a
// reviewer picker offers on this repo, to anyone who may request a
// reviewer (PermWrite, the gate on POST .../reviewers), so they need not
// read the admin-only collaborator list. A candidate is someone whose
// LGTM the approval policy counts (reviewpolicy.Approvers: the owner,
// owner collaborators, writers and, on an org repo, the org's members).
// Disabled accounts and grants naming no user are left out.
//
//   - q keeps the people whose handle or display name contains it, and
//     the groups whose name does, ignoring case.
//   - review ranks for that review: people its policy.star's groups name
//     first, then those who most often approve its author's reviews,
//     each with a reason, then everyone else by handle. Its author is
//     left out, and the groups its policy.star defines are listed.
//   - group lists that group's members instead (the picker's drill-in),
//     with no groups.
//   - limit (default 8) and offset page the people; total counts them all.
func (s *Server) handleReviewerCandidates(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := r.URL.Query()
	q := strings.ToLower(strings.TrimSpace(query.Get("q")))
	if len(q) > maxReviewerCandidateQuery {
		writeErr(w, 400, "bad_request", "q is too long")
		return
	}
	limit, offset := defaultCandidateLimit, 0
	if v := query.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeErr(w, 400, "bad_request", "limit must be a positive number")
			return
		}
		limit = min(n, maxCandidateLimit)
	}
	if v := query.Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeErr(w, 400, "bad_request", "offset must be zero or more")
			return
		}
		offset = n
	}
	rec := ctxRepo(r)
	members := s.orgApprovers(ctx, rec)
	gin := reviewpolicy.GroupsInput{Repo: rec, OrgMembers: members, Resolve: reviewpolicy.UserResolver(ctx, s.users)}

	var rev *store.Review
	var needs map[string]int // policy group name: the LGTMs its requirements ask of it
	if id := query.Get("review"); id != "" {
		if !reviewid.Valid(id) {
			writeErr(w, 400, "bad_request", "review must be a review id")
			return
		}
		loaded, err := s.reviews.Review(ctx, repoID(rec), id)
		if errors.Is(err, gitserver.ErrReviewNotFound) {
			writeErr(w, 404, "unknown_review_id", "no such review")
			return
		}
		if err != nil {
			writeInternalErr(ctx, w, "reviewer_candidates", err)
			return
		}
		rev = &loaded.Review
		f, err := s.loadPolicyFile(ctx, rec)
		if err != nil {
			writeInternalErr(ctx, w, "reviewer_candidates", err)
			return
		}
		if res, ok := s.policyResult(ctx, rec, f, rev); ok {
			gin.Groups = res.Groups
			needs = lgtmGroupNeeds(res.Requirements)
		}
	}
	groups := reviewpolicy.ReviewerGroups(gin)

	// Whom to list: the approvers, or one group's members.
	pool := reviewpolicy.Approvers(rec, members)
	var only *reviewpolicy.ReviewerGroup
	if key := query.Get("group"); key != "" {
		g, ok := reviewpolicy.ReviewerGroupOf(gin, key)
		if !ok {
			writeErrDetails(w, 404, codeUnknownReviewer, "no group "+key, map[string]any{"reviewer": key})
			return
		}
		only, pool = &g, g.Members
	}
	var ids []string
	ids = append(ids, pool...)
	if rev != nil && rev.AuthorULID != "" {
		ids = append(ids, rev.AuthorULID)
	}
	accounts, err := s.users.ByULIDs(ctx, ids)
	if err != nil {
		writeInternalErr(ctx, w, "reviewer_candidates", err)
		return
	}

	// Reasons, for a review: its policy's groups, then its author's
	// frequent reviewers.
	reasons := map[string]candidateReason{}
	rank := map[string]int{}
	if rev != nil {
		weight, err := s.reasonGroupWeights(ctx, rec, rev, groups, needs)
		if err != nil {
			writeInternalErr(ctx, w, "reviewer_candidates", err)
			return
		}
		best := map[string]int{}
		for _, g := range groups {
			if g.Key == store.GroupKeyOwners {
				continue
			}
			for _, u := range g.Members {
				if b, ok := best[u]; !ok || weight[g.Key] > b {
					best[u] = weight[g.Key]
					reasons[u] = candidateReason{Kind: reasonPolicy, Text: "in " + g.Name}
					// The group the review needs most ranks its members first.
					rank[u] = 1<<20 + weight[g.Key]<<16
				}
			}
		}
		if rev.AuthorULID != "" {
			freq, err := s.reviews.FrequentReviewers(ctx, repoID(rec), rev.AuthorULID, frequentReviewsRead)
			if err != nil {
				writeInternalErr(ctx, w, "reviewer_candidates", err)
				return
			}
			for u, n := range freq.LGTMs {
				if n == 0 {
					continue
				}
				if _, ok := reasons[u]; !ok {
					reasons[u] = candidateReason{Kind: reasonAuthorReviewer,
						Text: fmt.Sprintf("approved %d of %s's last %d reviews", n, candidateHandle(accounts[rev.AuthorULID], rev.AuthorULID), freq.Reviews)}
				}
				rank[u] += n
			}
		}
	}

	out := reviewerCandidates{Groups: []reviewerCandidateGroup{}, People: []reviewerCandidate{}}
	if only == nil {
		for _, g := range groups {
			if q == "" || strings.Contains(strings.ToLower(g.Name), q) {
				out.Groups = append(out.Groups, reviewerCandidateGroup{Key: g.Key, Name: g.Name, Size: len(g.Members)})
			}
		}
	}
	var people []reviewerCandidate
	seen := map[string]bool{}
	for _, u := range pool {
		a := accounts[u]
		if a == nil || a.Disabled || seen[u] || (rev != nil && u == rev.AuthorULID) {
			continue
		}
		seen[u] = true
		if q != "" && !strings.Contains(strings.ToLower(a.Handle), q) && !strings.Contains(strings.ToLower(a.DisplayName), q) {
			continue
		}
		c := reviewerCandidate{ULID: a.ULID, Handle: a.Handle, Name: a.DisplayName, AvatarURL: a.GitHubAvatarURL,
			Role: reviewpolicy.ApproverRole(rec, members, a.ULID)}
		if reason, ok := reasons[u]; ok {
			c.Reason = &reason
		}
		people = append(people, c)
	}
	slices.SortStableFunc(people, func(a, b reviewerCandidate) int {
		if ra, rb := rank[a.ULID], rank[b.ULID]; ra != rb {
			return rb - ra
		}
		return strings.Compare(a.Handle, b.Handle)
	})
	out.Total = len(people)
	if offset < len(people) {
		out.People = append(out.People, people[offset:min(offset+limit, len(people))]...)
	}
	writeJSON(w, 200, out)
}

// Which group a person's policy reason names, when they are in several:
// one whose LGTM requirement the review has not met yet, then one the
// review requests, then one a met requirement names, then the first by
// name.
const (
	weightNeededMet = 1
	weightRequested = 2
	weightUnmet     = 3
)

// reasonGroupWeights weighs groups for rev (by group key) as the
// candidate reason picks them. needs is how many LGTMs the policy's
// requirements ask of each group, by name; an LGTM requirement is met
// once that many of the group's members hold an active LGTM.
func (s *Server) reasonGroupWeights(ctx context.Context, rec *registry.Repo, rev *store.Review, groups []reviewpolicy.ReviewerGroup, needs map[string]int) (map[string]int, error) {
	weight := map[string]int{}
	for _, key := range rev.ReviewerGroups {
		weight[key] = weightRequested
	}
	if len(needs) == 0 {
		return weight, nil
	}
	lgtms, err := s.reviewWrites.LGTMs(ctx, repoID(rec), rev.ReviewID)
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		n, ok := needs[g.Name]
		if !ok || g.Key == store.GroupKeyOwners {
			continue
		}
		have := 0
		for _, u := range g.Members {
			if l, ok := lgtms[u]; ok && l.Status == "active" && u != rev.AuthorULID {
				have++
			}
		}
		switch {
		case have < n:
			weight[g.Key] = weightUnmet
		case weight[g.Key] < weightNeededMet:
			weight[g.Key] = weightNeededMet
		}
	}
	return weight, nil
}

// lgtmGroupNeeds is the named groups reqs' lgtms requirements (nested
// ones too) ask LGTMs of, each with the most any one asks.
func lgtmGroupNeeds(reqs []policyscript.Requirement) map[string]int {
	out := map[string]int{}
	var walk func([]policyscript.Requirement)
	walk = func(rs []policyscript.Requirement) {
		for _, r := range rs {
			if r.Kind == policyscript.KindLGTMs {
				for _, g := range r.By {
					if g.Builtin == "" && g.Name != "" {
						out[g.Name] = max(out[g.Name], max(r.N, 1))
					}
				}
			}
			walk(r.Children)
		}
	}
	walk(reqs)
	return out
}

func candidateHandle(u *users.User, fallback string) string {
	if u == nil {
		return fallback
	}
	return u.Handle
}
