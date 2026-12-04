package gitcallbacks

import (
	"context"
	"encoding/json"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/automerge"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// disarmStalePin turns off a pinned automerge on e's branch when e wrote an
// open review at a tip the pin does not name: a push that moved a pinned
// review or added one, or a land or rebase that restacked it. A pinned land
// could never merge that tip, and the user pinned the tips they saw, so the
// flag goes off and records why (automerge.Disarm), and the branch's pages
// hear it (automerge.changed). Best effort: failures are logged.
func (c *Callbacks) disarmStalePin(ctx context.Context, e gitserver.ReviewsChanged) {
	if c.d.Automerge == nil || e.Branch == "" {
		return
	}
	ns, name, ok := c.repoName(ctx, e.Repo)
	if !ok {
		return
	}
	var written []automerge.ReviewTip
	for _, rr := range e.Reviews {
		rv := rr.Review
		if rv.Status == store.StatusOpen && len(rv.Patchsets) > 0 {
			written = append(written, automerge.ReviewTip{ReviewID: rv.ReviewID, Tip: rv.Patchsets[len(rv.Patchsets)-1].TipSHA})
		}
	}
	if len(written) == 0 {
		return
	}
	am, err := c.d.Automerge.State(ctx, ns, name, e.Branch)
	if err != nil {
		log.WarnContext(ctx, "automerge: read flag", "repo", ns+"/"+name, "branch", e.Branch, "err", err)
		return
	}
	if !am.Enabled || am.ExpectedTips == nil {
		return
	}
	d := automerge.Stale(am.ExpectedTips, written)
	if d == nil {
		return
	}
	now := time.Now()
	d.Cause = string(e.Cause)
	d.At = now.UTC().Format(time.RFC3339)
	off, err := c.d.Automerge.Disarm(ctx, ns, name, e.Branch, am.ExpectedTips, *d, now)
	if err != nil {
		log.WarnContext(ctx, "automerge: disarm", "repo", ns+"/"+name, "branch", e.Branch, "err", err)
		return
	}
	if !off {
		return
	}
	log.InfoContext(ctx, "automerge: disarmed", "repo", ns+"/"+name, "branch", e.Branch, "code", d.Code, "review", d.ReviewID, "cause", d.Cause)
	if c.d.Bus == nil || e.Repo.ID == "" {
		return
	}
	payload, err := json.Marshal(map[string]any{"review_id": d.ReviewID, "branch": e.Branch, "enabled": false, "disarmed": d})
	if err != nil {
		return
	}
	repoID := e.Repo.ID
	c.d.Bus.Publish(events.Event{Name: "automerge.changed", Payload: payload},
		events.ReviewTopic(repoID, d.ReviewID), events.BranchTopic(repoID, e.Branch), events.RepoTopic(repoID))
}
