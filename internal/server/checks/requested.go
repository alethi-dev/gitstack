package checks

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// The requested-results gate's read
// (docs/design/2026-12-05-policy-star-checks.md, decisions 6 and 8): a
// policy.star check is met only by a result that answers a request
// GitStack sent, from the builder the script names, on the commit the
// check gates. BuilderRequests reads a repo's builders, their requests on
// some commits and the results that answer them, in one read.

// Builder is one of a repo's builders as the gate reads it: its id, the
// name policy.star's check(by = ...) refers to it by, its kind, and
// whether it works (a broken builder's results count for nothing, as a
// broken integration's checks do).
type Builder struct {
	ID, Name, Kind string
	Active         bool
}

// Requested is one check request on a commit, with the results that
// answer it by check name.
type Requested struct {
	ID            string
	IntegrationID string
	SHA           string
	// Target is the request's target kind: connect.TargetBatch,
	// TargetReview or TargetPush.
	Target string
	// Review is a per-review request's review, "" for any other.
	Review string
	// Checks are the check names the request lists.
	Checks []string
	// Cancelled: the request was cancelled; its checks left the target,
	// and a result it got counts for nothing.
	Cancelled bool
	// Failed: sending the request failed for good, so the builder never
	// took it; a check it lists that has no result is errored.
	Failed  bool
	Results map[string]Result
}

// Lists reports whether r lists the check name.
func (r Requested) Lists(name string) bool {
	for _, c := range r.Checks {
		if c == name {
			return true
		}
	}
	return false
}

// BuilderRequests is a repo's builders, and their check requests on some
// commits, each builder's newest first.
type BuilderRequests struct {
	Builders []Builder
	Requests []Requested
}

// Builder is the builder named name; false when the repo has none.
func (b BuilderRequests) Builder(name string) (Builder, bool) {
	for _, x := range b.Builders {
		if x.Name == name {
			return x, true
		}
	}
	return Builder{}, false
}

// Newest is the newest request of builder id on sha for a target of kind
// target that lists name and was not cancelled; false when there is none.
// A request for another target never answers: a push(p) request on a
// review's tip says nothing of the review's checks.
func (b BuilderRequests) Newest(id, sha, target, name string) (Requested, bool) {
	for _, r := range b.Requests {
		if r.IntegrationID == id && r.SHA == sha && r.Target == target && !r.Cancelled && r.Lists(name) {
			return r, true
		}
	}
	return Requested{}, false
}

// targetReview is connect.TargetReview, which this package can't import.
const targetReview = "review"

// NewestForReview is the newest per-review request of builder id for
// review on any of shas (its tip, and the earlier tips whose diff it kept:
// store.SameDiffTips) that lists name and was not cancelled; false when
// there is none.
func (b BuilderRequests) NewestForReview(id, review string, shas []string, name string) (Requested, bool) {
	for _, r := range b.Requests {
		if r.IntegrationID == id && r.Target == targetReview && r.Review == review && slices.Contains(shas, r.SHA) && !r.Cancelled && r.Lists(name) {
			return r, true
		}
	}
	return Requested{}, false
}

// BuilderRequests reads the builders of the repo ns/name, each one's
// check requests on any of shas and the results that answer them.
func (s *Store) BuilderRequests(ctx context.Context, ns, name string, shas []string) (BuilderRequests, error) {
	var out BuilderRequests
	if shas == nil {
		shas = []string{}
	}
	rows, err := s.q.ListBuilderRequestsForCommits(ctx, db.ListBuilderRequestsForCommitsParams{Namespace: ns, Name: name, CommitShas: shas})
	if err != nil {
		return out, err
	}
	at := map[string]int{}
	seen := map[string]bool{}
	for _, r := range rows {
		if !seen[r.BuilderID] {
			seen[r.BuilderID] = true
			out.Builders = append(out.Builders, Builder{ID: r.BuilderID, Name: r.BuilderName, Kind: r.BuilderKind, Active: r.BuilderStatus == "active"})
		}
		if r.RequestID == "" {
			continue
		}
		i, ok := at[r.RequestID]
		if !ok {
			req := Requested{ID: r.RequestID, IntegrationID: r.BuilderID, SHA: r.RequestSha, Target: r.RequestTarget, Review: r.RequestReviewID, Cancelled: r.RequestCancelled, Failed: r.RequestFailed, Results: map[string]Result{}}
			var specs []struct {
				Name string `json:"name"`
			}
			// A list this server wrote; one it cannot read lists nothing.
			_ = json.Unmarshal([]byte(r.RequestChecksJson), &specs)
			for _, sp := range specs {
				req.Checks = append(req.Checks, sp.Name)
			}
			i = len(out.Requests)
			at[r.RequestID] = i
			out.Requests = append(out.Requests, req)
		}
		if r.ResultCheck != "" {
			out.Requests[i].Results[r.ResultCheck] = Result{RequestID: r.RequestID, CheckName: r.ResultCheck, IntegrationID: r.BuilderID,
				CommitSHA: r.RequestSha, Outcome: Outcome(r.ResultOutcome), Summary: r.ResultSummary, URL: r.ResultUrl, UpdatedAt: r.ResultUpdatedAt}
		}
	}
	return out, nil
}

// ReviewChecksVersion is a stamp of what policy.star reads as r.checks
// for reviewIDs of repoID: their per-review check requests, the results
// that answer them and their findings' dismissals. Two equal stamps mean
// the scripts read the same.
func (s *Store) ReviewChecksVersion(ctx context.Context, repoID string, reviewIDs []string) (string, error) {
	if reviewIDs == nil {
		reviewIDs = []string{}
	}
	return s.q.ReviewChecksVersion(ctx, db.ReviewChecksVersionParams{RepoID: repoID, ReviewIds: reviewIDs})
}
