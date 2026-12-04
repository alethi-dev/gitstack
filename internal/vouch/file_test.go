package vouch

import (
	"strings"
	"testing"
)

// The cases of Vouch's tests/file.nu ("from td", "to td", parse-handle),
// one row each, under the Nushell test's name. init-file is not ported:
// GitStack never creates a file with Vouch's header.

func TestParseLine(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  []Line
	}{
		{"from-td parses vouch entry", "mitchellh",
			[]Line{{Kind: Vouched, Username: "mitchellh"}}},
		{"from-td parses platform vouch entry", "github:mitchellh",
			[]Line{{Kind: Vouched, Platform: "github", HasPlatform: true, Username: "mitchellh"}}},
		{"from-td parses denounce entry", "-badguy",
			[]Line{{Kind: Denounced, Username: "badguy"}}},
		{"from-td parses denounce with platform", "-github:badguy",
			[]Line{{Kind: Denounced, Platform: "github", HasPlatform: true, Username: "badguy"}}},
		{"from-td parses denounce with details", "-github:slopmaster AI slop",
			[]Line{{Kind: Denounced, Platform: "github", HasPlatform: true, Username: "slopmaster", Details: "AI slop"}}},
		{"from-td parses comment", "# This is a comment",
			[]Line{{Kind: Comment, Details: "# This is a comment"}}},
		{"from-td parses blank line", "mitchellh\n\nalice",
			[]Line{{Kind: Vouched, Username: "mitchellh"}, {Kind: Blank}, {Kind: Vouched, Username: "alice"}}},
		{"from-td parses full file", "# Comment\nmitchellh\ngithub:alice\n-github:badguy\n-github:spammer Reason here",
			[]Line{
				{Kind: Comment, Details: "# Comment"},
				{Kind: Vouched, Username: "mitchellh"},
				{Kind: Vouched, Platform: "github", HasPlatform: true, Username: "alice"},
				{Kind: Denounced, Platform: "github", HasPlatform: true, Username: "badguy"},
				{Kind: Denounced, Platform: "github", HasPlatform: true, Username: "spammer", Details: "Reason here"},
			}},
		// Beyond Vouch's tests: what its parse-line does with lines it
		// never writes itself.
		{"comment keeps its indentation", "  # indented",
			[]Line{{Kind: Comment, Details: "  # indented"}}},
		{"entry is trimmed and lowercased", "  GitHub:MitchellH  ",
			[]Line{{Kind: Vouched, Platform: "github", HasPlatform: true, Username: "mitchellh"}}},
		{"details keep spaces after the first", "alice  two  spaces",
			[]Line{{Kind: Vouched, Username: "alice", Details: " two  spaces"}}},
		{"empty platform is not a missing one", ":alice",
			[]Line{{Kind: Vouched, Platform: "", HasPlatform: true, Username: "alice"}}},
		{"lone minus is an entry with no username", "-",
			[]Line{{Kind: Denounced}}},
		{"whitespace-only line is blank", " \t ",
			[]Line{{Kind: Blank}}},
		{"crlf line endings", "alice\r\n-bob\r\n",
			[]Line{{Kind: Vouched, Username: "alice"}, {Kind: Denounced, Username: "bob"}}},
		{"empty input has no lines", "", nil},
		{"one newline is one blank line", "\n", []Line{{Kind: Blank}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Parse([]byte(tc.input))
			if len(got) != len(tc.want) {
				t.Fatalf("Parse(%q) = %#v, want %#v", tc.input, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("line %d = %#v, want %#v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestFormatLine(t *testing.T) {
	cases := []struct {
		name string
		line Line
		want string
	}{
		{"to-td formats vouch entry", Line{Kind: Vouched, Username: "mitchellh"}, "mitchellh"},
		{"to-td formats platform vouch entry", Line{Kind: Vouched, Platform: "github", HasPlatform: true, Username: "mitchellh"}, "github:mitchellh"},
		{"to-td formats denounce entry", Line{Kind: Denounced, Username: "badguy"}, "-badguy"},
		{"to-td formats denounce with details", Line{Kind: Denounced, Platform: "github", HasPlatform: true, Username: "badguy", Details: "AI slop"}, "-github:badguy AI slop"},
		{"to-td formats comment", Line{Kind: Comment, Details: "# A comment"}, "# A comment"},
		{"empty platform keeps its colon", Line{Kind: Vouched, HasPlatform: true, Username: "alice"}, ":alice"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := strings.TrimSpace(string(Format([]Line{tc.line}))); got != tc.want {
				t.Errorf("Format = %q, want %q", got, tc.want)
			}
		})
	}
	t.Run("to-td formats blank", func(t *testing.T) {
		if got := string(Format([]Line{{Kind: Blank}})); got != "\n" {
			t.Errorf("Format(blank) = %q, want %q", got, "\n")
		}
	})
}

func TestRoundtrip(t *testing.T) {
	// from-td to-td roundtrip
	input := "# Comment\nmitchellh\ngithub:alice\n-github:badguy\n-github:spammer Reason here"
	if got := strings.TrimSpace(string(Format(Parse([]byte(input))))); got != input {
		t.Errorf("roundtrip = %q, want %q", got, input)
	}
}

func TestParseHandle(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  Handle
	}{
		{"parse-handle simple username", "mitchellh", Handle{Username: "mitchellh"}},
		{"parse-handle with platform", "github:mitchellh", Handle{Platform: "github", HasPlatform: true, Username: "mitchellh"}},
		{"parse-handle normalizes case", "GitHub:MitchellH", Handle{Platform: "github", HasPlatform: true, Username: "mitchellh"}},
		{"splits on the first colon only", "git.acme.com:a:b", Handle{Platform: "git.acme.com", HasPlatform: true, Username: "a:b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParseHandle(tc.input); got != tc.want {
				t.Errorf("ParseHandle(%q) = %#v, want %#v", tc.input, got, tc.want)
			}
		})
	}
}
