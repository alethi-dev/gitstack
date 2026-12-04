package config

import (
	"strings"
	"testing"
)

func TestParseByteSize(t *testing.T) {
	cases := []struct {
		in   string
		want int64
	}{
		{"", 0},
		{"  ", 0},
		{"0", 0},
		{"1073741824", 1 << 30},
		{"1024b", 1024},
		{"64K", 64 << 10},
		{"64 KB", 64 << 10},
		{"512M", 512 << 20},
		{"512MiB", 512 << 20},
		{"512mib", 512 << 20},
		{"2G", 2 << 30},
		{"2GB", 2 << 30},
		{"2GiB", 2 << 30},
		{"1T", 1 << 40},
	}
	for _, c := range cases {
		got, err := parseByteSize("GITSTACK_TEST", c.in)
		if err != nil {
			t.Errorf("parseByteSize(%q): unexpected error %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("parseByteSize(%q) = %d; want %d", c.in, got, c.want)
		}
	}
}

func TestParseByteSizeRejectsGarbage(t *testing.T) {
	for _, in := range []string{"lots", "-1", "-5G", "1.5G", "12X", "G", "9999999999999G"} {
		if _, err := parseByteSize("GITSTACK_TEST", in); err == nil {
			t.Errorf("parseByteSize(%q): want error, got nil", in)
		} else if !strings.Contains(err.Error(), "GITSTACK_TEST") {
			t.Errorf("parseByteSize(%q) error %q does not name the variable", in, err)
		}
	}
}
