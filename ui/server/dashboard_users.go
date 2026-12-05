package server

import (
	"context"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// dashboardUsers is the users a dashboard evaluation names (the open
// reviews' authors, pushers and requested reviewers, their LGTM givers
// and the lanes' owners), read in one query for every repo it shows. A user it
// did not read is read alone, as before.
type dashboardUsers struct {
	ctx context.Context
	us  users.Store
	// byULID is every user read, nil for a ULID read and found no one.
	byULID map[string]*users.User
}

// loadDashboardUsers reads the users facts and lgtms name, each repo's at
// the same index.
func (s *Server) loadDashboardUsers(ctx context.Context, facts []*repoFacts, lgtms []map[string]map[string]projection.LGTM) *dashboardUsers {
	d := &dashboardUsers{ctx: ctx, us: s.opts.Users}
	if d.us == nil {
		return d
	}
	var ulids []string
	for i, f := range facts {
		if f == nil {
			continue
		}
		for _, stack := range f.Stacks {
			if st, err := refs.ParseStackKey(stack.Branch); err == nil && st.IsLane() {
				ulids = append(ulids, st.Lane)
			}
			for _, rv := range stack.Reviews {
				ulids = append(ulids, rv.AuthorULID)
				ulids = append(ulids, rv.ReviewerULIDs...)
				// Its pushers, whom a policy.star's input names.
				for _, ps := range rv.Patchsets {
					if ps.PushedByULID != "" {
						ulids = append(ulids, ps.PushedByULID)
					}
				}
				if i < len(lgtms) {
					for reviewer := range lgtms[i][rv.ReviewID] {
						ulids = append(ulids, reviewer)
					}
				}
			}
		}
		for _, u := range f.Uncovered {
			ulids = append(ulids, u.AuthorULID)
		}
	}
	if len(ulids) == 0 {
		return d
	}
	found, err := d.us.ByULIDs(ctx, ulids)
	if err != nil {
		log.WarnContext(ctx, "dashboard users", "err", err)
		return d
	}
	d.byULID = make(map[string]*users.User, len(ulids))
	for _, u := range ulids {
		d.byULID[u] = found[u]
	}
	return d
}

// byULIDOf is the user ulid names: from the read, else read now.
func (d *dashboardUsers) byULIDOf(ulid string) (*users.User, bool) {
	if d == nil {
		return nil, false
	}
	if u, ok := d.byULID[ulid]; ok {
		return u, u != nil
	}
	if d.us == nil {
		return nil, false
	}
	return d.us.ByULID(d.ctx, ulid)
}

// resolve is reviewpolicy.UserResolver over the users read: a requested
// reviewer entry as a ULID first, then as a handle.
func (d *dashboardUsers) resolve(entry string) (string, string, bool) {
	if d == nil || d.us == nil || entry == "" {
		return "", "", false
	}
	if u, ok := d.byULIDOf(entry); ok && u != nil {
		return u.ULID, u.Handle, true
	}
	if u, ok := d.us.ByHandle(d.ctx, strings.ToLower(entry)); ok && u != nil {
		return u.ULID, u.Handle, true
	}
	return "", "", false
}

// handleOf renders a user ULID as a handle for queue details, from the
// users read.
func (d *dashboardUsers) handleOf(ulid string) string {
	if ulid == refs.SystemULID {
		return "gitstack"
	}
	if u, ok := d.byULIDOf(ulid); ok && u.Handle != "" {
		return u.Handle
	}
	if len(ulid) > 8 {
		return ulid[:8]
	}
	return ulid
}
