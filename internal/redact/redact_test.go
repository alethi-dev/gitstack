package redact

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestURLCreds(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "github app token in fetch error",
			in:   `git fetch https://x-access-token:ghs_5zvM4IfalaCJyJvIm@github.com/acme/site.git +refs: exit status 128`,
			want: `git fetch https://x-access-token:***@github.com/acme/site.git +refs: exit status 128`,
		},
		{
			name: "basic user:pass",
			in:   "clone https://alice:s3cret@example.com/repo.git",
			want: "clone https://alice:***@example.com/repo.git",
		},
		{
			name: "no credentials passes through",
			in:   "git push https://github.com/acme/site.git main",
			want: "git push https://github.com/acme/site.git main",
		},
		{
			name: "empty string",
			in:   "",
			want: "",
		},
		{
			name: "two tokenized urls both redacted",
			in:   "a https://x-access-token:AAA@github.com b https://x-access-token:BBB@gitlab.com",
			want: "a https://x-access-token:***@github.com b https://x-access-token:***@gitlab.com",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := URLCreds(tc.in); got != tc.want {
				t.Errorf("URLCreds(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestOneLine(t *testing.T) {
	// Control chars (incl. \r, which would overwrite the terminal line)
	// flatten to single spaces.
	got := OneLine("error: failed\r\nremote:\trejected \x1b[K here", 200)
	want := "error: failed remote: rejected [K here"
	if got != want {
		t.Errorf("OneLine flatten = %q; want %q", got, want)
	}
	// Truncation counts runes and never splits a multibyte rune.
	in := strings.Repeat("é", 10)
	got = OneLine(in, 7)
	if got != strings.Repeat("é", 7)+"…" {
		t.Errorf("OneLine truncate = %q; want 7 é runes + ellipsis", got)
	}
	if !utf8.ValidString(got) {
		t.Errorf("OneLine produced invalid UTF-8: %q", got)
	}
	// Under the limit: unchanged.
	if got := OneLine("short", 200); got != "short" {
		t.Errorf("OneLine(short) = %q", got)
	}
}
