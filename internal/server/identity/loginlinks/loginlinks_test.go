package loginlinks_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/loginlinks"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

const aliceULID = "01HZAAAAAAAAAAAAAAAAAAAAAA"

func newStore(t *testing.T) *loginlinks.Store {
	t.Helper()
	sqlDB := dbtest.Open(t)
	if err := users.NewPostgresStore(sqlDB).Add(context.Background(), users.User{ULID: aliceULID, Handle: "alice"}); err != nil {
		t.Fatalf("add user: %v", err)
	}
	return loginlinks.NewStore(sqlDB)
}

func TestUseOnce(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	tok, exp, err := s.Mint(ctx, aliceULID, true)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	if d := time.Until(exp); d < 9*time.Minute || d > loginlinks.TTL {
		t.Fatalf("expires in %v, want about %v", d, loginlinks.TTL)
	}
	got, err := s.Use(ctx, tok)
	if err != nil {
		t.Fatalf("use: %v", err)
	}
	if got.UserULID != aliceULID || !got.Admin {
		t.Fatalf("use = %+v, want alice with admin", got)
	}
	if _, err := s.Use(ctx, tok); !errors.Is(err, loginlinks.ErrInvalid) {
		t.Fatalf("second use: err = %v, want ErrInvalid", err)
	}
}

func TestUseRefusesUnknownAndExpired(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	for _, tok := range []string{"", "not-a-token", string(make([]byte, 200))} {
		if _, err := s.Use(ctx, tok); !errors.Is(err, loginlinks.ErrInvalid) {
			t.Fatalf("use %q: err = %v, want ErrInvalid", tok, err)
		}
	}
	tok, _, err := s.Mint(ctx, aliceULID, false)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	s.SetClock(func() time.Time { return time.Now().Add(loginlinks.TTL + time.Second) })
	if _, err := s.Use(ctx, tok); !errors.Is(err, loginlinks.ErrInvalid) {
		t.Fatalf("expired use: err = %v, want ErrInvalid", err)
	}
}

// A new link for a user replaces the one before it, if that one was never
// used.
func TestMintReplacesUnusedLink(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	first, _, err := s.Mint(ctx, aliceULID, false)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	second, _, err := s.Mint(ctx, aliceULID, false)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	if _, err := s.Use(ctx, first); !errors.Is(err, loginlinks.ErrInvalid) {
		t.Fatalf("replaced link: err = %v, want ErrInvalid", err)
	}
	if _, err := s.Use(ctx, second); err != nil {
		t.Fatalf("newest link: %v", err)
	}
}

// Two uses of one link at once: exactly one wins.
func TestUseRaceOneWins(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	for round := range 10 {
		tok, _, err := s.Mint(ctx, aliceULID, false)
		if err != nil {
			t.Fatalf("mint: %v", err)
		}
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i := range errs {
			wg.Go(func() { _, errs[i] = s.Use(ctx, tok) })
		}
		wg.Wait()
		won := 0
		for _, err := range errs {
			switch {
			case err == nil:
				won++
			case !errors.Is(err, loginlinks.ErrInvalid):
				t.Fatalf("round %d: %v", round, err)
			}
		}
		if won != 1 {
			t.Fatalf("round %d: %d uses won, want 1", round, won)
		}
	}
}
