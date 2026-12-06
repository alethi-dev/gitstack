package clihandshake

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
)

// userCodeRE is the shape gs prints: two groups of four from the code
// alphabet, joined by a hyphen.
var userCodeRE = regexp.MustCompile(`^[` + userCodeAlphabet + `]{4}-[` + userCodeAlphabet + `]{4}$`)

// Begin hands back a user code for gs to print, and every login gets its
// own.
func TestBeginMintsAUserCode(t *testing.T) {
	s, _, _ := newTestStore(t)
	seen := map[string]bool{}
	for i := 0; i < 20; i++ {
		_, code, err := s.Begin(context.Background(), sha256Hex("v"), "joel-mbp", floodIP(i), BeginOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !userCodeRE.MatchString(code) {
			t.Fatalf("user code %q; want XXXX-XXXX from %q", code, userCodeAlphabet)
		}
		if seen[code] {
			t.Fatalf("user code %q minted twice", code)
		}
		seen[code] = true
	}
}

// The code the person types is checked loosely for case, spaces and the
// hyphen, and strictly for everything else.
func TestCheckCodeAcceptsTheRightCode(t *testing.T) {
	s, _, _ := newTestStore(t)
	id, code, _ := s.Begin(context.Background(), sha256Hex("v"), "joel-mbp", testIP, BeginOptions{})
	for _, typed := range []string{code, strings.ToLower(code), strings.ReplaceAll(code, "-", ""), " " + strings.ReplaceAll(code, "-", " ") + " "} {
		if err := s.CheckCode(context.Background(), id, typed); err != nil {
			t.Errorf("CheckCode(%q) = %v; want nil for code %q", typed, err, code)
		}
	}
	if p, _ := s.peek(id); p.Status != StatusPending || p.WrongCodes != 0 {
		t.Errorf("after right codes: status %v, wrong codes %d; want pending, 0", p.Status, p.WrongCodes)
	}
}

// A wrong code is refused, and each one counts against the login.
func TestCheckCodeRefusesAWrongCode(t *testing.T) {
	s, _, _ := newTestStore(t)
	id, code, _ := s.Begin(context.Background(), sha256Hex("v"), "joel-mbp", testIP, BeginOptions{})
	for _, wrong := range []string{otherCode(code), "", "BCDF", code + "B"} {
		if err := s.CheckCode(context.Background(), id, wrong); !errors.Is(err, ErrWrongCode) {
			t.Errorf("CheckCode(%q) = %v; want ErrWrongCode", wrong, err)
		}
	}
	if p, _ := s.peek(id); p.WrongCodes != 4 || p.Status != StatusPending {
		t.Errorf("wrong codes %d, status %v; want 4, pending", p.WrongCodes, p.Status)
	}
}

// After MaxWrongCodes wrong codes the login locks: even the right code is
// refused, nothing can approve it, and gs's next claim learns it.
func TestCheckCodeLocksAfterTooManyWrongCodes(t *testing.T) {
	s, _, _ := newTestStore(t)
	verifier := "verifier-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	id, code, _ := s.Begin(context.Background(), sha256Hex(verifier), "joel-mbp", testIP, BeginOptions{})
	for i := 1; i < MaxWrongCodes; i++ {
		if err := s.CheckCode(context.Background(), id, otherCode(code)); !errors.Is(err, ErrWrongCode) {
			t.Fatalf("wrong code %d: %v; want ErrWrongCode", i, err)
		}
	}
	if err := s.CheckCode(context.Background(), id, otherCode(code)); !errors.Is(err, ErrLocked) {
		t.Fatalf("wrong code %d: %v; want ErrLocked", MaxWrongCodes, err)
	}
	if err := s.CheckCode(context.Background(), id, code); !errors.Is(err, ErrNotPending) {
		t.Errorf("right code after the lock: %v; want ErrNotPending", err)
	}
	if err := s.MarkReady(context.Background(), id, "u", "d", "tok"); !errors.Is(err, ErrNotPending) {
		t.Errorf("MarkReady after the lock: %v; want ErrNotPending", err)
	}
	if _, _, err := s.Claim(context.Background(), id, verifier); !errors.Is(err, ErrLocked) {
		t.Errorf("Claim after the lock: %v; want ErrLocked", err)
	}
	if _, _, err := s.Claim(context.Background(), id, verifier); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Claim after the lock: %v; want ErrNotFound", err)
	}
}

// A code dies with its login: an expired, approved or denied login takes
// no code.
func TestCheckCodeRefusesAnExpiredOrDecidedLogin(t *testing.T) {
	s, clk, _ := newTestStore(t)
	ctx := context.Background()

	expired, code, _ := s.Begin(ctx, sha256Hex("v"), "joel-mbp", testIP, BeginOptions{})
	clk.t = clk.t.Add(TTL)
	if err := s.CheckCode(ctx, expired, code); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired: %v; want ErrNotFound", err)
	}

	approved, code, _ := s.Begin(ctx, sha256Hex("v"), "joel-mbp", testIP, BeginOptions{})
	if err := s.CheckCode(ctx, approved, code); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkReady(ctx, approved, "u", "d", "tok"); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckCode(ctx, approved, code); !errors.Is(err, ErrNotPending) {
		t.Errorf("approved: %v; want ErrNotPending", err)
	}

	denied, code, _ := s.Begin(ctx, sha256Hex("v"), "joel-mbp", testIP, BeginOptions{})
	if err := s.Cancel(ctx, denied); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckCode(ctx, denied, code); !errors.Is(err, ErrNotPending) {
		t.Errorf("denied: %v; want ErrNotPending", err)
	}
}

// A row with no code (begun before codes existed) can never be approved:
// no typed text, the empty string included, matches it.
func TestCheckCodeRefusesARowWithoutACode(t *testing.T) {
	s, _, _ := newTestStore(t)
	ctx := context.Background()
	id, _, _ := s.Begin(ctx, sha256Hex("v"), "joel-mbp", testIP, BeginOptions{})
	p, _ := s.peek(id)
	p.UserCode = ""
	if err := s.items.Put(ctx, id, p, p.ExpiresAt); err != nil {
		t.Fatal(err)
	}
	for _, typed := range []string{"", "-", " "} {
		if err := s.CheckCode(ctx, id, typed); !errors.Is(err, ErrWrongCode) {
			t.Errorf("CheckCode(%q) on a codeless row = %v; want ErrWrongCode", typed, err)
		}
	}
}

// The confirm page never gets the code to show: Lookup clears it, as it
// clears the token.
func TestLookupHidesTheUserCode(t *testing.T) {
	s, _, _ := newTestStore(t)
	id, _, _ := s.Begin(context.Background(), sha256Hex("v"), "joel-mbp", testIP, BeginOptions{})
	got, ok, _ := s.Lookup(context.Background(), id)
	if !ok || got.UserCode != "" {
		t.Errorf("Lookup = (%+v, %t); want the row without its user code", got, ok)
	}
}

// otherCode is a well-formed code that differs from code.
func otherCode(code string) string {
	first := userCodeAlphabet[0]
	if code[0] == first {
		first = userCodeAlphabet[1]
	}
	return string(first) + code[1:]
}
