package httpapi

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"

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
	// With a policy.star, a row's checks are the union over it and the
	// open reviews below it on its branch (scriptChecksPolicies), which
	// the page may not hold: those are read too.
	revs := openRevs
	if policyFile.HasScript() {
		below, err := s.openBelow(ctx, repoRec, openRevs)
		if err != nil {
			return err
		}
		revs = append(slices.Clone(openRevs), below...)
	}
	scripts := s.reviewsScripts(ctx, repoRec, policyFile, prAuthors, revs)
	scripts.prime(ctx, policyFile, revs)
	policies := scriptChecksPolicies(policyFile, revs, scripts.result)[:len(openRevs)]
	states, err := s.reviewsChecksStates(ctx, repoRec, policies, openRevs)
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

// openBelow lists the open reviews below revs on their branches that revs
// do not hold, in one read: what a page's checks union needs beyond the
// page.
func (s *Server) openBelow(ctx context.Context, repoRec *registry.Repo, revs []*store.Review) ([]*store.Review, error) {
	top := map[string]int{}
	held := map[string]bool{}
	for _, rv := range revs {
		held[rv.ReviewID] = true
		if rv.PositionInStack > top[rv.BranchName] {
			top[rv.BranchName] = rv.PositionInStack
		}
	}
	branches := slices.Sorted(maps.Keys(top))
	recs, err := s.reviews.ListReviews(ctx, repoID(repoRec), store.Filter{Branches: branches, Status: store.StatusOpen})
	if err != nil {
		return nil, fmt.Errorf("list the open reviews below the page's: %w", err)
	}
	var out []*store.Review
	for i := range recs {
		if rv := &recs[i].Review; !held[rv.ReviewID] && rv.PositionInStack < top[rv.BranchName] {
			out = append(out, rv)
		}
	}
	return out, nil
}
