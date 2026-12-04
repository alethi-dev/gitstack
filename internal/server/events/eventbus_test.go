package events

import (
	"sync"
	"testing"
	"time"
)

func TestPublishReachesSubscriber(t *testing.T) {
	b := New()
	sub := b.Subscribe("t1")
	defer sub.Close()

	b.Publish(Event{Name: "x", Payload: []byte("p")}, "t1")
	select {
	case ev := <-sub.Ch():
		if ev.Name != "x" || string(ev.Payload) != "p" {
			t.Fatalf("got %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out")
	}
}

func TestPublishIgnoredByUnrelatedTopic(t *testing.T) {
	b := New()
	sub := b.Subscribe("t1")
	defer sub.Close()

	b.Publish(Event{Name: "x"}, "t2")
	select {
	case ev := <-sub.Ch():
		t.Fatalf("unexpected: %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestMultipleTopicsDedupePerSubscriber(t *testing.T) {
	b := New()
	sub := b.Subscribe("t1", "t2")
	defer sub.Close()

	b.Publish(Event{Name: "x"}, "t1", "t2")
	got := 0
	for {
		select {
		case <-sub.Ch():
			got++
		case <-time.After(50 * time.Millisecond):
			if got != 1 {
				t.Fatalf("expected 1 delivery, got %d", got)
			}
			return
		}
	}
}

func TestCloseRemovesSubscription(t *testing.T) {
	b := New()
	sub := b.Subscribe("t1")
	sub.Close()

	// Publish should be a no-op for the closed subscription.
	b.Publish(Event{Name: "x"}, "t1")
	// Ch is closed; receive returns zero value with ok=false.
	if _, ok := <-sub.Ch(); ok {
		t.Fatal("channel still open after Close")
	}
}

func TestSlowConsumerDropsForThatSubscriberOnly(t *testing.T) {
	b := New()
	slow := b.Subscribe("t1")
	fast := b.Subscribe("t1")
	defer slow.Close()
	defer fast.Close()

	// Fill slow's buffer (32) + a few more to ensure drops on slow without
	// blocking fast.
	for i := 0; i < 100; i++ {
		b.Publish(Event{Name: "x"}, "t1")
	}

	// Drain fast; it must have received some.
	fastGot := 0
	for done := false; !done; {
		select {
		case <-fast.Ch():
			fastGot++
		case <-time.After(50 * time.Millisecond):
			done = true
		}
	}
	if fastGot == 0 {
		t.Fatal("fast subscriber got no events - slow consumer blocked publishes")
	}
}

func TestPublishInvokesForwardHookOncePerEvent(t *testing.T) {
	b := New()
	sub := b.Subscribe("t1", "t2")
	defer sub.Close()

	var mu sync.Mutex
	var calls [][]string
	b.SetForward(func(ev Event, topics []string) {
		mu.Lock()
		calls = append(calls, append([]string(nil), topics...))
		mu.Unlock()
	})

	b.Publish(Event{Name: "x"}, "t1", "t2")

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 {
		t.Fatalf("forward called %d times; want 1", len(calls))
	}
	if len(calls[0]) != 2 || calls[0][0] != "t1" || calls[0][1] != "t2" {
		t.Fatalf("forward topics = %v; want [t1 t2]", calls[0])
	}
}

func TestPublishCopiesTopicsBeforeForwarding(t *testing.T) {
	b := New()
	var got []string
	b.SetForward(func(_ Event, topics []string) { got = topics })

	// A hook is forced to be non-blocking, so implementations retain the
	// slice for async processing. A caller reusing its topics buffer across
	// publishes must not corrupt what the hook retained.
	buf := []string{"t1", "t2"}
	b.Publish(Event{Name: "x"}, buf...)
	buf[0] = "mutated"

	if len(got) != 2 || got[0] != "t1" || got[1] != "t2" {
		t.Fatalf("forwarded topics = %v; want [t1 t2] unaffected by caller buffer reuse", got)
	}
}

func TestPublishLocalSkipsForwardHook(t *testing.T) {
	b := New()
	sub := b.Subscribe("t1")
	defer sub.Close()

	forwarded := 0
	b.SetForward(func(Event, []string) { forwarded++ })

	b.PublishLocal(Event{Name: "x", Payload: []byte("p")}, "t1")

	// Local delivery still happens.
	select {
	case ev := <-sub.Ch():
		if ev.Name != "x" || string(ev.Payload) != "p" {
			t.Fatalf("got %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for local delivery")
	}
	if forwarded != 0 {
		t.Fatalf("forward called %d times on PublishLocal; want 0", forwarded)
	}
}

func TestSetForwardNilRemovesHook(t *testing.T) {
	b := New()
	forwarded := 0
	b.SetForward(func(Event, []string) { forwarded++ })
	b.SetForward(nil)

	b.Publish(Event{Name: "x"}, "t1")
	if forwarded != 0 {
		t.Fatalf("forward called %d times after removal; want 0", forwarded)
	}
}

// TestPublishRacingCloseDoesNotPanic pins the publish/close race: a
// publisher that snapshotted a subscription must never send on its
// channel after Close has closed it (send on a closed channel panics
// and would take down the server). Run with -race.
func TestPublishRacingCloseDoesNotPanic(t *testing.T) {
	b := New()
	for i := 0; i < 500; i++ {
		sub := b.Subscribe("t1")
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				b.PublishLocal(Event{Name: "x"}, "t1")
			}
		}()
		go func() {
			defer wg.Done()
			sub.Close()
		}()
		wg.Wait()
	}
}

func TestConcurrentPublishersAndSubscribers(t *testing.T) {
	b := New()
	const N = 50
	var wg sync.WaitGroup
	subs := make([]*Subscription, N)
	for i := range subs {
		subs[i] = b.Subscribe("t1")
	}
	defer func() {
		for _, s := range subs {
			s.Close()
		}
	}()

	for i := 0; i < N; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				b.Publish(Event{Name: "x"}, "t1")
			}
		}()
	}
	wg.Wait()
	// Drain each subscriber. Don't assert exact counts (drops are allowed
	// under load) — just confirm we didn't deadlock or panic.
	for _, s := range subs {
		drain := true
		for drain {
			select {
			case <-s.Ch():
			case <-time.After(5 * time.Millisecond):
				drain = false
			}
		}
	}
}

func TestDeliveredEventCarriesPublishTopics(t *testing.T) {
	b := New()
	sub := b.Subscribe("t2")
	defer sub.Close()

	b.Publish(Event{Name: "x"}, "t1", "t2")
	select {
	case ev := <-sub.Ch():
		if len(ev.Topics) != 2 || ev.Topics[0] != "t1" || ev.Topics[1] != "t2" {
			t.Fatalf("Topics = %v; want [t1 t2]", ev.Topics)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out")
	}
}
