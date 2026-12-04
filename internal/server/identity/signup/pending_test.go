package signup

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

func TestPendingStoreGetTakeExpire(t *testing.T) {
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	s := NewPendingStore(func() time.Time { return now })
	p := Pending{Method: MethodGitHub, GitHub: users.GitHubProfile{ID: 42, Login: "newbie"}, ExpiresAt: now.Add(PendingTTL)}
	if err := s.Put(context.Background(), "k", p); err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := s.Get(context.Background(), "k"); !ok || got.GitHub.ID != 42 {
		t.Fatalf("Get = %+v, %v", got, ok)
	}
	if _, ok, _ := s.Get(context.Background(), ""); ok {
		t.Error("Get(\"\") found an entry")
	}
	if _, ok, _ := s.Take(context.Background(), "k"); !ok {
		t.Fatal("Take missed a live entry")
	}
	if _, ok, _ := s.Take(context.Background(), "k"); ok {
		t.Error("Take is not single-use")
	}
	_ = s.Put(context.Background(), "old", p)
	now = now.Add(PendingTTL + time.Second)
	if _, ok, _ := s.Get(context.Background(), "old"); ok {
		t.Error("Get returned an expired entry")
	}
}

func TestPendingStoreCaps(t *testing.T) {
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	s := NewPendingStore(func() time.Time { return now })
	pend := func(client string) Pending {
		return Pending{Method: MethodGitHub, ClientKey: client, ExpiresAt: now.Add(PendingTTL)}
	}
	// One client's ninth pending signup cancels its own oldest.
	_ = s.Put(context.Background(), "other", pend("198.51.100.2"))
	for i := range MaxPendingPerClient + 1 {
		if err := s.Put(context.Background(), fmt.Sprintf("mine-%d", i), pend("203.0.113.9")); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok, _ := s.Get(context.Background(), "mine-0"); ok {
		t.Error("the client's oldest pending signup survived its cap")
	}
	if _, ok, _ := s.Get(context.Background(), "other"); !ok {
		t.Error("another client's pending signup was cancelled")
	}
	// A full store still refuses.
	full := NewPendingStore(func() time.Time { return now })
	for i := range MaxPending {
		if err := full.Put(context.Background(), fmt.Sprintf("k-%d", i), pend(fmt.Sprintf("c-%d", i/MaxPendingPerClient))); err != nil {
			t.Fatalf("Put #%d: %v", i, err)
		}
	}
	if err := full.Put(context.Background(), "one-more", pend("a-new-client")); !errors.Is(err, ErrStoreFull) {
		t.Fatalf("Put at the cap = %v; want ErrStoreFull", err)
	}
}

// Update edits the live entry in place and keeps its expiry; with no live
// entry it changes nothing and says so.
func TestPendingStoreUpdate(t *testing.T) {
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	s := NewPendingStore(func() time.Time { return now })
	exp := now.Add(PendingTTL)
	if err := s.Put(context.Background(), "k", Pending{Method: MethodGitHub, ExpiresAt: exp}); err != nil {
		t.Fatal(err)
	}
	found, err := s.Update(context.Background(), "k", func(p *Pending) { p.LinkChosen = true })
	if err != nil || !found {
		t.Fatalf("Update = %v, %v; want found", found, err)
	}
	if got, ok, _ := s.Get(context.Background(), "k"); !ok || !got.LinkChosen || !got.ExpiresAt.Equal(exp) {
		t.Fatalf("after Update: %+v, %v; want LinkChosen with the same expiry", got, ok)
	}
	called := false
	if found, err := s.Update(context.Background(), "missing", func(*Pending) { called = true }); found || err != nil || called {
		t.Fatalf("Update of a missing key = %v, %v (called %v); want nothing", found, err, called)
	}
	now = exp.Add(time.Second)
	if found, _ := s.Update(context.Background(), "k", func(*Pending) { called = true }); found || called {
		t.Fatal("Update reached an expired entry")
	}
}
