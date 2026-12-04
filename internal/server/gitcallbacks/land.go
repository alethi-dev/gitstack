package gitcallbacks

import (
	"context"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/cirun"
)

// LandGate is the app's land policy: who may land, approvals, required
// checks, the member cap, and the plan and volume gates, decided on the
// plan the git side hands ApproveLand. httpapi implements it, where the
// plan, billing and GitHub-check state it reads already live.
type LandGate interface {
	ApproveLand(ctx context.Context, plan gitserver.LandPlan) (gitserver.Verdict, error)
}

// ApproveLand answers the git side's mid-land question through the land
// gate. With no gate wired it fails closed: a land with nobody to approve
// it does not go through.
func (c *Callbacks) ApproveLand(ctx context.Context, plan gitserver.LandPlan) (gitserver.Verdict, error) {
	// Every land of an archived repo is refused: a person's, automerge's
	// and the auto-revert watcher's, which no HTTP request carries.
	if rec, found := c.repo(ctx, plan.Repo); found && rec.Archived() {
		return archivedVerdict(rec, false), nil
	}
	if c.d.Lands == nil {
		return gitserver.Verdict{}, errNotWired
	}
	return c.d.Lands.ApproveLand(ctx, plan)
}

// stackMoved runs the app's side effects for branches a stack operation
// (land, abandon, rebase, split, fold, a repair, or a land's catch-up to
// GitHub) moved: it mirrors the moves in order and, except for a repair or
// a catch-up, retires the CI requests whose reviews closed or got new tips.
// A catch-up's move is leased on the tip it took from GitHub, which the
// queue records as the one GitHub has without pushing. It runs synchronously while the git side
// still holds the repo lock, so mirror pushes queue in ref-move order.
// Unlike a push it is not metered, and the CI sweep runs with or without a
// mirror (without one, a stale request's ref is simply dropped). The sweep
// runs here, before the operation goes on, so its reads and its delete
// enqueue come before any later CI request (cirun.Start handles only that
// order); the git side lends the operation's review data handle to this
// call (store.Lend), so the sweep's reads open no second handle inside it.
func (c *Callbacks) stackMoved(ctx context.Context, e gitserver.BranchesMoved) {
	rec, found := c.repo(ctx, e.Repo)
	if !found {
		return
	}
	// The mirror queue is the app's; its pushes and the CI sweep's reads
	// run on the git side.
	if c.d.Mirror != nil && len(e.Moves) > 0 {
		tickets := c.d.Mirror.EnqueueRepo(ctx, *rec, mirrorUpdates(e.Moves))
		c.d.Tickets.add(e.ID, tickets)
	}
	if e.Cause != gitserver.CauseRepair && e.Cause != gitserver.CausePull && c.d.Git != nil {
		cirun.Sweep(ctx, c.d.Git, *rec, c.d.Mirror)
	}
}

// MirrorTickets keeps the mirror pushes queued for each stack operation's
// branch moves, by the id of the BranchesMoved event that reported them,
// so the operation's caller can wait on one: a land's response reports its
// base branch's mirror push, and the land result names its events
// (gitserver.LandResult.MoveEvents). The git side publishes before it
// replies, so the tickets are here by the time the caller looks. Tickets no
// caller takes (automerge, the other stack operations) are dropped after
// ticketHold. A nil *MirrorTickets keeps nothing.
type MirrorTickets struct {
	mu      sync.Mutex
	byEvent map[string]heldTickets
	now     func() time.Time
}

type heldTickets struct {
	tickets []*githubapp.PushTicket
	at      time.Time
}

// ticketHold is how long an event's tickets wait for their caller.
const ticketHold = time.Minute

// NewMirrorTickets returns an empty registry.
func NewMirrorTickets() *MirrorTickets {
	return &MirrorTickets{byEvent: map[string]heldTickets{}, now: time.Now}
}

func (t *MirrorTickets) add(eventID string, ts []*githubapp.PushTicket) {
	if t == nil || eventID == "" || len(ts) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	for id, h := range t.byEvent {
		if now.Sub(h.at) > ticketHold {
			delete(t.byEvent, id)
		}
	}
	h := t.byEvent[eventID]
	h.tickets = append(h.tickets, ts...)
	h.at = now
	t.byEvent[eventID] = h
}

// Take returns the first ticket the events queued for ref, in event order,
// or nil, and forgets every ticket of those events.
func (t *MirrorTickets) Take(eventIDs []string, ref string) *githubapp.PushTicket {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var found *githubapp.PushTicket
	for _, id := range eventIDs {
		for _, tk := range t.byEvent[id].tickets {
			if found == nil && tk.Ref == ref {
				found = tk
			}
		}
		delete(t.byEvent, id)
	}
	return found
}
