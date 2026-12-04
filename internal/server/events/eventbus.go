// Package events is the in-process pub/sub used by the upstream server to
// fan out review/comment/lgtm change events to long-lived SSE subscribers.
//
// It replaces the prior daemon-side polling model: writers (HTTP handlers,
// the pre-receive hook) publish events synchronously after committing
// state; subscribers (the SSE handler) receive them on a buffered channel
// and stream them out to connected clients.
//
// Design:
//   - Topics are opaque strings. Callers publish to N topics; subscribers
//     subscribe to M topics. Each event reaches every subscriber whose set
//     intersects the publish set, exactly once per subscriber.
//   - Publish is non-blocking and never errors. If a subscriber's buffer is
//     full, the event is dropped *for that subscriber only* — the write
//     path is never held up by a slow reader. Subscribers who care about
//     no-loss semantics (none today) would need a refresh-on-reconnect
//     story; SSE's auto-reconnect is the catch-up path for now.
//   - The bus has no persistence and no replay. A server restart drops all
//     subscriptions; clients reconnect and resume from "now."
//   - The bus is one process's, and a Bridge carries its events to every
//     other server on the same Postgres: each Publish is sent with NOTIFY
//     on NotifyChannel, and each server's listener (appdb) hands what it
//     hears to its bridge, which publishes it locally. A deploy runs two
//     servers for a couple of minutes, so a browser streaming from one
//     still hears a push or a comment made on the other
//     (docs/design/2026-11-15-no-volume.md, "Not in step 7").
package events

import (
	"sync"
	"sync/atomic"
)

// Event is the unit of publication. Name is what the SSE writer uses for
// the `event:` line; Payload becomes the `data:` line. Keep it small —
// roughly one struct per event kind, JSON-serialized at publish time.
type Event struct {
	Name    string
	Payload []byte
	// Topics is the full topic list the event was published on. The bus
	// sets it on delivery (callers leave it empty), so a subscriber that
	// holds several topics can tell which of them an event matched.
	Topics []string
}

// Bus is the singleton pub/sub for this process. Safe for concurrent use.
type Bus struct {
	mu   sync.RWMutex
	subs map[string]map[*Subscription]struct{}
	// forward, when set, is invoked synchronously on every Publish with the
	// event and its full topic list: the seam a cross-process bridge would
	// hang off, and the tap tests record events with. It MUST be
	// non-blocking so the write path keeps the bus's never-blocks
	// guarantee.
	forward atomic.Pointer[func(Event, []string)]
	// bridge is the Bridge NewBridge made for this bus, if any, so its
	// counters reach server_health through the bus every server part
	// already holds.
	bridge atomic.Pointer[Bridge]
}

// Subscription is one consumer's view of the bus. Returned by Subscribe;
// callers receive from Ch and call Close when done. Closing is idempotent.
type Subscription struct {
	bus    *Bus
	topics []string
	ch     chan Event
	close  sync.Once
	closed chan struct{}
}

// New returns an empty bus.
func New() *Bus {
	return &Bus{subs: map[string]map[*Subscription]struct{}{}}
}

// Subscribe registers a subscription for the given topics and returns it.
// The subscription's channel has a small buffer so short bursts don't drop
// events; sustained backpressure does drop. Call Close to release.
func (b *Bus) Subscribe(topics ...string) *Subscription {
	s := &Subscription{
		bus:    b,
		topics: append([]string(nil), topics...),
		ch:     make(chan Event, 32),
		closed: make(chan struct{}),
	}
	b.mu.Lock()
	for _, t := range topics {
		set, ok := b.subs[t]
		if !ok {
			set = map[*Subscription]struct{}{}
			b.subs[t] = set
		}
		set[s] = struct{}{}
	}
	b.mu.Unlock()
	return s
}

// Ch returns the receive end of this subscription. Closed when Close runs.
func (s *Subscription) Ch() <-chan Event { return s.ch }

// Done returns a channel closed when this subscription has been Close'd.
// Useful as a select case alongside ctx.Done() in SSE handlers.
func (s *Subscription) Done() <-chan struct{} { return s.closed }

// Close removes the subscription from the bus and closes its channel.
// Safe to call multiple times.
//
// The channel closes happen under the bus write lock, and publishes send
// under the read lock, so a publisher can never send on a channel that
// Close has already closed (send on a closed channel panics).
func (s *Subscription) Close() {
	s.close.Do(func() {
		s.bus.mu.Lock()
		for _, t := range s.topics {
			if set, ok := s.bus.subs[t]; ok {
				delete(set, s)
				if len(set) == 0 {
					delete(s.bus.subs, t)
				}
			}
		}
		close(s.closed)
		close(s.ch)
		s.bus.mu.Unlock()
	})
}

// SetForward installs fn as the forward hook invoked on every Publish
// (but never on PublishLocal). fn must be non-blocking: it runs inline on
// the publisher's goroutine. Pass nil to remove the hook. Intended to be
// set once at startup by a bridge; last write wins.
func (b *Bus) SetForward(fn func(ev Event, topics []string)) {
	if fn == nil {
		b.forward.Store(nil)
		return
	}
	b.forward.Store(&fn)
}

// Publish delivers ev to every subscriber whose subscribed-topic set
// intersects topics. Each subscriber receives the event at most once even
// if it matches via multiple topics. Drops the event for any subscriber
// whose buffer is full — write path is never blocked.
//
// When a forward hook is installed (SetForward), the event is also handed
// to it exactly once with the full topic list, after local fan-out. The
// hook receives its own copy of the topic slice: the non-blocking contract
// pushes implementations toward async retention, so it must never alias a
// caller's reusable buffer.
func (b *Bus) Publish(ev Event, topics ...string) {
	if len(topics) == 0 {
		return
	}
	b.PublishLocal(ev, topics...)
	if fn := b.forward.Load(); fn != nil {
		(*fn)(ev, append([]string(nil), topics...))
	}
}

// PublishLocal delivers ev to local subscribers only, bypassing the
// forward hook. Bridges use it to inject events that arrived from another
// process so remote events are never re-forwarded back out.
func (b *Bus) PublishLocal(ev Event, topics ...string) {
	if len(topics) == 0 {
		return
	}
	// Dedupe target subscribers under the read lock so a single subscriber
	// matched via multiple topics gets exactly one delivery. The sends stay
	// under the same read lock: Close closes channels under the write lock,
	// so a send can never race a close. Sends are non-blocking, so holding
	// the lock across them never stalls other publishers.
	// One copy shared by every delivery: subscribers read it, never write.
	ev.Topics = append([]string(nil), topics...)
	b.mu.RLock()
	defer b.mu.RUnlock()
	seen := map[*Subscription]struct{}{}
	for _, t := range topics {
		for sub := range b.subs[t] {
			seen[sub] = struct{}{}
		}
	}
	for sub := range seen {
		select {
		case sub.ch <- ev:
		default:
			// Slow consumer; drop. SSE auto-reconnect or an explicit refresh
			// is the recovery path. Not logging here — would be too noisy on
			// idle disconnects.
		}
	}
}

// Topics returns every topic with a subscriber now, in no order.
func (b *Bus) Topics() []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]string, 0, len(b.subs))
	for t := range b.subs {
		out = append(out, t)
	}
	return out
}

// BridgeStats are the counters of the bus's Bridge; zero without one, and
// on a nil bus.
func (b *Bus) BridgeStats() BridgeStats {
	if b == nil {
		return BridgeStats{}
	}
	if br := b.bridge.Load(); br != nil {
		return br.Stats()
	}
	return BridgeStats{}
}

// Topics name a repo by its id (registry.Repo.ID), never by its name: the
// id is minted when the repo is created and never reused, so a repo deleted
// and created again under the same name shares no topic with the repo that
// held the name before, and a renamed repo keeps its topics. The browser subscribes by name; the
// SSE handler maps its topics to these (httpapi.handleEvents).

// ReviewTopic is the canonical topic name for review-scoped events.
// repoID is the repo's id; reviewID is the canonical "R<n>".
func ReviewTopic(repoID, reviewID string) string {
	return "review:" + repoID + ":" + reviewID
}

// BranchTopic is the canonical topic name for branch-scoped events.
func BranchTopic(repoID, branch string) string {
	return "branch:" + repoID + ":" + branch
}

// RepoTopic is the canonical topic name for repo-wide events: every review
// and branch event on the repo is also published here, for pages that list
// the repo's stacks (one stream instead of a topic per branch).
func RepoTopic(repoID string) string {
	return "repo:" + repoID
}
