package components

import "testing"

// TestNameParts verifies a long name splits so its last characters
// stay in view when the head truncates, counting runes, not bytes.
func TestNameParts(t *testing.T) {
	cases := []struct{ name, head, tail string }{
		{"main.go", "main.go", ""},
		{"exactly_twenty_four_.txt", "exactly_twenty_four_.txt", ""},
		{"some_extremely_long_file_name_handler_test.go", "some_extremely_long_file_name_han", "dler_test.go"},
		{"überlanger_dateiname_für_tests.go", "überlanger_dateiname_", "für_tests.go"},
	}
	for _, c := range cases {
		head, tail := NameParts(c.name)
		if head != c.head || tail != c.tail {
			t.Errorf("NameParts(%q) = %q, %q; want %q, %q", c.name, head, tail, c.head, c.tail)
		}
		if head+tail != c.name {
			t.Errorf("NameParts(%q) lost characters: %q + %q", c.name, head, tail)
		}
	}
}
