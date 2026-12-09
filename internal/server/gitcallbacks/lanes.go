package gitcallbacks

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/account/newaccount"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/vouch"
)

// refAccess is pre-receive's check of who may write the refs a push updates,
// the authoritative half of the lane permission. The transport admits anyone
// with authz.PermLanePush to receive-pack, which includes a signed-in
// non-writer on a public repo; here:
//
//   - a ref in a lane (refs/lanes/<ulid>/*, refs/gitstack/lanes/<ulid>/*)
//     must be the pusher's own lane, or the pusher has write and the lane
//     stack exists already (only its owner opens one, newLaneRefusal);
//   - any other ref (refs/heads/*, refs/tags/*, an owner manifest) needs
//     write, and deleting a tag needs owner access (reviewpolicy.IsRepoOwner:
//     the owner, an owner collaborator, an owner or admin of the repo's org,
//     or a site admin);
//   - private repos have no lanes, for writers either;
//   - a lane push passes the repo's vouch gate (vouch.Gate), when its
//     policy has a [vouch] table.
//
// It returns nil to go on to the plan gate, or the refusal.
//
// A push that touches no lane and names no pusher is let through as it
// always was: the transport admits only signed-in users, so such a push
// did not come through it (a server-side or hand-run push), and nothing
// before lanes checked write in the hook. Unwired stores (tests, and the
// callbacks built only to publish) check nothing. Every other lookup that
// fails refuses: this is a permission, and fails closed.
func (c *Callbacks) refAccess(ctx context.Context, ns, name string, req gitserver.PushAuthorization) *gitserver.Verdict {
	var lanes []string
	ownerRef := ""
	for _, ref := range req.Refs {
		if owner, ok := refs.LaneOwnerOfRef(ref); ok {
			lanes = append(lanes, owner)
		} else if ownerRef == "" {
			ownerRef = ref
		}
	}
	if c.d.Users == nil || c.d.Repos == nil || refs.Synthetic(req.PusherULID) {
		return nil
	}
	blocked, err := c.d.Moderation.IsBlocked(ctx, ns, name, req.PusherULID)
	if err != nil {
		return refuse("push_refused", "remote: error: the repository's block list could not be read; retry in a moment\n")
	}
	if blocked {
		return refuse("blocked", fmt.Sprintf("remote: error: the maintainers of %s/%s blocked you\n", ns, name))
	}
	if len(lanes) == 0 && (ownerRef == "" || req.PusherULID == "") {
		return nil
	}
	if req.PusherULID == "" {
		return refuse("lane_not_yours", "remote: error: a lane push needs a signed-in pusher\n")
	}
	rec, ok := c.d.Repos.Get(ctx, ns, name)
	if !ok || rec == nil {
		return refuse("push_refused", "remote: error: the repository could not be read; retry in a moment\n")
	}
	u, ok := c.pusher(ctx, req.PusherULID)
	if !ok {
		return refuse("push_refused", "remote: error: your account could not be read; retry in a moment\n")
	}
	if len(lanes) > 0 && !authz.CanLanePush(u, rec) {
		return refuse("lanes_private", fmt.Sprintf("remote: error: %s/%s is private; lanes are only on public repositories\n", ns, name))
	}
	if authz.CanWrite(u, rec) {
		if refusal := newLaneRefusal(req); refusal != nil {
			return refusal
		}
		if len(req.TagDeletes) > 0 && !reviewpolicy.IsRepoOwner(rec, u) {
			return refuse("tag_delete_owner", fmt.Sprintf(
				"remote: error: tag_delete_owner: deleting a tag (%s) needs owner access on %s/%s; writers can create tags, not delete them\n",
				strings.TrimPrefix(req.TagDeletes[0], "refs/tags/"), ns, name))
		}
		return nil
	}
	if ownerRef != "" {
		return refuse("lane_only", fmt.Sprintf(
			"remote: error: you do not have write access to %s/%s, so you cannot push %s.\n"+
				"remote: Send your change as a stack in your own lane: run gs submit.\n", ns, name, ownerRef))
	}
	for _, owner := range lanes {
		if owner != req.PusherULID {
			return refuse("lane_not_yours", "remote: error: you can push only to your own lane (refs/lanes/<your id>/*); gs push and gs submit send your stacks there\n")
		}
	}
	// A repo whose policy has a [vouch] table may take lane stacks only from
	// vouched contributors, and never from denounced ones. After the block
	// list, before the new-account caps; a list that can't be read refuses.
	if refusal := c.d.Vouch.Check(ctx, rec, u, vouch.SurfaceLanes); refusal != nil {
		return refuse(refusal.Code, refusal.Remote())
	}
	// A new account's lane pushes are rate limited (counted once the push
	// is accepted, in branchesMoved).
	if err := c.d.NewAccounts.Check(ctx, u, newaccount.KindLanePush); err != nil {
		var capped *newaccount.CapError
		if errors.As(err, &capped) {
			return refuse("new_account_daily", "remote: error: "+capped.Error()+"\n")
		}
		return refuse("push_refused", "remote: error: your account's push count could not be read; retry in a moment\n")
	}
	return nil
}

// newLaneRefusal refuses a writer's push that would open a lane under
// another user's id (req.NewLanes): a lane is its owner's, and what the
// server shows of it (whose stack it is, their CLA standing, their lane
// caps) reads the owner from its ref. A writer pushes to a contributor's
// lane once the contributor has opened it (gs checkout @handle/branch).
func newLaneRefusal(req gitserver.PushAuthorization) *gitserver.Verdict {
	for _, key := range req.NewLanes {
		if st, err := refs.ParseStackKey(key); err == nil && st.Lane == req.PusherULID {
			continue
		}
		v := refuse("lane_not_yours", fmt.Sprintf(
			"remote: error: %s is not a lane yet, and only its owner can open a lane under their id.\n"+
				"remote: You can push to a contributor's lane once they have opened it; push your own work to a branch.\n", key))
		v.Status = 403
		return v
	}
	return nil
}

// AuthorizeStack implements gitserver.Callbacks: a writer may change any
// stack, a lane contributor only their own lane's (when the repo's trust
// list lets them push lanes), and a blocked user none. An operation with no actor, or by the server, is the server's.
func (c *Callbacks) AuthorizeStack(ctx context.Context, repo gitserver.RepoID, actorULID, key string) (gitserver.Verdict, error) {
	allow := gitserver.Verdict{Allow: true}
	// An archived repo's stacks change for no one, the server included.
	if rec, found := c.repo(ctx, repo); found && rec.Archived() {
		return archivedVerdict(rec, false), nil
	}
	ns, name, ok := c.repoName(ctx, repo)
	if !ok || actorULID == "" || refs.Synthetic(actorULID) {
		return allow, nil
	}
	if c.d.Users == nil || c.d.Repos == nil {
		return gitserver.Verdict{Code: "forbidden", Message: "the repository's access could not be read"}, nil
	}
	rec, ok := c.d.Repos.Get(ctx, ns, name)
	if !ok || rec == nil {
		return gitserver.Verdict{Code: "forbidden", Message: "the repository could not be read"}, nil
	}
	u, ok := c.pusher(ctx, actorULID)
	if !ok {
		return gitserver.Verdict{Code: "forbidden", Message: "your account could not be read"}, nil
	}
	blocked, err := c.d.Moderation.IsBlocked(ctx, ns, name, actorULID)
	if err != nil {
		return gitserver.Verdict{Code: "forbidden", Message: "the repository's block list could not be read; retry in a moment"}, nil
	}
	if blocked {
		return gitserver.Verdict{Code: "blocked", Message: "the maintainers of " + ns + "/" + name + " blocked you"}, nil
	}
	if authz.CanWrite(u, rec) {
		return allow, nil
	}
	if owner, lane := refs.LaneOwnerOfRef(refs.StackTipRef(key)); lane && owner == actorULID && authz.CanLanePush(u, rec) {
		// Their own lane, unless the repo's trust list keeps them out of
		// lanes (vouch.SurfaceLanes), as a push would.
		if refusal := c.d.Vouch.Check(ctx, rec, u, vouch.SurfaceLanes); refusal != nil {
			return gitserver.Verdict{Code: refusal.Code, Message: refusal.Text()}, nil
		}
		return allow, nil
	}
	return gitserver.Verdict{Code: "lane_only", Message: "without write on " + ns + "/" + name + " you can change only your own lane's stacks"}, nil
}

// pusher loads the user ulid names with their org memberships, which
// ByULID leaves out and authz.CanWrite reads for an org member's write
// (the HTTP side's auth middleware adds them the same way).
func (c *Callbacks) pusher(ctx context.Context, ulid string) (*users.User, bool) {
	u, ok := c.d.Users.ByULID(ctx, ulid)
	if !ok || u == nil {
		return nil, false
	}
	if c.d.OrgMembers != nil {
		u.OrgMemberships = c.d.OrgMembers.MembershipsFor(ctx, u.ULID)
	}
	return u, true
}

func refuse(code, msg string) *gitserver.Verdict {
	return &gitserver.Verdict{Code: code, Message: msg}
}

// laneOnly reports whether every ref of a push is in a lane.
func laneOnly(refNames []string) bool {
	for _, ref := range refNames {
		if _, ok := refs.LaneOwnerOfRef(ref); !ok {
			return false
		}
	}
	return len(refNames) > 0
}
