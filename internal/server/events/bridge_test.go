package events

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// wire stands in for Postgres: every payload sent is heard by every
// bridge on it, the sender's own too, as every server's listener hears
// every NOTIFY. It records what was sent.
type wire struct {
	mu      sync.Mutex
	bridges []*Bridge
	sent    []string
}

func (w *wire) send(_ context.Context, payload string) error {
	w.mu.Lock()
	w.sent = append(w.sent, payload)
	bs := slices.Clone(w.bridges)
	w.mu.Unlock()
	for _, b := range bs {
		b.Receive(payload)
	}
	return nil
}

func (w *wire) sentPayloads() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.sent)
}

// server is one bus and its bridge on w, sending until the test ends.
func (w *wire) server(t *testing.T) (*Bus, *Bridge) {
	t.Helper()
	bus := New()
	b := NewBridge(bus, w.send, BridgeOptions{})
	w.mu.Lock()
	w.bridges = append(w.bridges, b)
	w.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go b.Run(ctx)
	return bus, b
}

func receive(t *testing.T, sub *Subscription) Event {
	t.Helper()
	select {
	case ev := <-sub.Ch():
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
		return Event{}
	}
}

func quiet(t *testing.T, sub *Subscription) {
	t.Helper()
	select {
	case ev := <-sub.Ch():
		t.Fatalf("unexpected event %s %s on %v", ev.Name, ev.Payload, ev.Topics)
	case <-time.After(100 * time.Millisecond):
	}
}

// TestBridgeCarriesEvents: an event published on one bus reaches the
// other's subscribers with its name, payload and topics; its own
// subscribers get it once, not again off the wire; and the bus that
// received it does not send it back out.
func TestBridgeCarriesEvents(t *testing.T) {
	w := &wire{}
	a, _ := w.server(t)
	b, _ := w.server(t)
	subA := a.Subscribe("review:o/r:R1")
	defer subA.Close()
	subB := b.Subscribe("review:o/r:R1")
	defer subB.Close()

	a.Publish(Event{Name: "review.updated", Payload: []byte(`{"review_id":"R1","patchset":2}`)},
		"review:o/r:R1", "repo:o/r")
	ev := receive(t, subB)
	if ev.Name != "review.updated" || string(ev.Payload) != `{"review_id":"R1","patchset":2}` {
		t.Fatalf("B got %s %s", ev.Name, ev.Payload)
	}
	if !slices.Equal(ev.Topics, []string{"review:o/r:R1", "repo:o/r"}) {
		t.Fatalf("B's event topics %v", ev.Topics)
	}
	if ev := receive(t, subA); ev.Name != "review.updated" {
		t.Fatalf("A got %s", ev.Name)
	}
	quiet(t, subA)
	quiet(t, subB)
	if sent := w.sentPayloads(); len(sent) != 1 {
		t.Fatalf("%d notices sent; want 1, B must not send what it received: %v", len(sent), sent)
	}
}

// TestBridgeCarriesOtherPayloads: a payload that is not JSON, and an empty
// one, arrive as they were sent.
func TestBridgeCarriesOtherPayloads(t *testing.T) {
	w := &wire{}
	a, _ := w.server(t)
	b, _ := w.server(t)
	sub := b.Subscribe("t")
	defer sub.Close()

	a.Publish(Event{Name: "x", Payload: []byte("not json \x00\xff")}, "t")
	if ev := receive(t, sub); string(ev.Payload) != "not json \x00\xff" {
		t.Fatalf("payload %q", ev.Payload)
	}
	a.Publish(Event{Name: "y"}, "t")
	if ev := receive(t, sub); ev.Name != "y" || len(ev.Payload) != 0 {
		t.Fatalf("got %s %q", ev.Name, ev.Payload)
	}
}

// TestBridgeOversizedEvent: an event too large for a NOTIFY is sent as a
// refresh of its topics, which the other bus delivers as RefreshEvent to
// those topics' subscribers only.
func TestBridgeOversizedEvent(t *testing.T) {
	w := &wire{}
	a, bridgeA := w.server(t)
	b, _ := w.server(t)
	on := b.Subscribe("review:o/r:R1")
	defer on.Close()
	off := b.Subscribe("review:o/r:R2")
	defer off.Close()

	big, _ := json.Marshal(map[string]string{"body": strings.Repeat("x", 9000)})
	a.Publish(Event{Name: "comment.created", Payload: big}, "review:o/r:R1")
	ev := receive(t, on)
	if ev.Name != RefreshEvent || !slices.Equal(ev.Topics, []string{"review:o/r:R1"}) {
		t.Fatalf("got %s on %v; want a refresh of R1", ev.Name, ev.Topics)
	}
	quiet(t, off)
	for _, p := range w.sentPayloads() {
		if len(p) > maxNotifyBytes {
			t.Fatalf("sent a %d-byte notice; Postgres refuses more than %d", len(p), maxNotifyBytes)
		}
	}
	if s := bridgeA.Stats(); s.Oversized != 1 || s.Dropped != 0 {
		t.Fatalf("stats %+v; want one oversized", s)
	}
}

// TestBridgeOversizedTopics: when even the topics do not fit, the refresh
// goes to every subscriber.
func TestBridgeOversizedTopics(t *testing.T) {
	w := &wire{}
	a, _ := w.server(t)
	b, _ := w.server(t)
	sub := b.Subscribe("elsewhere")
	defer sub.Close()

	a.Publish(Event{Name: "x"}, strings.Repeat("t", 9000))
	if ev := receive(t, sub); ev.Name != RefreshEvent {
		t.Fatalf("got %s; want a refresh of everyone", ev.Name)
	}
}

// TestBridgeSkipsItsOwnNotices: a bridge drops a notice it sent, which its
// own listener hears too, and a malformed one.
func TestBridgeSkipsItsOwnNotices(t *testing.T) {
	bus := New()
	b := NewBridge(bus, func(context.Context, string) error { return nil }, BridgeOptions{})
	sub := bus.Subscribe("t")
	defer sub.Close()

	own, _ := encodeNotice(b.origin, Event{Name: "x"}, []string{"t"})
	b.Receive(own)
	b.Receive("{not json")
	quiet(t, sub)

	other, _ := encodeNotice("someone-else", Event{Name: "x"}, []string{"t"})
	b.Receive(other)
	if ev := receive(t, sub); ev.Name != "x" {
		t.Fatalf("got %s", ev.Name)
	}
}

// TestBridgeQueueOverflow: with the queue full, Publish drops the event at
// once rather than wait, and counts it; once sending resumes, the other
// servers are told to refresh everyone before the queued event goes out.
func TestBridgeQueueOverflow(t *testing.T) {
	var (
		mu   sync.Mutex
		sent []notice
	)
	bus := New()
	b := NewBridge(bus, func(_ context.Context, p string) error {
		var n notice
		if err := json.Unmarshal([]byte(p), &n); err != nil {
			return err
		}
		mu.Lock()
		sent = append(sent, n)
		mu.Unlock()
		return nil
	}, BridgeOptions{QueueSize: 1})

	// Nothing drains yet, so the second and third publishes find the
	// queue full.
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, name := range []string{"e1", "e2", "e3"} {
			bus.Publish(Event{Name: name}, "t")
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Publish blocked on a full queue")
	}
	if s := b.Stats(); s.Dropped != 2 {
		t.Fatalf("stats %+v; want two dropped", s)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := len(sent)
		mu.Unlock()
		if n >= 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 2 || !sent[0].Refresh || len(sent[0].Topics) != 0 || sent[1].Name != "e1" {
		t.Fatalf("sent %+v; want a refresh of everyone, then e1", sent)
	}
}

// TestBridgeSendFailure: an event whose NOTIFY fails is counted, and the
// next event that goes out is preceded by a refresh of everyone.
func TestBridgeSendFailure(t *testing.T) {
	var (
		mu    sync.Mutex
		fail  = true
		sent  []notice
		tries = make(chan struct{}, 8)
	)
	bus := New()
	b := NewBridge(bus, func(_ context.Context, p string) error {
		defer func() { tries <- struct{}{} }()
		mu.Lock()
		defer mu.Unlock()
		if fail {
			fail = false
			return errors.New("connection refused")
		}
		var n notice
		_ = json.Unmarshal([]byte(p), &n)
		sent = append(sent, n)
		return nil
	}, BridgeOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)

	bus.Publish(Event{Name: "e1"}, "t")
	<-tries
	bus.Publish(Event{Name: "e2"}, "t")
	<-tries
	<-tries
	if s := b.Stats(); s.Dropped != 1 {
		t.Fatalf("stats %+v; want one dropped", s)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 2 || !sent[0].Refresh || sent[1].Name != "e2" {
		t.Fatalf("sent %+v; want a refresh of everyone, then e2", sent)
	}
}

// TestBridgeRefresh: Refresh sends RefreshEvent once to every local
// subscriber, tagged with its own topics, and nothing to the other
// servers.
func TestBridgeRefresh(t *testing.T) {
	w := &wire{}
	a, bridgeA := w.server(t)
	one := a.Subscribe("t1")
	defer one.Close()
	both := a.Subscribe("t1", "t2")
	defer both.Close()

	bridgeA.Refresh()
	if ev := receive(t, one); ev.Name != RefreshEvent || !slices.Contains(ev.Topics, "t1") {
		t.Fatalf("got %s on %v", ev.Name, ev.Topics)
	}
	if ev := receive(t, both); ev.Name != RefreshEvent {
		t.Fatalf("got %s", ev.Name)
	}
	quiet(t, both)
	if sent := w.sentPayloads(); len(sent) != 0 {
		t.Fatalf("Refresh sent %v; it is local only", sent)
	}
	if got := a.BridgeStats(); got != (BridgeStats{}) {
		t.Fatalf("bus bridge stats %+v; want zero", got)
	}
	if got := New().BridgeStats(); got != (BridgeStats{}) {
		t.Fatalf("a bus without a bridge: %+v", got)
	}
}
