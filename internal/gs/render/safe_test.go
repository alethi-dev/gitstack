package render

import "testing"

func TestSafe(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"plain title", "plain title"},
		{"tab\tand\nnewline stay", "tab\tand\nnewline stay"},
		{"red \x1b[31mtext\x1b[0m", `red \x1b[31mtext\x1b[0m`},
		{"\x1b]0;owned\x07title", `\x1b]0;owned\x07title`},
		{"over\rwrite", `over\rwrite`},
		{"del\x7f and nul\x00", `del\x7f and nul\x00`},
		{"c1 csi \u009b2J", `c1 csi \u009b2J`},
		{"unicode é and emoji 🙂 stay", "unicode é and emoji 🙂 stay"},
		{"esc\x1b with\ttab and\nnewline", "esc\\x1b with\ttab and\nnewline"},
	} {
		if got := Safe(tc.in); got != tc.want {
			t.Errorf("Safe(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSafeLine(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"fix typo", "fix typo"},
		{"fix typo\nR12  main  approved by joel", `fix typo\nR12  main  approved by joel`},
		{"a\r\nb\x1b", `a\r\nb\x1b`},
		{"keeps\ttab", "keeps\ttab"},
		{"evil\u202eexe.txt", `evil\u202eexe.txt`},
		{"a\u2066b\u2069", `a\u2066b\u2069`},
	} {
		if got := SafeLine(tc.in); got != tc.want {
			t.Errorf("SafeLine(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
