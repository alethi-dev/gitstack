package signup

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCheckHandle(t *testing.T) {
	held := map[string]bool{"alice": true, "acme": true}
	lookup := func(_ context.Context, h string) (bool, error) { return held[h], nil }
	for _, tc := range []struct {
		in   string
		want HandleState
	}{
		{"newbie", HandleFree},
		{"new-bie2", HandleFree},
		{"alice", HandleTaken},
		{"acme", HandleTaken},
		// The site's own segments, including the signup page itself.
		{"admin", HandleReserved},
		{"changelog", HandleReserved},
		{"signup", HandleReserved},
		{"_internal", HandleReserved},
		// Routes that skip the auth or CSRF middleware, and the demo
		// seed's account.
		{"auth", HandleReserved},
		{"hooks", HandleReserved},
		{"setup", HandleReserved},
		{"og", HandleReserved},
		{"demo", HandleReserved},
		{"", HandleInvalid},
		{"-lead", HandleInvalid},
		{"double--hyphen", HandleInvalid},
		{"under_score", HandleInvalid},
		{"Upper", HandleInvalid}, // callers normalize first
		{strings.Repeat("a", 40), HandleInvalid},
	} {
		got, err := CheckHandle(context.Background(), tc.in, lookup)
		if err != nil || got != tc.want {
			t.Errorf("CheckHandle(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
	// A failed lookup is an error, never "free".
	boom := func(context.Context, string) (bool, error) { return false, errors.New("db down") }
	if st, err := CheckHandle(context.Background(), "newbie", boom); err == nil {
		t.Errorf("CheckHandle with a failing lookup = %q, nil; want an error", st)
	}
	// Syntax and reserved names never reach the lookup.
	if st, err := CheckHandle(context.Background(), "admin", boom); err != nil || st != HandleReserved {
		t.Errorf("CheckHandle(admin) with a failing lookup = %q, %v; want reserved", st, err)
	}
}

func TestNormalizeHandle(t *testing.T) {
	if got := NormalizeHandle("  Octo-Cat "); got != "octo-cat" {
		t.Errorf("NormalizeHandle = %q; want octo-cat", got)
	}
}

func TestSuggestHandle(t *testing.T) {
	for in, want := range map[string]string{
		"Octo-Cat":                "octo-cat",
		"joel":                    "joel",
		"a--b":                    "a-b",
		"-x-":                     "x",
		"some.name_here":          "some-name-here",
		"---":                     "",
		"":                        "",
		strings.Repeat("ab-", 20): strings.TrimRight(strings.Repeat("ab-", 13), "-"),
		"日本":                      "",
	} {
		if got := SuggestHandle(in); got != want {
			t.Errorf("SuggestHandle(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestSuggestHandleFromEmail(t *testing.T) {
	for in, want := range map[string]string{
		"jane.doe@gmail.com":      "jane-doe",
		"Jane+gitstack@x.example": "jane",
		"no-at-sign":              "",
		"@x.example":              "",
		"":                        "",
	} {
		if got := SuggestHandleFromEmail(in); got != want {
			t.Errorf("SuggestHandleFromEmail(%q) = %q; want %q", in, got, want)
		}
	}
}
