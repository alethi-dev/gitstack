package recoverycodes_test

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/recoverycodes"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

const (
	aliceULID = "01HZAAAAAAAAAAAAAAAAAAAAAA"
	bobULID   = "01HZBBBBBBBBBBBBBBBBBBBBBB"
)

// set generates a set and stores it as userULID's.
func set(t *testing.T, s *recoverycodes.Store, userULID string) []string {
	t.Helper()
	codes, err := recoverycodes.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Replace(context.Background(), userULID, codes); err != nil {
		t.Fatalf("replace: %v", err)
	}
	return codes
}

func newStore(t *testing.T) *recoverycodes.Store {
	t.Helper()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	for _, u := range []users.User{{ULID: aliceULID, Handle: "alice"}, {ULID: bobULID, Handle: "bob"}} {
		if err := us.Add(context.Background(), u); err != nil {
			t.Fatalf("add user: %v", err)
		}
	}
	return recoverycodes.NewStore(sqlDB)
}

var codeFormat = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{4}(-[0-9A-HJKMNP-TV-Z]{4}){3}$`)

func TestGenerate(t *testing.T) {
	codes, err := recoverycodes.Generate()
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if len(codes) != recoverycodes.SetSize {
		t.Fatalf("got %d codes, want %d", len(codes), recoverycodes.SetSize)
	}
	seen := map[string]bool{}
	for _, c := range codes {
		if !codeFormat.MatchString(c) {
			t.Errorf("code %q is not four groups of four Crockford characters", c)
		}
		if seen[c] {
			t.Errorf("code %q repeats", c)
		}
		seen[c] = true
		if canon, ok := recoverycodes.Normalize(c); !ok || recoverycodes.Format(canon) != c {
			t.Errorf("Normalize(%q) = %q, %v; want it back", c, canon, ok)
		}
	}
}

func TestNormalize(t *testing.T) {
	const canon = "ABCD0123EFGH4567"
	for _, in := range []string{
		"ABCD-0123-EFGH-4567",
		"abcd-0123-efgh-4567",
		"abcd 0123 efgh 4567",
		"  ABCD0123EFGH4567  ",
		"ab-cd 01-23efgh-45 67",
		"ABCD-O123-EFGH-4567", // O for 0
		"ABCD-0I23-EFGH-4567", // I for 1
		"ABCD-0l23-EFGH-4567", // l for 1
		"\tABCD-0123-EFGH-4567\t",
	} {
		got, ok := recoverycodes.Normalize(in)
		if !ok || got != canon {
			t.Errorf("Normalize(%q) = %q, %v; want %q", in, got, ok, canon)
		}
	}
	for _, in := range []string{
		"",
		"ABCD-0123-EFGH-456",   // short
		"ABCD-0123-EFGH-45678", // long
		"ABCD-0123-EFGH-456U",  // U is not in the alphabet
		"ABCD_0123_EFGH_4567",  // underscores
		"ABCD-0123-EFGH-456!",
		strings.Repeat("-", 100) + "ABCD0123EFGH4567",
	} {
		if got, ok := recoverycodes.Normalize(in); ok {
			t.Errorf("Normalize(%q) = %q, ok; want refused", in, got)
		}
	}
}

func TestUseOnce(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	codes := set(t, s, aliceULID)
	st, err := s.Status(ctx, aliceULID)
	if err != nil || st.Total != 10 || st.Left != 10 || st.CreatedAt.IsZero() {
		t.Fatalf("status = %+v, %v; want 10 of 10 with a time", st, err)
	}
	// Typed loosely: lowercase, spaces for dashes.
	typed := strings.ToLower(strings.ReplaceAll(codes[3], "-", " "))
	left, err := s.Use(ctx, aliceULID, typed)
	if err != nil || left != 9 {
		t.Fatalf("use = %d, %v; want 9 left", left, err)
	}
	if _, err := s.Use(ctx, aliceULID, codes[3]); !errors.Is(err, recoverycodes.ErrInvalid) {
		t.Fatalf("second use: err = %v, want ErrInvalid", err)
	}
	if ok, err := s.Valid(ctx, aliceULID, codes[3]); err != nil || ok {
		t.Fatalf("valid after use = %v, %v; want false", ok, err)
	}
	if ok, err := s.Valid(ctx, aliceULID, codes[4]); err != nil || !ok {
		t.Fatalf("valid unused = %v, %v; want true", ok, err)
	}
	// Valid spends nothing.
	if st, _ := s.Status(ctx, aliceULID); st.Left != 9 {
		t.Fatalf("left after Valid = %d, want 9", st.Left)
	}
}

// A code is the user's own: another account's code, a malformed one and a
// user with no set are all ErrInvalid.
func TestUseRefusesOthers(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	codes := set(t, s, aliceULID)
	for _, c := range []struct{ user, code string }{
		{bobULID, codes[0]},
		{aliceULID, "not a code"},
		{aliceULID, "0000-0000-0000-0000"},
		{"01HZNOBODYAAAAAAAAAAAAAAAA", codes[0]},
	} {
		if _, err := s.Use(ctx, c.user, c.code); !errors.Is(err, recoverycodes.ErrInvalid) {
			t.Errorf("use %q as %s: err = %v, want ErrInvalid", c.code, c.user, err)
		}
	}
	if st, _ := s.Status(ctx, bobULID); st.HasSet() {
		t.Fatalf("bob has a set: %+v", st)
	}
}

// A new set replaces the old one, used codes and all.
func TestReplaceInvalidatesOldSet(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	old := set(t, s, aliceULID)
	if _, err := s.Use(ctx, aliceULID, old[0]); err != nil {
		t.Fatalf("use: %v", err)
	}
	fresh := set(t, s, aliceULID)
	for _, c := range old {
		if _, err := s.Use(ctx, aliceULID, c); !errors.Is(err, recoverycodes.ErrInvalid) {
			t.Fatalf("old code %q after replace: err = %v, want ErrInvalid", c, err)
		}
	}
	st, err := s.Status(ctx, aliceULID)
	if err != nil || st.Total != 10 || st.Left != 10 {
		t.Fatalf("status = %+v, %v; want a fresh 10", st, err)
	}
	if _, err := s.Use(ctx, aliceULID, fresh[9]); err != nil {
		t.Fatalf("new code: %v", err)
	}
}

// Two uses of one code at once: exactly one wins, every round.
func TestUseRaceOneWins(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	for round := range 5 {
		codes := set(t, s, aliceULID)
		var wins, invalid atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				_, err := s.Use(ctx, aliceULID, codes[0])
				switch {
				case err == nil:
					wins.Add(1)
				case errors.Is(err, recoverycodes.ErrInvalid):
					invalid.Add(1)
				default:
					t.Errorf("use: %v", err)
				}
			})
		}
		wg.Wait()
		if wins.Load() != 1 || invalid.Load() != 7 {
			t.Fatalf("round %d: %d wins, %d refused; want 1 and 7", round, wins.Load(), invalid.Load())
		}
	}
}

// Two new sets at once leave one set of ten, not twenty.
func TestReplaceRaceLeavesOneSet(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			codes, err := recoverycodes.Generate()
			if err == nil {
				err = s.Replace(ctx, aliceULID, codes)
			}
			if err != nil {
				t.Errorf("replace: %v", err)
			}
		})
	}
	wg.Wait()
	st, err := s.Status(ctx, aliceULID)
	if err != nil || st.Total != recoverycodes.SetSize {
		t.Fatalf("status = %+v, %v; want one set of %d", st, err, recoverycodes.SetSize)
	}
}

func TestHold(t *testing.T) {
	s := newStore(t)
	if _, ok, _ := s.Held(context.Background(), "sid"); ok {
		t.Fatal("held before Hold")
	}
	s.Hold(context.Background(), "sid", recoverycodes.Held{UserULID: aliceULID, Codes: []string{"a", "b"}, Signup: true})
	if got, ok, _ := s.Held(context.Background(), "sid"); !ok || len(got.Codes) != 2 || got.UserULID != aliceULID || !got.Signup {
		t.Fatalf("held = %+v, %v", got, ok)
	}
	// Held peeks: a reload shows the codes again. Take gets them once.
	if _, ok, _ := s.Held(context.Background(), "sid"); !ok {
		t.Fatal("held once only")
	}
	if _, ok, _ := s.Take(context.Background(), "sid"); !ok {
		t.Fatal("take found nothing")
	}
	if _, ok, _ := s.Take(context.Background(), "sid"); ok {
		t.Fatal("taken twice")
	}
	// A held set is no stored set.
	if st, _ := s.Status(context.Background(), aliceULID); st.HasSet() {
		t.Fatalf("holding stored a set: %+v", st)
	}
}

// A held set lasts HoldTTL.
func TestHoldExpires(t *testing.T) {
	s := newStore(t)
	start := time.Now()
	s.SetClock(func() time.Time { return start })
	s.Hold(context.Background(), "sid", recoverycodes.Held{UserULID: aliceULID, Codes: []string{"a"}})
	s.SetClock(func() time.Time { return start.Add(recoverycodes.HoldTTL - time.Second) })
	if _, ok, _ := s.Held(context.Background(), "sid"); !ok {
		t.Fatal("gone before HoldTTL")
	}
	s.SetClock(func() time.Time { return start.Add(recoverycodes.HoldTTL) })
	if _, ok, _ := s.Held(context.Background(), "sid"); ok {
		t.Fatal("still held at HoldTTL")
	}
}

// Replace refuses anything that is not a code, storing nothing.
func TestReplaceRefusesNonCodes(t *testing.T) {
	s := newStore(t)
	if err := s.Replace(context.Background(), aliceULID, []string{"not a code"}); err == nil {
		t.Fatal("replace stored a non-code")
	}
	if st, _ := s.Status(context.Background(), aliceULID); st.HasSet() {
		t.Fatalf("status = %+v, want no set", st)
	}
}
