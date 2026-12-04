package events

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
)

// NotifyChannel is the Postgres channel servers send each other their
// events on. Every server listens on it (appdb's listener, beside the
// entity cache's channel) and hands each notice to its Bridge.
const NotifyChannel = "events"

// RefreshEvent is the event a bridge delivers to local subscribers that may
// have missed events. It is the stream's hello: the browser
// (ui/widgets/shared/sse.ts, ui/static/stacks.js) treats a hello after a
// stream's first as a reconnect that may have missed events and fetches
// again what it shows, so a refresh needs nothing new on the client.
const RefreshEvent = "hello"

// refreshPayload is RefreshEvent's data. Clients read nothing from a
// hello but the topics the SSE handler tags it with; the field only tells
// a person reading the stream why a hello came mid-stream.
var refreshPayload = []byte(`{"refresh":true}`)

// maxNotifyBytes is the largest payload Postgres takes in a NOTIFY: it
// refuses one of 8000 bytes or more.
const maxNotifyBytes = 7999

// defaultQueueSize bounds the events waiting to be sent. A burst bigger
// than this (a land restacking a long stack publishes a few events per
// review) is far beyond what one server publishes at once.
const defaultQueueSize = 1024

// sendTimeout bounds one NOTIFY, so a database that stopped answering
// holds the queue up for seconds, not forever.
const sendTimeout = 5 * time.Second

// warnEvery spaces the bridge's warnings: while the database is down every
// event fails, and one line a minute says as much as a line an event.
const warnEvery = time.Minute

// notice is the JSON a bridge sends on NotifyChannel. Field names are one
// letter because a NOTIFY is capped at 8000 bytes and the payload is what
// should use them.
type notice struct {
	// Origin is the sending bridge's random id: every server, the sender
	// too, hears every notice, and a bridge drops its own.
	Origin string `json:"o"`
	Name   string `json:"n,omitempty"`
	// Topics are the topics the event was published on. On a refresh
	// they are the topics whose subscribers refresh; none means all.
	Topics []string `json:"t,omitempty"`
	// JSON is the payload when it is JSON, which every event's is today;
	// Bytes carries any other payload.
	JSON  json.RawMessage `json:"j,omitempty"`
	Bytes []byte          `json:"b,omitempty"`
	// Refresh marks a notice that stands for events too large to send
	// (or lost on the way out): receivers send RefreshEvent instead.
	Refresh bool `json:"r,omitempty"`
}

// Sender sends one payload on NotifyChannel, outside any transaction, so
// it is delivered at once.
type Sender func(ctx context.Context, payload string) error

// BridgeOptions tune NewBridge; the zero value is production's.
type BridgeOptions struct {
	// QueueSize bounds the events waiting to be sent; 0 is 1024.
	QueueSize int
}

// BridgeStats are a bridge's counters since it started, for server_health.
type BridgeStats struct {
	// Dropped counts events that never reached the other servers: the
	// queue was full, or the NOTIFY failed. Their subscribers there are
	// told to refresh once a later send goes through.
	Dropped uint64
	// Oversized counts events too large for a NOTIFY, sent as a refresh
	// of their topics instead.
	Oversized uint64
}

// Bridge carries a bus's events to the other servers on the same Postgres,
// and theirs to it. Every Publish on the bus is queued, without blocking,
// and a goroutine (Run) sends each with NOTIFY; every server's listener
// hands the notices it hears to Receive, which publishes them on its own
// bus with PublishLocal, so they never go out again.
//
// Delivery is best effort, as on the bus itself, but never silent: an
// event too large to send becomes a refresh of its topics, one dropped
// becomes a refresh of every subscriber on the other servers, and a
// listener that lost its connection refreshes its own (Refresh).
type Bridge struct {
	bus    *Bus
	send   Sender
	origin string
	queue  chan string
	// lost is set when an event did not go out, so the next send first
	// tells every other server to refresh everyone.
	lost atomic.Bool

	dropped, oversized atomic.Uint64

	warnMu   sync.Mutex
	lastWarn time.Time
}

// NewBridge makes a bridge for bus that sends with send, and installs it as
// the bus's forward hook. Events queue until Run starts sending them.
func NewBridge(bus *Bus, send Sender, o BridgeOptions) *Bridge {
	if o.QueueSize <= 0 {
		o.QueueSize = defaultQueueSize
	}
	var id [8]byte
	_, _ = rand.Read(id[:])
	b := &Bridge{
		bus:    bus,
		send:   send,
		origin: hex.EncodeToString(id[:]),
		queue:  make(chan string, o.QueueSize),
	}
	bus.bridge.Store(b)
	bus.SetForward(b.forward)
	return b
}

// Stats are the bridge's counters since it started.
func (b *Bridge) Stats() BridgeStats {
	return BridgeStats{Dropped: b.dropped.Load(), Oversized: b.oversized.Load()}
}

// forward is the bus's forward hook. It runs on the publisher's goroutine,
// after the writer's work is done, so it only encodes and queues.
func (b *Bridge) forward(ev Event, topics []string) {
	payload, oversized := encodeNotice(b.origin, ev, topics)
	if oversized {
		b.oversized.Add(1)
	}
	select {
	case b.queue <- payload:
	default:
		b.dropped.Add(1)
		b.lost.Store(true)
		b.warn(context.Background(), "events: send queue full; dropping an event, the other servers will refresh")
	}
}

// encodeNotice is ev as a notice from origin. One too large for a NOTIFY
// becomes a refresh of its topics, and oversized says so; one whose topics
// alone are too large becomes a refresh of everyone.
func encodeNotice(origin string, ev Event, topics []string) (payload string, oversized bool) {
	n := notice{Origin: origin, Name: ev.Name, Topics: topics}
	switch {
	case len(ev.Payload) == 0:
	case json.Valid(ev.Payload):
		n.JSON = ev.Payload
	default:
		n.Bytes = ev.Payload
	}
	if s, ok := marshalNotice(n); ok {
		return s, false
	}
	if s, ok := marshalNotice(notice{Origin: origin, Topics: topics, Refresh: true}); ok {
		return s, true
	}
	s, _ := marshalNotice(notice{Origin: origin, Refresh: true})
	return s, true
}

// marshalNotice is n's JSON, and whether it fits in a NOTIFY.
func marshalNotice(n notice) (string, bool) {
	raw, err := json.Marshal(n)
	if err != nil {
		return "", false
	}
	return string(raw), len(raw) <= maxNotifyBytes
}

// Run sends queued events until ctx ends. Each send waits for the one
// before, so the other servers hear this server's events in order.
func (b *Bridge) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case payload := <-b.queue:
			// An event that did not go out left the other servers'
			// subscribers behind: tell them to refresh, ahead of this
			// event. Sends are tried only as events come, so a database
			// that is down costs one failed send an event, never a loop.
			if b.lost.Swap(false) {
				all, _ := marshalNotice(notice{Origin: b.origin, Refresh: true})
				if err := b.sendOne(ctx, all); err != nil {
					b.failed(ctx, err)
					continue
				}
			}
			if err := b.sendOne(ctx, payload); err != nil {
				b.failed(ctx, err)
			}
		}
	}
}

func (b *Bridge) sendOne(ctx context.Context, payload string) error {
	sctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	return b.send(sctx, payload)
}

// failed counts an event that did not go out and marks the bridge lost, so
// the next send that works tells everyone to refresh. A send cut short by
// shutdown is not counted: the server is going away.
func (b *Bridge) failed(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	b.dropped.Add(1)
	b.lost.Store(true)
	b.warn(ctx, "events: NOTIFY failed; dropping an event, the other servers will refresh", "err", err)
}

// Receive publishes on the local bus the event in one notice heard on
// NotifyChannel. It skips the bridge's own notices, which every listener
// hears too, and malformed ones. It never forwards: the event already
// reached every server.
func (b *Bridge) Receive(payload string) {
	var n notice
	if err := json.Unmarshal([]byte(payload), &n); err != nil {
		b.warn(context.Background(), "events: malformed notice; ignoring it", "err", err)
		return
	}
	if n.Origin == b.origin {
		return
	}
	switch {
	case n.Refresh && len(n.Topics) == 0:
		b.Refresh()
	case n.Refresh:
		b.bus.PublishLocal(Event{Name: RefreshEvent, Payload: refreshPayload}, n.Topics...)
	default:
		ev := Event{Name: n.Name}
		switch {
		case len(n.JSON) > 0:
			ev.Payload = []byte(n.JSON)
		case len(n.Bytes) > 0:
			ev.Payload = n.Bytes
		}
		b.bus.PublishLocal(ev, n.Topics...)
	}
}

// Refresh tells every local subscriber to fetch what it shows again. The
// listener calls it each time it starts listening: events sent while it
// did not listen were never heard.
func (b *Bridge) Refresh() {
	b.bus.PublishLocal(Event{Name: RefreshEvent, Payload: refreshPayload}, b.bus.Topics()...)
}

// warn logs msg at most once every warnEvery.
func (b *Bridge) warn(ctx context.Context, msg string, args ...any) {
	b.warnMu.Lock()
	now := time.Now()
	quiet := now.Sub(b.lastWarn) < warnEvery
	if !quiet {
		b.lastWarn = now
	}
	b.warnMu.Unlock()
	if !quiet {
		log.WarnContext(ctx, msg, append(args, "dropped_total", b.dropped.Load())...)
	}
}
