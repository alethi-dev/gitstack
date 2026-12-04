package review

import "testing"

func TestOntoBranch(t *testing.T) {
	for _, tc := range []struct{ onto, want string }{
		{"", ""},
		{"main", "main"},
		{"release/1.x", "release/1.x"},
		{"refs/heads/release/1.x", "release/1.x"},
		{"0123456789abcdef0123456789abcdef01234567", ""},
	} {
		if got := ontoBranch(tc.onto); got != tc.want {
			t.Errorf("ontoBranch(%q) = %q, want %q", tc.onto, got, tc.want)
		}
	}
}
