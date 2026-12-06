package policyscript

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestText(t *testing.T) {
	long := strings.Repeat("é", MaxTextRunes+5)
	for _, tt := range []struct{ name, in, want string }{
		{"plain", "Key material committed", "Key material committed"},
		{"ESC sequences", "\x1b[2J\x1b]0;pwned\x07done", "\uFFFD[2J\uFFFD]0;pwned\uFFFDdone"},
		{"C1 CSI and DEL", "a\u009b31mb\x7f", "a\uFFFD31mb\uFFFD"},
		{"line breaks and tabs", "one\ntwo\r\tthree", "one two  three"},
		{"bidi override", "admin\u202egnp.exe", "admin\uFFFDgnp.exe"},
		{"bidi isolate", "a\u2066b\u2069", "a\uFFFDb\uFFFD"},
		{"invalid UTF-8", "a\xffb", "a\uFFFDb"},
		{"right-to-left text stays", "שלום", "שלום"},
		{"over the cap", long, strings.Repeat("é", MaxTextRunes-1) + "…"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := Text(tt.in); got != tt.want {
				t.Fatalf("Text(%q) = %q; want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestLinesBytes: a finding's detail keeps its line breaks and tabs and
// loses every other control, its byte cap intact; TextBytes, for one-line
// text, still flattens them.
func TestLinesBytes(t *testing.T) {
	for _, tt := range []struct {
		name, in, want string
		max            int
	}{
		{"plain lines", "line one\nline two\n\tindented", "line one\nline two\n\tindented", 100},
		{"CRLF and lone CR", "a\r\nb\rc", "a\nb\nc", 100},
		{"ESC and bidi", "x\x1b[2J\n\u202egnp.exe\u2066", "x\uFFFD[2J\n\uFFFDgnp.exe\uFFFD", 100},
		{"other C0 and C1", "a\x00b\u009bc\x7f", "a\uFFFDb\uFFFDc\uFFFD", 100},
		{"invalid UTF-8", "a\xff\nb", "a\uFFFD\nb", 100},
		{"over the cap", "ab\ncdéf", "ab\nc…", 7},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := LinesBytes(tt.in, tt.max)
			if got != tt.want || len(got) > tt.max {
				t.Fatalf("LinesBytes(%q, %d) = %q; want %q", tt.in, tt.max, got, tt.want)
			}
		})
	}
	if got := TextBytes("a\r\nb\tc", 100); got != "a  b c" {
		t.Fatalf("TextBytes kept a line break: %q", got)
	}
}

// A review's own policy.star is written by whoever pushes it, so what its
// result says is tidied before anything judges or shows it.
func TestRunTidiesResult(t *testing.T) {
	src := []byte(`def review(r):
    return [
        block("\x1b[2J" + "x" * 1000),
        warn("line\nbreak"),
        lgtms(1, by = group("dev\x1b[0m", name = "\u202eevil"), reason = "\x1b]8;;https://x.test\x07why"),
    ]
`)
	res, err := Run(context.Background(), src, Input{ID: "R1"})
	if err != nil {
		t.Fatal(err)
	}
	reqs := res.Requirements
	if m := reqs[0].Message; !strings.HasPrefix(m, "\uFFFD[2Jxxx") || utf8.RuneCountInString(m) != MaxTextRunes || !strings.HasSuffix(m, "…") {
		t.Errorf("block message = %q", m)
	}
	if m := reqs[1].Message; m != "line break" {
		t.Errorf("warn message = %q", m)
	}
	g := reqs[2].By[0]
	if g.Handles[0] != "dev\uFFFD[0m" || g.Name != "\uFFFDevil" || reqs[2].Reason != "\uFFFD]8;;https://x.test\uFFFDwhy" {
		t.Errorf("lgtms = %+v reason %q", g, reqs[2].Reason)
	}
}

// A check's builder and labels reach the builder's request and every
// surface that lists the check, so they are tidied as messages are.
func TestRunTidiesCheckWords(t *testing.T) {
	src := []byte(`def review(r):
    return [check("triage", by = "bot\x1b[0m", per = "review", labels = ["docs\x1b]0;x\x07", "a\u202eb"])]
`)
	res, err := Run(context.Background(), src, Input{ID: "R1"})
	if err != nil {
		t.Fatal(err)
	}
	c := res.Requirements[0]
	if c.Builder != "bot\uFFFD[0m" || len(c.Labels) != 2 || c.Labels[0] != "docs\uFFFD]0;x\uFFFD" || c.Labels[1] != "a\uFFFDb" {
		t.Errorf("check = %+v", c)
	}
}

func TestRunTidiesErrors(t *testing.T) {
	for _, tt := range []struct{ name, src, want string }{
		{"fail()", "def review(r):\n    fail(\"\\x1b]0;pwned\\x07\" + \"y\" * 1000)\n", "\uFFFD]0;pwned\uFFFDyyy"},
		{"top level", "fail(\"\\x1b[2Jtop\")\ndef review(r):\n    return []\n", "\uFFFD[2Jtop"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Run(context.Background(), []byte(tt.src), Input{ID: "R1"})
			var e *Error
			if !errors.As(err, &e) {
				t.Fatalf("err = %v; want an *Error", err)
			}
			if !strings.Contains(e.Msg, tt.want) || strings.ContainsRune(e.Msg, 0x1b) || utf8.RuneCountInString(e.Msg) > MaxTextRunes {
				t.Fatalf("Msg = %q; want it to hold %q, with no ESC, at most %d runes", e.Msg, tt.want, MaxTextRunes)
			}
			if tt.name == "top level" {
				if err := Check(context.Background(), []byte(tt.src)); err == nil || strings.ContainsRune(err.Error(), 0x1b) {
					t.Fatalf("Check = %q; want the tidied error", err)
				}
			}
		})
	}
}

func TestRunCapsRequirements(t *testing.T) {
	src := []byte("def review(r):\n    return [any_of(*[lgtms(1) for _ in range(600)]), any_of(*[lgtms(1) for _ in range(600)])]\n")
	_, err := Run(context.Background(), src, Input{ID: "R1"})
	if err == nil || !strings.Contains(err.Error(), "review(r) returned 1202 requirements, over the limit of 1000") {
		t.Fatalf("err = %v", err)
	}
	ok := []byte("def review(r):\n    return [warn(\"w\") for _ in range(1000)]\n")
	if _, err := Run(context.Background(), ok, Input{ID: "R1"}); err != nil {
		t.Fatalf("1000 requirements: %v", err)
	}
}

func TestBlockPathAndDetail(t *testing.T) {
	src := []byte(`def review(r):
    return [
        block("Migration edited", path = "db/migrations/0001_init.sql", detail = "Migrations are append-only.\nAdd a new one."),
        warn("TODO added", path = "cmd/x.go"),
    ]
`)
	res, err := Run(context.Background(), src, Input{ID: "R1"})
	if err != nil {
		t.Fatal(err)
	}
	b, w := res.Requirements[0], res.Requirements[1]
	if b.Message != "Migration edited" || b.Path != "db/migrations/0001_init.sql" || b.Detail != "Migrations are append-only. Add a new one." {
		t.Errorf("block = %+v", b)
	}
	if got := b.String(); got != `block("Migration edited", path = "db/migrations/0001_init.sql", detail = "Migrations are append-only. Add a new one.")` {
		t.Errorf("String = %s", got)
	}
	if w.Path != "cmd/x.go" || w.Detail != "" {
		t.Errorf("warn = %+v", w)
	}
}

// A failure names its line, and carries the line's text for a surface to
// show under the message.
func TestErrorCarriesItsLine(t *testing.T) {
	src := []byte("def review(r):\n    ticket = r.commits[0].trailers[\"Ticket\"]\n    return []\n")
	in := Input{ID: "R1", Change: Change{Commits: []Commit{{Subject: "x", Trailers: map[string][]string{}}}}}
	_, err := Run(context.Background(), src, in)
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("err = %v", err)
	}
	line, col, ok := e.Place()
	if !ok || line != 2 || col < 1 || e.Line != `    ticket = r.commits[0].trailers["Ticket"]` {
		t.Fatalf("Place = %d:%d %v, Line = %q", line, col, ok, e.Line)
	}
	if err := Check(context.Background(), []byte("def review(r):\n    return [\n")); err == nil {
		t.Fatal("Check = nil")
	} else if !errors.As(err, &e) || e.Pos == "" {
		t.Fatalf("Check = %v", err)
	}
}

// rawCompileEvaluator answers every script with a compile error no one has
// tidied, as a child process's Compile does.
type rawCompileEvaluator struct{}

func (rawCompileEvaluator) Evaluate(context.Context, []byte, []Input) (Evaluation, error) {
	return Evaluation{Compile: &Error{Pos: "1:1", Msg: "\x1b[2J" + strings.Repeat("y", 1000)}}, nil
}

// A compile error a run cached is the one Check serves later, so it is
// cached tidied.
func TestCheckServesTheTidiedCachedError(t *testing.T) {
	useEvaluator(t, rawCompileEvaluator{})
	src := []byte("fail(\"x\")\n")
	if _, err := Run(context.Background(), src, Input{ID: "R1"}); err == nil {
		t.Fatal("Run = nil")
	}
	err := Check(context.Background(), src)
	var e *Error
	if !errors.As(err, &e) || strings.ContainsRune(e.Msg, 0x1b) || utf8.RuneCountInString(e.Msg) > MaxTextRunes || e.Line != `fail("x")` {
		t.Fatalf("Check = %q (Line %q); want it tidied, with its line", err, e.Line)
	}
}
