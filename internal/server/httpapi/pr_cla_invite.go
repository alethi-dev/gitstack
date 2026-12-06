package httpapi

import (
	"context"
	"fmt"
	"strconv"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// prMaterialized is the materialize hook's announce: it publishes what a
// pull request's materialize changed to open pages, asks the author of a
// newly imported pull request to agree to the repo's CLA, and plans the
// pull request's checks (planPRChecks).
func (s *Server) prMaterialized(ctx context.Context, ns, name string, change gitserver.StackChange) {
	s.publishPRChange(ctx, ns, name, change)
	s.invitePRToCLA(ctx, ns, name, change)
	s.planPRChecks(ctx, ns, name, change)
}

// planPRChecks queues an evaluation of the pull request's stack that
// change re-tipped, opened or closed, so the planner asks for its checks
// (a pull request from the repo itself, or one a writer approved) and
// cancels those of a tip it moved past, as a push does a stack's.
func (s *Server) planPRChecks(ctx context.Context, ns, name string, change gitserver.StackChange) {
	if (len(change.Patchsets) == 0 && len(change.Reviews) == 0) || change.Branch == "" {
		return
	}
	rec, ok := s.repos.Get(ctx, ns, name)
	if !ok || rec == nil {
		return
	}
	s.queuePolicyEval(ctx, rec, change.Branch)
}

// invitePRToCLA comments on each pull request whose review change created
// (its first patchset) when the repo's CLA holds the review to its
// author's agreement and they have not agreed yet. A review is created
// once per import, so the pull request hears it once. The comment is best
// effort: a failure is logged, and the land gate refuses the land either
// way.
func (s *Server) invitePRToCLA(ctx context.Context, ns, name string, change gitserver.StackChange) {
	if s.ghAppProvider == nil {
		return
	}
	for _, ps := range change.Patchsets {
		if ps.Num != 1 || ps.Kind != store.PatchsetKindInitial {
			continue
		}
		var rev *store.Review
		for i := range change.Reviews {
			if r := &change.Reviews[i].Review; r.ReviewID == ps.ReviewID && r.Origin == githubinbound.OriginGitHubPR {
				rev = r
			}
		}
		if rev == nil {
			continue
		}
		number, err := strconv.Atoi(rev.OriginRef)
		if err != nil {
			continue
		}
		rec, ok := s.repos.Get(ctx, ns, name)
		if !ok || rec == nil || !rec.GitHubLink.Configured() {
			return
		}
		c, needed, err := s.prContributorOf(ctx, rec, rev)
		if err != nil {
			log.WarnContext(ctx, "pull request cla invite: author", "repo", rec.QualifiedName(), "pr", number, "err", err)
			continue
		}
		if !needed {
			continue
		}
		cla, err := s.CLAState(ctx, rec, rev.BaseBranch, c.ULID, rev.ReviewID)
		if err != nil {
			log.WarnContext(ctx, "pull request cla invite: cla", "repo", rec.QualifiedName(), "pr", number, "err", err)
			continue
		}
		if cla.Path == "" || cla.Blob == "" || cla.Agreed {
			continue
		}
		if _, err := s.ghAppProvider.CreatePRComment(ctx, rec.GitHubLink, number, prCLAComment(s.reviewPageURL(rec, rev.ReviewID), cla.Path), ""); err != nil {
			log.WarnContext(ctx, "pull request cla invite: comment", "repo", rec.QualifiedName(), "pr", number, "err", err)
		}
	}
}

// prCLAComment asks a pull request's author to agree to the CLA at path
// on the review page at reviewURL.
func prCLAComment(reviewURL, path string) string {
	return fmt.Sprintf("Thanks for the pull request. The maintainers review it on GitStack at %s.\n\n"+
		"Before they can land it, this repository asks you to agree to its contributor license agreement, %s. "+
		"To agree, open the review page, sign in with your GitHub account, and select Agree.",
		reviewURL, path)
}
