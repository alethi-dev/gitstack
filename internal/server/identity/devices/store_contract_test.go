package devices

import (
	"context"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// runStoreContract is the shared contract every Store impl must pass.
// Call it from each impl's test file:
// runStoreContract(t, func(t *testing.T) Store { ... }).
func runStoreContract(t *testing.T, newStore func(t *testing.T) Store) {
	t.Helper()

	freshTime := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)

	t.Run("ByULIDHitAndMiss", func(t *testing.T) {
		s := newStore(t)
		dULID, _ := ulid.New()
		uULID, _ := ulid.New()
		d := Device{
			ULID: dULID, UserULID: uULID, Name: "joel-mbp",
			TokenHash: auth.HashToken("tok"),
			CreatedAt: freshTime.Format(time.RFC3339),
		}
		if err := s.Create(context.Background(), d); err != nil {
			t.Fatalf("Create: %v", err)
		}
		got, ok := s.ByULID(context.Background(), dULID)
		if !ok || got.Name != "joel-mbp" {
			t.Errorf("ByULID(hit) = (%+v, %v)", got, ok)
		}
		if _, ok := s.ByULID(context.Background(), "01J000000000000000000000ZZ"); ok {
			t.Errorf("ByULID(miss) returned ok=true")
		}
	})

	t.Run("ByTokenHashHitAndMiss", func(t *testing.T) {
		s := newStore(t)
		dULID, _ := ulid.New()
		uULID, _ := ulid.New()
		hash := auth.HashToken("tok")
		_ = s.Create(context.Background(), Device{
			ULID: dULID, UserULID: uULID, Name: "n", TokenHash: hash,
			CreatedAt: freshTime.Format(time.RFC3339),
		})
		got, ok := s.ByTokenHash(context.Background(), hash)
		if !ok || got.ULID != dULID {
			t.Errorf("ByTokenHash(hit) = (%+v, %v)", got, ok)
		}
		if _, ok := s.ByTokenHash(context.Background(), "sha256:deadbeef"); ok {
			t.Errorf("ByTokenHash(miss) returned ok=true")
		}
	})

	t.Run("AgentFlagRoundTrips", func(t *testing.T) {
		s := newStore(t)
		uULID, _ := ulid.New()
		agent, _ := ulid.New()
		human, _ := ulid.New()
		ctx := context.Background()
		if err := s.Create(ctx, Device{ULID: agent, UserULID: uULID, Name: "agent", TokenHash: auth.HashToken("agent"),
			CreatedAt: freshTime.Format(time.RFC3339), Agent: true}); err != nil {
			t.Fatalf("Create(agent): %v", err)
		}
		if err := s.Create(ctx, Device{ULID: human, UserULID: uULID, Name: "human", TokenHash: auth.HashToken("human"),
			CreatedAt: freshTime.Add(time.Second).Format(time.RFC3339)}); err != nil {
			t.Fatalf("Create(human): %v", err)
		}
		if got, ok := s.ByULID(ctx, agent); !ok || !got.Agent {
			t.Errorf("ByULID(agent).Agent = %v (ok %v); want true", got.Agent, ok)
		}
		if got, ok := s.ByTokenHash(ctx, auth.HashToken("agent")); !ok || !got.Agent {
			t.Errorf("ByTokenHash(agent).Agent = %v (ok %v); want true", got.Agent, ok)
		}
		if got, ok := s.ByTokenHash(ctx, auth.HashToken("human")); !ok || got.Agent {
			t.Errorf("ByTokenHash(human).Agent = %v (ok %v); want false", got.Agent, ok)
		}
		// Touch and SetClientVersion leave the flag as it was minted.
		if err := s.Touch(ctx, agent, freshTime.Add(time.Hour), "203.0.113.9"); err != nil {
			t.Fatalf("Touch: %v", err)
		}
		if err := s.SetClientVersion(ctx, agent, "0.22.0"); err != nil {
			t.Fatalf("SetClientVersion: %v", err)
		}
		got := s.ByUser(ctx, uULID)
		if len(got) != 2 || got[0].ULID != agent || !got[0].Agent || got[1].Agent {
			t.Errorf("ByUser = %+v; want the agent device flagged and the human one not", got)
		}
	})

	t.Run("ByUserOrdersByCreatedAtAsc", func(t *testing.T) {
		s := newStore(t)
		uULID, _ := ulid.New()
		a, _ := ulid.New()
		b, _ := ulid.New()
		c, _ := ulid.New()
		_ = s.Create(context.Background(), Device{ULID: b, UserULID: uULID, Name: "b", TokenHash: "sha256:b",
			CreatedAt: "2026-05-29T12:00:01Z"})
		_ = s.Create(context.Background(), Device{ULID: a, UserULID: uULID, Name: "a", TokenHash: "sha256:a",
			CreatedAt: "2026-05-29T12:00:00Z"})
		_ = s.Create(context.Background(), Device{ULID: c, UserULID: uULID, Name: "c", TokenHash: "sha256:c",
			CreatedAt: "2026-05-29T12:00:02Z"})
		got := s.ByUser(context.Background(), uULID)
		if len(got) != 3 {
			t.Fatalf("ByUser len = %d; want 3", len(got))
		}
		if got[0].Name != "a" || got[1].Name != "b" || got[2].Name != "c" {
			t.Errorf("ByUser order = [%s %s %s]; want [a b c]",
				got[0].Name, got[1].Name, got[2].Name)
		}
	})

	t.Run("ByUserExcludesOtherUsers", func(t *testing.T) {
		s := newStore(t)
		alice, _ := ulid.New()
		bob, _ := ulid.New()
		a1, _ := ulid.New()
		b1, _ := ulid.New()
		_ = s.Create(context.Background(), Device{ULID: a1, UserULID: alice, Name: "alice-cli",
			TokenHash: "sha256:a1", CreatedAt: "2026-05-29T12:00:00Z"})
		_ = s.Create(context.Background(), Device{ULID: b1, UserULID: bob, Name: "bob-cli",
			TokenHash: "sha256:b1", CreatedAt: "2026-05-29T12:00:00Z"})
		got := s.ByUser(context.Background(), alice)
		if len(got) != 1 || got[0].Name != "alice-cli" {
			t.Errorf("ByUser(alice) = %+v", got)
		}
	})

	t.Run("CreateRejectsDuplicateULID", func(t *testing.T) {
		s := newStore(t)
		dULID, _ := ulid.New()
		uULID, _ := ulid.New()
		_ = s.Create(context.Background(), Device{ULID: dULID, UserULID: uULID, Name: "a", TokenHash: "sha256:a",
			CreatedAt: freshTime.Format(time.RFC3339)})
		err := s.Create(context.Background(), Device{ULID: dULID, UserULID: uULID, Name: "b", TokenHash: "sha256:b",
			CreatedAt: freshTime.Format(time.RFC3339)})
		if err == nil {
			t.Errorf("duplicate ULID accepted")
		}
	})

	t.Run("TouchUpdatesLastSeen", func(t *testing.T) {
		s := newStore(t)
		dULID, _ := ulid.New()
		uULID, _ := ulid.New()
		_ = s.Create(context.Background(), Device{ULID: dULID, UserULID: uULID, Name: "n", TokenHash: "sha256:t",
			CreatedAt: freshTime.Format(time.RFC3339)})
		later := freshTime.Add(2 * time.Minute)
		if err := s.Touch(context.Background(), dULID, later, "203.0.113.7"); err != nil {
			t.Fatalf("Touch: %v", err)
		}
		got, ok := s.ByULID(context.Background(), dULID)
		if !ok {
			t.Fatalf("ByULID after Touch: not found")
		}
		if got.LastSeenAt != later.Format(time.RFC3339) {
			t.Errorf("LastSeenAt = %q; want %q", got.LastSeenAt, later.Format(time.RFC3339))
		}
		if got.LastSeenIP != "203.0.113.7" {
			t.Errorf("LastSeenIP = %q; want %q", got.LastSeenIP, "203.0.113.7")
		}
	})

	t.Run("TouchDebounceCoalescesWithin60s", func(t *testing.T) {
		s := newStore(t)
		dULID, _ := ulid.New()
		uULID, _ := ulid.New()
		_ = s.Create(context.Background(), Device{ULID: dULID, UserULID: uULID, Name: "n", TokenHash: "sha256:t",
			CreatedAt: freshTime.Format(time.RFC3339)})

		// First Touch always lands.
		first := freshTime.Add(1 * time.Second)
		if err := s.Touch(context.Background(), dULID, first, "1.1.1.1"); err != nil {
			t.Fatal(err)
		}
		// Second Touch 30s later is within the 60s window: must be a no-op.
		within := freshTime.Add(31 * time.Second)
		if err := s.Touch(context.Background(), dULID, within, "2.2.2.2"); err != nil {
			t.Fatal(err)
		}
		got, _ := s.ByULID(context.Background(), dULID)
		if got.LastSeenAt != first.Format(time.RFC3339) {
			t.Errorf("debounce broken: LastSeenAt = %q; want %q (first)",
				got.LastSeenAt, first.Format(time.RFC3339))
		}
		if got.LastSeenIP != "1.1.1.1" {
			t.Errorf("debounce broken: LastSeenIP = %q; want 1.1.1.1", got.LastSeenIP)
		}

		// Third Touch past the window must land.
		past := freshTime.Add(90 * time.Second)
		if err := s.Touch(context.Background(), dULID, past, "3.3.3.3"); err != nil {
			t.Fatal(err)
		}
		got, _ = s.ByULID(context.Background(), dULID)
		if got.LastSeenAt != past.Format(time.RFC3339) {
			t.Errorf("post-window Touch lost: LastSeenAt = %q; want %q",
				got.LastSeenAt, past.Format(time.RFC3339))
		}
		if got.LastSeenIP != "3.3.3.3" {
			t.Errorf("post-window Touch lost: LastSeenIP = %q; want 3.3.3.3", got.LastSeenIP)
		}
	})

	t.Run("TouchOnMissingReturnsErrNotFound", func(t *testing.T) {
		s := newStore(t)
		err := s.Touch(context.Background(), "01J000000000000000000000ZZ", freshTime, "1.1.1.1")
		if err == nil {
			t.Errorf("Touch on missing accepted")
		}
	})

	t.Run("DeleteIsIdempotentAtTheReaderLevel", func(t *testing.T) {
		s := newStore(t)
		dULID, _ := ulid.New()
		uULID, _ := ulid.New()
		_ = s.Create(context.Background(), Device{ULID: dULID, UserULID: uULID, Name: "n", TokenHash: "sha256:t",
			CreatedAt: freshTime.Format(time.RFC3339)})
		if err := s.Delete(context.Background(), dULID); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if _, ok := s.ByULID(context.Background(), dULID); ok {
			t.Errorf("ByULID still finds device after Delete")
		}
		if _, ok := s.ByTokenHash(context.Background(), "sha256:t"); ok {
			t.Errorf("ByTokenHash still finds device after Delete")
		}
	})

	t.Run("DeleteOnMissingReturnsErrNotFound", func(t *testing.T) {
		s := newStore(t)
		err := s.Delete(context.Background(), "01J000000000000000000000ZZ")
		if err == nil {
			t.Errorf("Delete on missing accepted")
		}
	})
	t.Run("ClientVersionRoundTripsAndPicksMostRecentDevice", func(t *testing.T) {
		s := newStore(t)
		uULID, _ := ulid.New()
		older, _ := ulid.New()
		newer, _ := ulid.New()
		silent, _ := ulid.New()
		for _, d := range []Device{
			{ULID: older, LastSeenAt: "2026-05-29T10:00:00Z"},
			{ULID: newer, LastSeenAt: "2026-05-29T11:00:00Z"},
			// Seen last, but never reported a version: skipped.
			{ULID: silent, LastSeenAt: "2026-05-29T12:00:00Z"},
		} {
			d.UserULID, d.Name, d.TokenHash = uULID, "n", "sha256:"+d.ULID
			if err := s.Create(context.Background(), d); err != nil {
				t.Fatalf("Create: %v", err)
			}
		}
		if got := s.LatestClientVersion(context.Background(), uULID); got != "" {
			t.Errorf("LatestClientVersion before any report = %q, want empty", got)
		}
		if err := s.SetClientVersion(context.Background(), older, "0.6.0"); err != nil {
			t.Fatalf("SetClientVersion: %v", err)
		}
		if err := s.SetClientVersion(context.Background(), newer, "0.7.1"); err != nil {
			t.Fatalf("SetClientVersion: %v", err)
		}
		if got, _ := s.ByULID(context.Background(), newer); got.LastClientVersion != "0.7.1" {
			t.Errorf("ByULID LastClientVersion = %q, want 0.7.1", got.LastClientVersion)
		}
		if got := s.LatestClientVersion(context.Background(), uULID); got != "0.7.1" {
			t.Errorf("LatestClientVersion = %q, want the most recently seen device's 0.7.1", got)
		}
		if err := s.SetClientVersion(context.Background(), "01J000000000000000000000ZZ", "0.7.1"); err == nil {
			t.Errorf("SetClientVersion on missing accepted")
		}
	})
}
