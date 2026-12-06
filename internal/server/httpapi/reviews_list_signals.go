package httpapi

import (
	"fmt"
	"net/http"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// addListSignals fills ?signals=1 on the page's open rows, the same fields
// the branch manifest endpoint sends: checks_state (with
// checks_started_at and checks_started_tip), lgtm_count, open_threads and
// approval. Closed rows get none. The page costs one read
// of the landing policy, one query for the checks on every open row's tip,
// one batched read of their LGTMs and threads, and the approval policy's
// per-review file checks (a git read each, made only when the policy needs
// it). Only a failure to read the policy or the checks fails the request;
// a review whose signals or approval cannot be read leaves them absent.
func (s *Server) addListSignals(r *http.Request, repoRec *registry.Repo, page []*store.Review, rows []apiReviewRow) error {
	ctx := r.Context()
	var open []int
	for i, rv := range page {
		if rv.Status == store.StatusOpen {
			open = append(open, i)
		}
	}
	if len(open) == 0 {
		return nil
	}
	files, err := s.settings.ReadConfig(ctx, repoID(repoRec), "refs/heads/"+repoRec.BaseBranch(), reviewpolicy.ConfigPaths)
	if err != nil {
		return fmt.Errorf("read landing policy: %w", err)
	}
	policyFile, err := reviewpolicy.FileFromConfig(files, repoRec)
	if err != nil {
		return err
	}

	openRevs := make([]*store.Review, len(open))
	for k, i := range open {
		openRevs[k] = page[i]
	}
	prAuthors := reviewpolicy.NewPRAuthors(s.users).WithReviews(s.reviewLoader(repoID(repoRec)))
	scripts := s.reviewsScripts(ctx, repoRec, policyFile, prAuthors, openRevs)
	// With a policy.star, the union over the review and the open reviews
	// below it on the page (scriptChecksPolicies).
	states, err := s.reviewsChecksStates(ctx, repoRec, scriptChecksPolicies(policyFile, openRevs, scripts.result), openRevs)
	if err != nil {
		return err
	}
	for k, i := range open {
		if st := states[k].State; st != checkpolicy.StateDisabled {
			rows[i].ChecksState = string(st)
		}
	}
	for _, i := range open {
		s.setChecksStarted(repoRec, page[i], &rows[i].apiReview)
	}

	ids := make([]string, len(open))
	for k, i := range open {
		ids[k] = page[i].ReviewID
	}
	sigs, err := s.reviews.Signals(ctx, repoID(repoRec), ids)
	if err != nil {
		log.WarnContext(ctx, "review list signals", "repo", repoRec.QualifiedName(), "err", err)
		return nil
	}
	bypass := callerBypasses(r, repoRec, policyFile)
	orgMembers := s.orgApprovers(ctx, repoRec)
	blocked := s.blockedSet(ctx, repoRec)
	for _, i := range open {
		rv := page[i]
		sig := sigs[rv.ReviewID]
		prs := prAuthors.Of(ctx, rv)
		lgtms, others := countedLGTMs(repoRec, orgMembers, sig.LGTMs, rv, prs, blocked)
		rows[i].LGTMCount = &lgtms
		if others > 0 {
			rows[i].NonMemberLGTMCount = &others
		}
		threads := sig.OpenThreads
		rows[i].OpenThreads = &threads
		rows[i].Approval = s.apiApprovalFor(ctx, repoRec, policyFile, orgMembers, bypass, rv, sig.LGTMs, prs, scripts[rv.ReviewID])
	}
	return nil
}
