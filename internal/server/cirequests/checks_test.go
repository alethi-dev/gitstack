package cirequests_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
)

func reviewRequest(repoID string) cirequests.CheckRequest {
	return cirequests.CheckRequest{RepoID: repoID, IntegrationID: "01BK", Target: connect.TargetReview, Ref: "refs/heads/dana/tagline",
		SHA: "c3d4", Base: "a1b2", ReviewID: "R12", Stack: "dana/tagline",
		Checks: []connect.CheckSpec{{Name: "triage", Labels: []string{"docs-only"}}, {Name: "lint"}}}
}

func TestCheckRequestSendThenCancel(t *testing.T) {
	ctx := context.Background()
	s, now, repoID := seed(t)
	in := reviewRequest(repoID)
	in.Deadline = now.Add(time.Hour)
	r, err := s.EnqueueCheckRequest(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if r.ID == "" || r.Delivery == "" || r.ID == r.Delivery || r.State != cirequests.StatePending || len(r.Checks) != 2 ||
		r.Checks[1].Labels == nil || !r.Deadline.Equal(now.Add(time.Hour)) {
		t.Fatalf("queued = %+v", r)
	}
	if spec, ok := r.Check("triage"); !ok || spec.Labels[0] != "docs-only" {
		t.Fatalf("Check(triage) = %+v %v", spec, ok)
	}
	// One request per builder per target, but a second request for the
	// same commit (another target, or more checks) is its own.
	other := reviewRequest(repoID)
	other.Target, other.ReviewID, other.Base = connect.TargetBatch, "", ""
	if _, err := s.EnqueueCheckRequest(ctx, other); err != nil {
		t.Fatalf("a batch request on the same commit: %v", err)
	}

	claimed, err := s.ClaimCheckRequests(ctx, 10)
	if err != nil || len(claimed) != 2 || claimed[0].Attempt != 1 {
		t.Fatalf("claimed = %+v %v", claimed, err)
	}
	if again, _ := s.ClaimCheckRequests(ctx, 10); len(again) != 0 {
		t.Fatalf("claimed twice: %+v", again)
	}
	if err := s.FinishCheckRequest(ctx, r.ID, "7", "https://ci/7"); err != nil {
		t.Fatal(err)
	}
	got, _, _ := s.GetCheckRequest(ctx, r.ID)
	if got.State != cirequests.StateSent || got.ExternalID != "7" || got.Cancelled() {
		t.Fatalf("after the send = %+v", got)
	}
	// Cancelling a sent request queues a cancel, which the job claims.
	got, err = s.CancelCheckRequest(ctx, r.ID)
	if err != nil || got.CancelState != cirequests.StatePending || got.CancelDelivery == "" || !got.Cancelled() {
		t.Fatalf("cancelled = %+v %v", got, err)
	}
	cancels, err := s.ClaimCheckCancels(ctx, 10)
	if err != nil || len(cancels) != 1 || cancels[0].ID != r.ID || cancels[0].CancelAttempt != 1 {
		t.Fatalf("cancels = %+v %v", cancels, err)
	}
	if err := s.RetryCheckCancel(ctx, cancels[0], errors.New("503"), false); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Minute)
	cancels, _ = s.ClaimCheckCancels(ctx, 10)
	if len(cancels) != 1 {
		t.Fatalf("the cancel was not tried again: %+v", cancels)
	}
	if err := s.FinishCheckCancel(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	got, _, _ = s.GetCheckRequest(ctx, r.ID)
	if got.CancelState != cirequests.StateSent {
		t.Fatalf("after the cancel = %+v", got)
	}
	// A second cancel changes nothing.
	if again, err := s.CancelCheckRequest(ctx, r.ID); err != nil || again.CancelDelivery != got.CancelDelivery || again.CancelState != cirequests.StateSent {
		t.Fatalf("second cancel = %+v %v", again, err)
	}
	if _, err := s.CancelCheckRequest(ctx, "01NONE"); !errors.Is(err, cirequests.ErrNotFound) {
		t.Fatalf("cancel of nothing = %v", err)
	}
}

func TestCheckRequestCancelledBeforeOrWhileSent(t *testing.T) {
	ctx := context.Background()
	s, _, repoID := seed(t)
	// Cancelled before any send: never sent, no cancel to deliver.
	r, _ := s.EnqueueCheckRequest(ctx, reviewRequest(repoID))
	got, err := s.CancelCheckRequest(ctx, r.ID)
	if err != nil || got.State != cirequests.StateCancelled || got.CancelState != "" {
		t.Fatalf("cancelled before the send = %+v %v", got, err)
	}
	if claimed, _ := s.ClaimCheckRequests(ctx, 10); len(claimed) != 0 {
		t.Fatalf("a cancelled request was claimed: %+v", claimed)
	}
	// Cancelled while a send held it: the send went out, so its cancel is
	// queued; a failed send stays cancelled.
	r2, _ := s.EnqueueCheckRequest(ctx, reviewRequest(repoID))
	if _, ok, _ := s.ClaimCheckRequest(ctx, r2.ID); !ok {
		t.Fatal("ClaimCheckRequest took nothing")
	}
	if _, err := s.CancelCheckRequest(ctx, r2.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishCheckRequest(ctx, r2.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	got, _, _ = s.GetCheckRequest(ctx, r2.ID)
	if got.State != cirequests.StateSent || got.CancelState != cirequests.StatePending || got.CancelDelivery == "" {
		t.Fatalf("cancelled during the send = %+v", got)
	}
	r3, _ := s.EnqueueCheckRequest(ctx, reviewRequest(repoID))
	claimed, _, _ := s.ClaimCheckRequest(ctx, r3.ID)
	_, _ = s.CancelCheckRequest(ctx, r3.ID)
	if err := s.RetryCheckRequest(ctx, claimed, errors.New("timeout"), false); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.GetCheckRequest(ctx, r3.ID); got.State != cirequests.StateCancelled {
		t.Fatalf("a failed send after a cancel = %+v", got)
	}
}

func TestCheckRequestLimitsAndLookups(t *testing.T) {
	ctx := context.Background()
	s, now, repoID := seed(t)
	bad := []cirequests.CheckRequest{
		{RepoID: repoID, IntegrationID: "01BK", Target: "review", SHA: "x"},
		{RepoID: repoID, IntegrationID: "01BK", Target: "nightly", SHA: "x", Checks: []connect.CheckSpec{{Name: "a"}}},
		{RepoID: repoID, IntegrationID: "01BK", Target: "batch", SHA: "x", Checks: []connect.CheckSpec{{Name: "a"}, {Name: "a"}}},
		{RepoID: repoID, IntegrationID: "01BK", Target: "batch", SHA: "x", Checks: make([]connect.CheckSpec, 101)},
	}
	for i, r := range bad {
		if _, err := s.EnqueueCheckRequest(ctx, r); !errors.Is(err, cirequests.ErrBadCheckRequest) {
			t.Errorf("bad request %d: err = %v", i, err)
		}
	}
	r, _ := s.EnqueueCheckRequest(ctx, reviewRequest(repoID))
	if list, _ := s.CheckRequestsForReview(ctx, repoID, "R12", 10); len(list) != 1 || list[0].ID != r.ID {
		t.Fatalf("for review = %+v", list)
	}
	if list, _ := s.CheckRequestsForTarget(ctx, "01BK", connect.TargetReview, "R12", "c3d4", ""); len(list) != 1 {
		t.Fatalf("for target = %+v", list)
	}
	if list, _ := s.CheckRequestsForTarget(ctx, "01BK", connect.TargetReview, "R12", "c3d4", "refs/heads/other"); len(list) != 0 {
		t.Fatalf("for another ref = %+v", list)
	}
	if list, _ := s.CheckRequestsForCommit(ctx, "01BK", "c3d4"); len(list) != 1 {
		t.Fatalf("for commit = %+v", list)
	}
	// A request's deadline defaults to an hour; past it, it is listed once
	// until marked.
	if !r.Deadline.Equal(now.Add(time.Hour)) {
		t.Fatalf("deadline = %v", r.Deadline)
	}
	if past, _ := s.CheckRequestsPastDeadline(ctx, 10); len(past) != 0 {
		t.Fatalf("past deadline too early: %+v", past)
	}
	*now = now.Add(2 * time.Hour)
	past, _ := s.CheckRequestsPastDeadline(ctx, 10)
	if len(past) != 1 {
		t.Fatalf("past deadline = %+v", past)
	}
	if err := s.MarkCheckRequestExpired(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	if past, _ := s.CheckRequestsPastDeadline(ctx, 10); len(past) != 0 {
		t.Fatalf("listed after it was marked: %+v", past)
	}
	// A webhook builder's check counts as sent once its check request was
	// tried.
	if sent, _ := s.Sent(ctx, "01BK", "c3d4"); sent {
		t.Fatal("sent before any try")
	}
	_, _, _ = s.ClaimCheckRequest(ctx, r.ID)
	if sent, _ := s.Sent(ctx, "01BK", "c3d4"); !sent {
		t.Fatal("not sent after a try")
	}
}

func TestLastDelivery(t *testing.T) {
	ctx := context.Background()
	s, now, repoID := seed(t)
	if _, ok, err := s.LastDelivery(ctx, "01BK"); ok || err != nil {
		t.Fatalf("before any delivery = %v %v", ok, err)
	}
	r, _ := s.EnqueueCheckRequest(ctx, reviewRequest(repoID))
	claimed, _, _ := s.ClaimCheckRequest(ctx, r.ID)
	if err := s.RetryCheckRequest(ctx, claimed, errors.New("connection refused"), false); err != nil {
		t.Fatal(err)
	}
	d, ok, err := s.LastDelivery(ctx, "01BK")
	if err != nil || !ok || !d.Failed || d.Error != "connection refused" || !d.At.Equal(*now) {
		t.Fatalf("after a failure = %+v %v %v", d, ok, err)
	}
	*now = now.Add(time.Hour)
	_, _, _ = s.ClaimCheckRequest(ctx, r.ID)
	if err := s.FinishCheckRequest(ctx, r.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	if d, _, _ := s.LastDelivery(ctx, "01BK"); d.Failed || !d.At.Equal(*now) {
		t.Fatalf("after a send = %+v", d)
	}
}

// The planner's lock on a stack is one holder at a time across servers
// (each taker holds its own connection, as two servers would): a second
// taker waits until the first lets go, or gives up with its context.
// Another stack's lock is free meanwhile.
func TestLockStackOneHolderAtATime(t *testing.T) {
	ctx := context.Background()
	a, _, repoID := seed(t)
	unlock, err := a.LockStack(ctx, repoID, "feat")
	if err != nil {
		t.Fatal(err)
	}
	other, err := a.LockStack(ctx, repoID, "other")
	if err != nil {
		t.Fatalf("another stack's lock: %v", err)
	}
	other()

	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := a.LockStack(short, repoID, "feat"); err == nil {
		t.Fatal("a second holder took a held stack's lock")
	}

	got := make(chan struct{})
	go func() {
		defer close(got)
		u, err := a.LockStack(ctx, repoID, "feat")
		if err != nil {
			t.Error(err)
			return
		}
		u()
	}()
	select {
	case <-got:
		t.Fatal("the waiter took the lock before it was let go")
	case <-time.After(200 * time.Millisecond):
	}
	unlock()
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the waiter never took the lock after it was let go")
	}
}
