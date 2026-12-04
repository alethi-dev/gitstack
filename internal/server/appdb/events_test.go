package appdb

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
)

// nopCache is an EntityCache that ignores every call.
type nopCache struct{}

func (nopCache) Wrote(string) {}
func (nopCache) Suspend()     {}
func (nopCache) Resume()      {}

// eventServer is one server's bus, wired to Postgres as the db node wires
// it: a bridge sending through a pool of its own, and a listener hearing
// the events channel. pids gets the listen connection's backend each time
// it listens.
type eventServer struct {
	bus  *events.Bus
	pids chan uint32
}

func startEventServer(t *testing.T, url string) eventServer {
	t.Helper()
	pool, err := db.Connect(url, db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s := eventServer{bus: events.New(), pids: make(chan uint32, 4)}
	bridge := events.NewBridge(s.bus, Notifier(pool, events.NotifyChannel), events.BridgeOptions{})
	go bridge.Run(ctx)
	go func() {
		_ = ListenEntityCache(ctx, url, nopCache{}, ListenOptions{
			MinBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond,
			Channels:  []Channel{{Name: events.NotifyChannel, Notified: bridge.Receive, Listening: bridge.Refresh}},
			Listening: func(pid uint32) { s.pids <- pid },
		})
	}()
	return s
}

func (s eventServer) listening(t *testing.T) uint32 {
	t.Helper()
	select {
	case pid := <-s.pids:
		return pid
	case <-time.After(10 * time.Second):
		t.Fatal("the listener never listened")
		return 0
	}
}

func nextEvent(t *testing.T, sub *events.Subscription) events.Event {
	t.Helper()
	select {
	case ev := <-sub.Ch():
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
		return events.Event{}
	}
}

func noEvent(t *testing.T, sub *events.Subscription) {
	t.Helper()
	select {
	case ev := <-sub.Ch():
		t.Fatalf("unexpected event %s %s", ev.Name, ev.Payload)
	case <-time.After(200 * time.Millisecond):
	}
}

// TestEventsAcrossServers runs two servers' buses on one Postgres: an event
// published on either reaches a subscriber on the other, and on its own
// server once; an event too large for a NOTIFY arrives as a refresh of its
// topic; and when one server's listen connection is cut, its subscribers
// are told to refresh once it listens again.
func TestEventsAcrossServers(t *testing.T) {
	ctx := context.Background()
	url := pgtest.Fresh(t)
	a := startEventServer(t, url)
	b := startEventServer(t, url)
	a.listening(t)
	pidB := b.listening(t)

	const topic = "review:acme/site:R1"
	subA := a.bus.Subscribe(topic)
	defer subA.Close()
	subB := b.bus.Subscribe(topic)
	defer subB.Close()

	a.bus.Publish(events.Event{Name: "review.updated", Payload: []byte(`{"review_id":"R1","patchset":2}`)},
		topic, "repo:acme/site")
	if ev := nextEvent(t, subB); ev.Name != "review.updated" || string(ev.Payload) != `{"review_id":"R1","patchset":2}` {
		t.Fatalf("B got %s %s", ev.Name, ev.Payload)
	}
	if ev := nextEvent(t, subA); ev.Name != "review.updated" {
		t.Fatalf("A got %s", ev.Name)
	}
	b.bus.Publish(events.Event{Name: "comment.created", Payload: []byte(`{"review_id":"R1"}`)}, topic)
	if ev := nextEvent(t, subA); ev.Name != "comment.created" {
		t.Fatalf("A got %s", ev.Name)
	}
	if ev := nextEvent(t, subB); ev.Name != "comment.created" {
		t.Fatalf("B got %s", ev.Name)
	}
	noEvent(t, subA)
	noEvent(t, subB)

	big, _ := json.Marshal(map[string]string{"body": strings.Repeat("x", 9000)})
	a.bus.Publish(events.Event{Name: "comment.created", Payload: big}, topic)
	if ev := nextEvent(t, subB); ev.Name != events.RefreshEvent {
		t.Fatalf("B got %s for an event too large to send; want a refresh", ev.Name)
	}
	if ev := nextEvent(t, subA); ev.Name != "comment.created" || len(ev.Payload) != len(big) {
		t.Fatalf("A got %s, %d bytes; want the event itself", ev.Name, len(ev.Payload))
	}
	if s := a.bus.BridgeStats(); s.Oversized != 1 || s.Dropped != 0 {
		t.Fatalf("A's bridge stats %+v; want one oversized, none dropped", s)
	}

	pg, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close(ctx)
	if _, err := pg.Exec(ctx, `SELECT pg_terminate_backend($1)`, int32(pidB)); err != nil {
		t.Fatal(err)
	}
	b.listening(t)
	if ev := nextEvent(t, subB); ev.Name != events.RefreshEvent {
		t.Fatalf("B got %s after its listener reconnected; want a refresh", ev.Name)
	}
	noEvent(t, subB)
	noEvent(t, subA)
	a.bus.Publish(events.Event{Name: "review.landed", Payload: []byte(`{}`)}, topic)
	if ev := nextEvent(t, subB); ev.Name != "review.landed" {
		t.Fatalf("B got %s once listening again", ev.Name)
	}
}
