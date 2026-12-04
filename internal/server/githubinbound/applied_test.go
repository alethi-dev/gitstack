package githubinbound

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// This file covers the ONLY mirror-metering site. The hook that feeds it moved
// off the RepoResolver deliberately: resolve runs BEFORE every branch's store
// write, so a delivery whose write kept failing resolved -- and metered --
// once per retry attempt, and an event dropped after resolve was metered and
// then discarded. WithApplied fires only after a write that landed.

// flakyStore fails UpsertIssue until the nth call, then succeeds. calls counts
// every attempt so a test can assert the retry actually happened.
type flakyStore struct {
	Store
	succeedOn int // 0 means never succeed
	calls     int
}

func (f *flakyStore) UpsertIssue(context.Context, Issue) error {
	f.calls++
	if f.succeedOn == 0 || f.calls < f.succeedOn {
		return errors.New("transient store failure")
	}
	return nil
}

// checkStore accepts every check write.
type checkStore struct {
	Store
	checks int
}

func (c *checkStore) UpsertCheck(context.Context, Check) error {
	c.checks++
	return nil
}

// meteredWorker wires a worker whose receiver counts one metered operation per
// applied delivery, mirroring how the HTTP node hangs recordSyncOps off
// WithApplied.
func meteredWorker(q *WebhookQueue, store Store, resolve RepoResolver, metered *int) *Worker {
	return NewWorker(q, func() *Receiver {
		recv := NewReceiver("secret", store, resolve)
		recv.WithApplied(func(ns, name string) { *metered++ })
		return recv
	})
}

// TestFailingDeliveryMetersNothingAcrossEveryRetry is the retry-amplification
// regression test. One delivery, a store write that fails on all five attempts:
// the namespace must be charged 0, not 5. Metering off resolve charged one per
// attempt because resolve is a repo-identity lookup, not a success signal.
func TestFailingDeliveryMetersNothingAcrossEveryRetry(t *testing.T) {
	q := NewWebhookQueue(dbtest.Open(t))
	store := &flakyStore{succeedOn: 0} // never succeeds
	metered := 0
	w := meteredWorker(q, store, resolveAcme, &metered)

	ctx := context.Background()
	if err := q.Enqueue(ctx, "d1", "issues", []byte(issuesOpenedPayload), 1); err != nil {
		t.Fatal(err)
	}
	// Drain past webhookMaxAttempts so the delivery is retried to exhaustion.
	for i := 0; i < webhookMaxAttempts+3; i++ {
		w.drainOnce(ctx)
	}

	if store.calls != webhookMaxAttempts {
		t.Fatalf("store write attempted %d times, want %d (the retry cap)", store.calls, webhookMaxAttempts)
	}
	if metered != 0 {
		t.Errorf("metered %d operations for ONE delivery that never persisted; want 0", metered)
	}
}

// TestDeliverySucceedingOnRetryMetersExactlyOnce: the earlier attempts resolved
// the repo too, so a resolver-based meter charged for each of them. One
// delivery is one operation however many attempts it took.
func TestDeliverySucceedingOnRetryMetersExactlyOnce(t *testing.T) {
	q := NewWebhookQueue(dbtest.Open(t))
	store := &flakyStore{succeedOn: 3}
	metered := 0
	w := meteredWorker(q, store, resolveAcme, &metered)

	ctx := context.Background()
	if err := q.Enqueue(ctx, "d1", "issues", []byte(issuesOpenedPayload), 1); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < webhookMaxAttempts; i++ {
		w.drainOnce(ctx)
	}

	if store.calls != 3 {
		t.Fatalf("store write attempted %d times, want 3 (two failures then success)", store.calls)
	}
	if metered != 1 {
		t.Errorf("metered %d for one delivery that landed on attempt 3; want exactly 1", metered)
	}
}

// TestDroppedEventsMeterNothing covers the metered-then-discarded cases: an
// event that resolves and is then thrown away must cost nothing.
func TestDroppedEventsMeterNothing(t *testing.T) {
	tests := []struct {
		name    string
		event   string
		payload string
	}{
		{
			// applyCheck resolves, then drops on an empty commit SHA.
			name:    "check with no commit sha",
			event:   "check_run",
			payload: `{"repository":{"id":1},"check_run":{"name":"build","status":"completed","conclusion":"success","head_sha":""}}`,
		},
		{
			// A deleted ref with no branch-delete hook wired has nowhere to
			// go, so it is dropped (the hook itself is covered below).
			name:    "push deleting a branch",
			event:   "push",
			payload: `{"repository":{"id":1},"ref":"refs/heads/gone","after":"0000000000000000000000000000000000000000","deleted":true}`,
		},
		{
			// A tag push is not a branch push.
			name:    "push to a non-branch ref",
			event:   "push",
			payload: `{"repository":{"id":1},"ref":"refs/tags/v1","after":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`,
		},
		{
			name:    "ping",
			event:   "ping",
			payload: `{"zen":"hi"}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			metered := 0
			recv := NewReceiver("secret", &checkStore{}, resolveAcme)
			recv.WithApplied(func(ns, name string) { metered++ })

			status, err := recv.Process(context.Background(), tc.event, []byte(tc.payload))
			if err != nil || status != 200 {
				t.Fatalf("Process = %d, %v; want 200, nil (a dropped event is still handled)", status, err)
			}
			if metered != 0 {
				t.Errorf("metered %d for a dropped event; want 0", metered)
			}
		})
	}
}

// TestUnmirroredRepoMetersNothing guards the behaviour that was already right:
// an event for a repository GitStack does not mirror costs nobody anything.
func TestUnmirroredRepoMetersNothing(t *testing.T) {
	metered := 0
	recv := NewReceiver("secret", &countingStore{}, func(context.Context, int64, int64) (string, string, bool) {
		return "", "", false
	})
	recv.WithApplied(func(ns, name string) { metered++ })

	status, err := recv.Process(context.Background(), "issues", []byte(issuesOpenedPayload))
	if err != nil || status != 200 {
		t.Fatalf("Process = %d, %v; want 200, nil", status, err)
	}
	if metered != 0 {
		t.Errorf("metered %d for an unmirrored repo; want 0", metered)
	}
}

// TestAppliedFiresOnceForAnAppliedDelivery is the positive control: the zeros
// above are the drop guards, not a hook that never fires.
func TestAppliedFiresOnceForAnAppliedDelivery(t *testing.T) {
	var got []string
	recv := NewReceiver("secret", &countingStore{}, resolveAcme)
	recv.WithApplied(func(ns, name string) { got = append(got, ns+"/"+name) })

	status, err := recv.Process(context.Background(), "issues", []byte(issuesOpenedPayload))
	if err != nil || status != 200 {
		t.Fatalf("Process = %d, %v; want 200, nil", status, err)
	}
	if len(got) != 1 || got[0] != "acme/site" {
		t.Errorf("applied fired %v; want exactly one acme/site", got)
	}
}

// TestAppliedHookIsNilSafe: NewReceiver leaves the hook unset, and every
// existing caller relies on that.
func TestAppliedHookIsNilSafe(t *testing.T) {
	recv := NewReceiver("secret", &countingStore{}, resolveAcme)
	if status, err := recv.Process(context.Background(), "issues", []byte(issuesOpenedPayload)); err != nil || status != 200 {
		t.Fatalf("Process with no applied hook = %d, %v; want 200, nil", status, err)
	}
}

// TestAppliedFiresOnceForAFollowedBranchDeletion: a branch deletion handed to
// the branch-delete hook is one applied mirror event, metered once, the same
// as a branch push handed to the branch-sync hook.
func TestAppliedFiresOnceForAFollowedBranchDeletion(t *testing.T) {
	var got []string
	recv := NewReceiver("secret", &countingStore{}, resolveAcme)
	recv.WithBranchDelete(func(context.Context, string, string, string, string) {})
	recv.WithApplied(func(ns, name string) { got = append(got, ns+"/"+name) })

	payload := `{"repository":{"id":1},"ref":"refs/heads/gone","before":"1111111111111111111111111111111111111111","after":"0000000000000000000000000000000000000000","deleted":true}`
	status, err := recv.Process(context.Background(), "push", []byte(payload))
	if err != nil || status != 200 {
		t.Fatalf("Process = %d, %v; want 200, nil", status, err)
	}
	if len(got) != 1 || got[0] != "acme/site" {
		t.Errorf("applied fired %v; want exactly one acme/site", got)
	}
}
