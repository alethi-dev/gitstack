package httpapi

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/newaccount"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/vouch"
)

// What a signed-in non-member may do on a public repo: comment and reply,
// LGTM (shown, never counted: the landing policy counts only owners and
// writers), and resolve threads on their own lane. A blocked user may do none
// of it, nor may one the repo's trust list denounces, and a new account's
// comments are capped per day.

// discussionAllowed is the gate every comment, reply and LGTM passes: a
// blocked user is refused (403 blocked), so is one the repo's trust list
// denounces (403 vouch_denounced), and a new account without write
// on the repo that would add comments (comments) past today's cap is
// refused (429 new_account_daily). It writes the refusal and returns false.
func (s *Server) discussionAllowed(ctx context.Context, w http.ResponseWriter, rec *registry.Repo, u *users.User, comments bool) bool {
	if u == nil || rec == nil {
		return true
	}
	blocked, err := s.blocks.IsBlocked(ctx, rec.Namespace, rec.Name, u.ULID)
	if err != nil {
		writeInternalErr(ctx, w, "blocks", err)
		return false
	}
	if blocked {
		writeErr(w, 403, "blocked", "the maintainers of "+rec.QualifiedName()+" blocked you")
		return false
	}
	// A denounced account may not comment, reply or LGTM; an unvouched one
	// may, since that is how it asks.
	if refusal := s.vouch.Check(ctx, rec, u, vouch.SurfaceComments); refusal != nil {
		writeVouchRefusal(w, refusal)
		return false
	}
	if !comments || authz.CanWrite(u, rec) {
		return true
	}
	if err := s.newAccounts.Check(ctx, u, newaccount.KindComment); err != nil {
		var capped *newaccount.CapError
		if errors.As(err, &capped) {
			writeErr(w, 429, "new_account_daily", capped.Error())
			return false
		}
		writeInternalErr(ctx, w, "new_account_daily", err)
		return false
	}
	return true
}

// recordComments counts n comments for a new account without write on the
// repo, after they were stored.
func (s *Server) recordComments(ctx context.Context, rec *registry.Repo, u *users.User, n int) {
	if u == nil || n == 0 || authz.CanWrite(u, rec) {
		return
	}
	s.newAccounts.Record(ctx, u.ULID, newaccount.KindComment, n)
}

// ownLane reports whether branch is u's own lane.
func ownLane(branch string, u *users.User) bool {
	if u == nil {
		return false
	}
	st, err := refs.ParseStackKey(branch)
	return err == nil && st.IsLane() && st.Lane == u.ULID
}

// laneResolveAllowed is the resolve rule for a non-writer: only on their
// own lane. The thread or change author rule applies on top. It writes
// the refusal and returns false.
func (s *Server) laneResolveAllowed(ctx context.Context, w http.ResponseWriter, rec *registry.Repo, u *users.User, reviewID string) bool {
	if authz.CanWrite(u, rec) {
		return true
	}
	loaded, err := s.reviews.Review(ctx, repoID(rec), reviewID)
	if err != nil {
		log.WarnContext(ctx, "resolve: load review", "review_id", reviewID, "err", err)
		writeInternalErr(ctx, w, "load", err)
		return false
	}
	if !ownLane(loaded.Review.BranchName, u) {
		writeErr(w, 403, "lane_only", "without write on "+rec.QualifiedName()+" you can resolve threads only on your own lane")
		return false
	}
	return true
}

// countedLGTMs splits rev's active LGTMs from anyone but its authors
// (reviewpolicy.ReviewAuthors, with prAuthors) into the ones the landing
// policy counts (reviewpolicy.Approvers: owners, writers, org members) and
// the rest, which are shown but never drive a status. On a pull request
// whose pusher GitStack can't name (reviewpolicy.UnknownPusher) the policy
// counts none.
func countedLGTMs(rec *registry.Repo, orgMembers []registry.OrgMember, lgtms map[string]projection.LGTM, rev *store.Review, prAuthors []string, blocked map[string]bool) (counted, others int) {
	approvers := reviewpolicy.Approvers(rec, orgMembers)
	authors := reviewpolicy.ReviewAuthors(rev, prAuthors)
	unknownPusher := reviewpolicy.UnknownPusher(rev)
	for reviewer, l := range lgtms {
		if l.Status != "active" || slices.Contains(authors, reviewer) || blocked[reviewer] {
			continue
		}
		if !unknownPusher && slices.Contains(approvers, reviewer) {
			counted++
		} else {
			others++
		}
	}
	return counted, others
}

// blockedSet is who is blocked on rec, for leaving their LGTMs out of the
// counts. Best effort: a read failure counts everyone, as before blocks.
func (s *Server) blockedSet(ctx context.Context, rec *registry.Repo) map[string]bool {
	set, err := s.blocks.BlockedSet(ctx, rec.Namespace, rec.Name)
	if err != nil {
		log.WarnContext(ctx, "blocked users", "repo", rec.QualifiedName(), "err", err)
		return nil
	}
	return set
}
