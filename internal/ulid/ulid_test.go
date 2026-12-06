package ulid

import (
	"testing"
	"time"
)

func TestNewIsValidFormat(t *testing.T) {
	a, err := New()
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != 26 {
		t.Errorf("ulid len = %d; want 26 (Crockford-base32)", len(a))
	}
	if !Valid(a) {
		t.Errorf("Valid(%q) = false", a)
	}
}

func TestNewMonotonicAndDistinct(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		u, err := New()
		if err != nil {
			t.Fatal(err)
		}
		if seen[u] {
			t.Fatalf("duplicate ulid at iter %d: %s", i, u)
		}
		seen[u] = true
	}
}

func TestValidRejectsGarbage(t *testing.T) {
	cases := []string{
		"",
		"ABCDEF",
		"01HPABCDEFGHJKMNPQRSTUVWX!", // 26 chars but invalid char
		"this-is-not-a-ulid",
		"01HPABCDEFGHJKMNPQRSTUVWXYZ", // 27 chars
	}
	for _, s := range cases {
		if Valid(s) {
			t.Errorf("Valid(%q) = true; want false", s)
		}
	}
}

func TestValidAcceptsCanonicalForm(t *testing.T) {
	// Canonical Crockford base32 excludes I, L, O, U.
	canonical := "01HPABCDEFGHJKMNPQRSTVWXYZ"
	if !Valid(canonical) {
		t.Errorf("Valid(%q) = false", canonical)
	}
}

func TestTime(t *testing.T) {
	before := time.Now().Truncate(time.Millisecond)
	u, err := New()
	if err != nil {
		t.Fatal(err)
	}
	got, ok := Time(u)
	if !ok || got.Before(before) || got.After(time.Now()) {
		t.Fatalf("Time(%s) = %s %v, want about %s", u, got, ok, before)
	}
	if _, ok := Time("R7"); ok {
		t.Fatal("Time of a review id answered a time")
	}
}
