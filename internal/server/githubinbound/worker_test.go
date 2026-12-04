package githubinbound

import (
	"context"
	"fmt"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// countingStore embeds the Store interface (nil) and overrides only UpsertIssue,
// which is the only store method the "issues" path touches. Any other call would
// panic, surfacing an unexpected code path.
type countingStore struct {
	Store
	issues int
}

func (c *countingStore) UpsertIssue(context.Context, Issue) error {
	c.issues++
	return nil
}

// issuesOpenedPayload (a valid issues/opened delivery for acme/site #7) is
// declared in events_test.go and reused here.

func resolveAcme(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true }

func TestWebhookQueueDedupsByDeliveryID(t *testing.T) {
	q := NewWebhookQueue(dbtest.Open(t))
	ctx := context.Background()
	for _, recv := range []int64{1, 2} {
		if err := q.Enqueue(ctx, "d1", "issues", []byte(issuesOpenedPayload), recv); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := q.ClaimPending(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("dedup by delivery id failed: want 1 pending, got %d", len(rows))
	}
}

func TestWorkerDrainAppliesAndMarksDone(t *testing.T) {
	q := NewWebhookQueue(dbtest.Open(t))
	store := &countingStore{}
	w := NewWorker(q, func() *Receiver { return NewReceiver("secret", store, resolveAcme) })

	ctx := context.Background()
	if err := q.Enqueue(ctx, "d1", "issues", []byte(issuesOpenedPayload), 1); err != nil {
		t.Fatal(err)
	}
	if n := w.drainOnce(ctx); n != 1 {
		t.Fatalf("drainOnce processed %d rows, want 1", n)
	}
	if store.issues != 1 {
		t.Fatalf("UpsertIssue called %d times, want 1", store.issues)
	}
	// A processed row leaves the pending set.
	rows, err := q.ClaimPending(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("processed delivery still pending: %d", len(rows))
	}
}

// TestWorkerJobDrainsPastAFullBatch: one run of the worker's job keeps
// claiming while batches come back full, so a backlog larger than a batch
// clears in one wake rather than one batch per idle poll.
func TestWorkerJobDrainsPastAFullBatch(t *testing.T) {
	q := NewWebhookQueue(dbtest.Open(t))
	store := &countingStore{}
	w := NewWorker(q, func() *Receiver { return NewReceiver("secret", store, resolveAcme) })
	ctx := t.Context()
	total := 2*webhookBatchSize + 3
	for i := range total {
		if err := q.Enqueue(ctx, fmt.Sprintf("d%d", i), "issues", []byte(issuesOpenedPayload), 1); err != nil {
			t.Fatal(err)
		}
	}
	j := w.Job()
	if j.Wake == nil || !j.Immediate {
		t.Fatalf("worker job must drain at start and on Wake: %+v", j)
	}
	j.Run(ctx)
	if store.issues != total {
		t.Fatalf("one run applied %d deliveries, want all %d", store.issues, total)
	}
}

func TestWorkerRetriesThenParksPoison(t *testing.T) {
	q := NewWebhookQueue(dbtest.Open(t))
	// A malformed payload makes Process return a 400 error every time.
	w := NewWorker(q, func() *Receiver { return NewReceiver("secret", &countingStore{}, resolveAcme) })

	ctx := context.Background()
	if err := q.Enqueue(ctx, "poison", "issues", []byte("{not json"), 1); err != nil {
		t.Fatal(err)
	}
	// It retries while pending, then parks as failed at webhookMaxAttempts.
	for i := 0; i < webhookMaxAttempts; i++ {
		if got := w.drainOnce(ctx); got != 1 {
			// Still pending and retried each drain until the final attempt.
			if i < webhookMaxAttempts-1 {
				t.Fatalf("attempt %d: drainOnce got %d, want 1 (still pending)", i, got)
			}
		}
	}
	rows, err := q.ClaimPending(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("poison delivery still pending after %d attempts: %d", webhookMaxAttempts, len(rows))
	}
}

// TestWorkerDispatchesBranchDeletion: the async path hands a queued branch
// deletion to the same hook the synchronous receiver does, and marks the
// delivery done.
func TestWorkerDispatchesBranchDeletion(t *testing.T) {
	q := NewWebhookQueue(dbtest.Open(t))
	var got []string
	w := NewWorker(q, func() *Receiver {
		recv := NewReceiver("secret", &countingStore{}, resolveAcme)
		recv.WithBranchDelete(func(_ context.Context, ns, name, ref, before string) {
			got = append(got, ns+"/"+name+" "+ref+" "+before)
		})
		return recv
	})

	ctx := context.Background()
	payload := `{"repository":{"id":1},"ref":"refs/heads/gone","before":"1111111111111111111111111111111111111111","after":"0000000000000000000000000000000000000000","deleted":true}`
	if err := q.Enqueue(ctx, "d1", "push", []byte(payload), 1); err != nil {
		t.Fatal(err)
	}
	if n := w.drainOnce(ctx); n != 1 {
		t.Fatalf("drainOnce processed %d rows, want 1", n)
	}
	want := "acme/site refs/heads/gone 1111111111111111111111111111111111111111"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("branchDelete calls = %q; want [%q]", got, want)
	}
	rows, err := q.ClaimPending(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("processed deletion still pending: %d", len(rows))
	}
}
