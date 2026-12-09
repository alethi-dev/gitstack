package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The refusals of an LGTM write made with an agent's token
// (docs/design/2026-12-08-agent-authored-reviews.md): agent_own_review
// for an LGTM on a review the token's own account wrote, person_lgtm for
// one that would replace or withdraw the account's LGTM given with a
// person's token.
const (
	codeAgentOwnReview = "agent_own_review"
	codePersonLGTM     = "person_lgtm"
)

// detailedRefusal is an apiRefusal with details for the error envelope.
// errors.As finds the apiRefusal through it, so a caller that knows only
// apiRefusal still answers with its status, code and message.
type detailedRefusal struct {
	apiRefusal
	details map[string]any
}

func (e *detailedRefusal) Error() string { return e.apiRefusal.Error() }
func (e *detailedRefusal) Unwrap() error { return &e.apiRefusal }

// refusalDetails is err's details when it is a detailedRefusal, else nil.
func refusalDetails(err error) map[string]any {
	var d *detailedRefusal
	if errors.As(err, &d) {
		return d.details
	}
	return nil
}

// writeRefusal answers e with its details.
func writeRefusal(w http.ResponseWriter, e *detailedRefusal) {
	writeErrDetails(w, e.status, e.code, e.msg, e.details)
}

// agentLGTMRefusal is the refusal of an LGTM write on rev by authorULID
// (caller, nil when unknown) with an agent's token, nil when the request
// used a person's token or the write is allowed. give: the write gives an
// LGTM; withdraw: it takes one back. The review's authors are the ones
// the approval policy counts (reviewpolicy.ReviewAuthors, with the pull
// request's and absorbed reviews' authors).
func (s *Server) agentLGTMRefusal(ctx context.Context, repoRec *registry.Repo, rev *store.Review, caller *users.User, authorULID string, give, withdraw bool) (*detailedRefusal, error) {
	if !AgentToken(ctx) || (!give && !withdraw) {
		return nil, nil
	}
	who := authorULID
	if caller != nil && caller.Handle != "" {
		who = caller.Handle
	}
	if give {
		prAuthors, err := reviewpolicy.NewPRAuthors(s.users).WithReviews(s.reviewLoader(repoID(repoRec))).Lookup(ctx, rev)
		if err != nil {
			return nil, err
		}
		for _, a := range reviewpolicy.ReviewAuthors(rev, prAuthors) {
			if a == authorULID {
				return &detailedRefusal{apiRefusal{403, codeAgentOwnReview,
					fmt.Sprintf("%s is %s's own review, and an agent token can't approve its own account's review", rev.ReviewID, who)}, map[string]any{"review_id": rev.ReviewID,
					"required_action": fmt.Sprintf("ask %s to approve %s in the browser or with their own gs profile", who, rev.ReviewID)}}, nil
			}
		}
	}
	state, err := s.reviewWrites.LGTMs(ctx, repoID(repoRec), rev.ReviewID)
	if err != nil {
		return nil, err
	}
	if cur, ok := state[authorULID]; ok && cur.Status == "active" && cur.ClientKind != "agent" {
		verb := "replace"
		if withdraw && !give {
			verb = "withdraw"
		}
		return &detailedRefusal{apiRefusal{403, codePersonLGTM,
			fmt.Sprintf("%s approved %s with a person's token, and an agent token can't %s that LGTM", who, rev.ReviewID, verb)}, map[string]any{"review_id": rev.ReviewID,
			"required_action": fmt.Sprintf("leave %s's LGTM, or ask %s to change it in the browser or with their own gs profile", who, who)}}, nil
	}
	return nil, nil
}

// callerByULID is the account ulid names, nil when the lookup fails.
func (s *Server) callerByULID(ctx context.Context, ulid string) *users.User {
	if s.users == nil {
		return nil
	}
	u, ok := s.users.ByULID(ctx, ulid)
	if !ok {
		return nil
	}
	return u
}
