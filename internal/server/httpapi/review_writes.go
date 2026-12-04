package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// WithReviewWrites wires the git side's review writes (comments, LGTMs,
// record edits, stack descriptions), so the API and the UI share one
// instance. Called by the serve graft node.
func (s *Server) WithReviewWrites(w gitserver.Reviews) {
	s.reviewWrites = w
}

// repoID names the request's repo to the git side.
func repoID(rec *registry.Repo) gitserver.RepoID {
	return rec.RepoID()
}

// reviewLoader loads repo's reviews by id, for
// reviewpolicy.PRAuthors.WithReviews: the authors of a review an abandon
// absorbed are authors of the one that absorbed it.
func (s *Server) reviewLoader(repo gitserver.RepoID) func(ctx context.Context, reviewID string) (*store.Review, error) {
	return func(ctx context.Context, reviewID string) (*store.Review, error) {
		rec, err := s.reviews.Review(ctx, repo, reviewID)
		if err != nil {
			return nil, err
		}
		return &rec.Review, nil
	}
}

// actorULID is the signed-in user making the request, "" for none.
func actorULID(r *http.Request) string {
	u, _ := AuthorULID(r.Context())
	return u
}

// appendOps writes one actor's finished op envelopes, stamped at, to
// their op ref on the review.
func (s *Server) appendOps(ctx context.Context, rec *registry.Repo, reviewID, actor string, at time.Time, msg string, bundle [][]byte) error {
	_, err := s.reviewWrites.AppendOps(ctx, gitserver.AppendOpsRequest{
		Repo: repoID(rec), ReviewID: reviewID, ActorULID: actor, Ops: rawOps(bundle), At: at, Message: msg,
	})
	return err
}

// writeAppendErr answers a failed AppendOps the way the op handlers always
// have: a collision or lost race is a 409 naming it, anything else a 500.
// Text review data cannot store is a 400 and an LGTM a later push made
// outdated a 409 (writeOpRefusal).
func writeAppendErr(ctx context.Context, w http.ResponseWriter, err error) {
	if writeOpRefusal(w, err) {
		return
	}
	switch {
	case errors.Is(err, gitserver.ErrOpIDCollision):
		writeErr(w, 409, "op_id_collision", err.Error())
	case errors.Is(err, gitserver.ErrOpContention):
		writeErr(w, 409, "ref_contention", err.Error())
	default:
		writeInternalErr(ctx, w, "internal_error", err)
	}
}

// writeOpRefusal answers a write the review store refused for what it
// says, and reports whether err was one: text review data cannot store
// (400 invalid_text, naming the field), in an op or in a record edit, an
// LGTM on a patchset a later push replaced (409 lgtm_outdated), or one
// naming no patchset (400 invalid_lgtm_op).
func writeOpRefusal(w http.ResponseWriter, err error) bool {
	refusal := opRefusalOf(err)
	if refusal == nil {
		return false
	}
	writeErr(w, refusal.status, refusal.code, refusal.msg)
	return true
}

// opRefusalOf is writeOpRefusal's answer to err, nil when err is not one
// of the refusals it names.
func opRefusalOf(err error) *apiRefusal {
	switch {
	case errors.Is(err, gitserver.ErrInvalidText):
		return &apiRefusal{400, ops.ErrCodeInvalidText, ops.TextRefusal(err)}
	case errors.Is(err, gitserver.ErrLGTMOutdated):
		return &apiRefusal{409, codeLGTMOutdated, err.Error()}
	case errors.Is(err, ops.ErrInvalidLGTMOp):
		return &apiRefusal{400, ops.ErrCodeInvalidLGTMOp, err.Error()}
	case catchupRefusal(err) != nil:
		return &apiRefusal{409, gitserver.CodeReviewCatchupFailed, catchupRefusal(err).Message}
	}
	return nil
}

// catchupRefusal is err's refusal when it refuses a write because the
// branch's last push could not be recorded (the review data design's
// catch-up first), answered 409 review_catchup_failed with its message,
// which names the operator's way out; nil otherwise.
func catchupRefusal(err error) *gitserver.Refusal {
	var refusal *gitserver.Refusal
	if errors.As(err, &refusal) && refusal.Code == gitserver.CodeReviewCatchupFailed {
		return refusal
	}
	return nil
}

// codeLGTMOutdated is the API code for gitserver.ErrLGTMOutdated.
const codeLGTMOutdated = "lgtm_outdated"

// envelopeErrCode is the code for an op that ops.ApplyServerOverrides
// refused: invalid_text for text review data cannot store, else
// invalid_op_envelope.
func envelopeErrCode(err error) string {
	if errors.Is(err, ops.ErrInvalidText) {
		return ops.ErrCodeInvalidText
	}
	return "invalid_op_envelope"
}

// envelopeErrMessage is the message for that refusal: for text review data
// cannot store, the sentence naming the field.
func envelopeErrMessage(err error) string {
	if errors.Is(err, ops.ErrInvalidText) {
		return ops.TextRefusal(err)
	}
	return err.Error()
}

// reviewAuthorULID returns the ULID of the user who authored the review
// (in the review-centric model, "change author" = "review author"). The
// thread handlers authorize with it: the review author can act on any
// thread on their own review, besides the thread's author.
//
// Returns "" if the review can't be loaded; callers treat that as "unknown
// change author" and fall back to thread-author-only authorization.
func (s *Server) reviewAuthorULID(ctx context.Context, rec *registry.Repo, id string) string {
	r, err := s.reviews.Review(ctx, repoID(rec), id)
	if err != nil {
		log.DebugContext(ctx, "review author lookup failed", "id", id, "err", err)
		return ""
	}
	return r.Review.AuthorULID
}
