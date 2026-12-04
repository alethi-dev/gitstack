package httpapi

import (
	"context"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The Identity type itself is defined in internal/server/review/aggregate.
// The Server methods below stay here so existing callers in this package can
// keep writing s.resolveIdentity.

func (s *Server) resolveIdentity(ctx context.Context, ulid string) aggregate.Identity {
	return s.identities().of(ctx, ulid)
}

// identities resolves ULIDs to identities through the users store, one
// read each, or from the users identitiesFor read together.
type identities struct{ deps aggregate.Deps }

// identities reads each user it resolves alone.
func (s *Server) identities() identities {
	return identities{deps: aggregate.Deps{Users: s.users, IntegrationLabel: s.integrationLabel}}
}

// identitiesFor reads every user revs name (author, lander, reviewers,
// each patchset's pusher) in one query, so a page of reviews resolves its
// identities with no read per row.
func (s *Server) identitiesFor(ctx context.Context, revs ...*store.Review) identities {
	var ulids []string
	for _, r := range revs {
		ulids = append(ulids, r.AuthorULID, r.LandedByULID)
		ulids = append(ulids, r.ReviewerULIDs...)
		for _, p := range r.Patchsets {
			ulids = append(ulids, p.PushedByULID)
		}
	}
	return identities{deps: aggregate.Deps{Users: s.users, IntegrationLabel: s.integrationLabel}.WithUsers(ctx, ulids)}
}

func (ids identities) of(ctx context.Context, ulid string) aggregate.Identity {
	if ulid == "" {
		return aggregate.Identity{}
	}
	if ulid == refs.AutorevertULID {
		return aggregate.Identity{ULID: ulid, Handle: refs.AutorevertHandle, Name: refs.AutorevertHandle}
	}
	if iid, ok := strings.CutPrefix(ulid, gitserver.IntegrationActorPrefix); ok {
		label := ""
		if ids.deps.IntegrationLabel != nil {
			label = ids.deps.IntegrationLabel(ctx, iid)
		}
		return aggregate.IntegrationIdentity(ulid, label)
	}
	id := aggregate.Identity{ULID: ulid}
	if u, ok := ids.deps.UserByULID(ctx, ulid); ok && u != nil {
		id.Handle = u.Handle
		id.Name = u.DisplayName
	} else if ids.deps.IntegrationLabel != nil {
		if label := ids.deps.IntegrationLabel(ctx, ulid); label != "" {
			return aggregate.IntegrationIdentity(ulid, label)
		}
	}
	return id
}

// lander resolves Review.LandedByULID: nil when the review has no
// recorded lander (landed before it was recorded), and the automerge
// sentinel labelled "automerge".
func (ids identities) lander(ctx context.Context, ulid string) *aggregate.Identity {
	if ulid == "" {
		return nil
	}
	if ulid == refs.AutomergeULID {
		return &aggregate.Identity{ULID: ulid, Handle: "automerge", Name: "automerge"}
	}
	id := ids.of(ctx, ulid)
	return &id
}
