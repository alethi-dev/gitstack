package gitcmd

import (
	"reflect"
	"testing"
)

func TestSplitZ(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"a.go\x00", []string{"a.go"}},
		{"café.txt\x00my notes.txt\x00", []string{"café.txt", "my notes.txt"}},
		{"no-trailing-nul", []string{"no-trailing-nul"}},
	} {
		if got := SplitZ([]byte(tc.in)); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("SplitZ(%q) = %q; want %q", tc.in, got, tc.want)
		}
	}
}

// Paths come back as they are: non-ASCII, a space, a tab, a quote and a
// backslash, and a rename or copy carries its old path.
func TestParseNameStatusZ(t *testing.T) {
	in := "M\x00a.go\x00" +
		"A\x00café.txt\x00" +
		"D\x00my notes.txt\x00" +
		"R100\x00draft.txt\x00naïve.txt\x00" +
		"C75\x00src.go\x00copy.go\x00" +
		"M\x00tab\there \"q\" back\\slash\x00"
	got, err := ParseNameStatusZ([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	want := []NameStatus{
		{Status: "M", Path: "a.go"},
		{Status: "A", Path: "café.txt"},
		{Status: "D", Path: "my notes.txt"},
		{Status: "R100", Path: "naïve.txt", OldPath: "draft.txt"},
		{Status: "C75", Path: "copy.go", OldPath: "src.go"},
		{Status: "M", Path: "tab\there \"q\" back\\slash"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v\nwant %#v", got, want)
	}
	if rows, err := ParseNameStatusZ(nil); err != nil || rows != nil {
		t.Fatalf("empty: %v, %v", rows, err)
	}
}

func TestParseNameStatusZMalformed(t *testing.T) {
	for _, in := range []string{
		"M\x00",                // no path
		"R100\x00old.txt\x00",  // a rename missing its new path
		"\x00a.go\x00",         // no status
		"M\x00a.go\x00R90\x00", // a trailing status with nothing after
	} {
		if _, err := ParseNameStatusZ([]byte(in)); err == nil {
			t.Errorf("ParseNameStatusZ(%q) took malformed output", in)
		}
	}
}

func TestParseNumstatZ(t *testing.T) {
	in := "3\t1\tfoo/bar.go\x00" +
		"-\t-\timage.png\x00" +
		"1\t0\tcafé.txt\x00" +
		"2\t2\tmy notes.txt\x00" +
		"0\t0\t\x00draft.txt\x00naïve.txt\x00" +
		"4\t0\ttab\there.txt\x00"
	got, err := ParseNumstatZ([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	want := []Numstat{
		{Added: 3, Removed: 1, Path: "foo/bar.go"},
		{Binary: true, Path: "image.png"},
		{Added: 1, Path: "café.txt"},
		{Added: 2, Removed: 2, Path: "my notes.txt"},
		{Path: "naïve.txt", OldPath: "draft.txt"},
		{Added: 4, Path: "tab\there.txt"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v\nwant %#v", got, want)
	}
}

func TestParseNumstatZMalformed(t *testing.T) {
	for _, in := range []string{
		"3\tfoo.go\x00",           // one count
		"x\t1\tfoo.go\x00",        // not a count
		"0\t0\t\x00draft.txt\x00", // a rename missing its new path
	} {
		if _, err := ParseNumstatZ([]byte(in)); err == nil {
			t.Errorf("ParseNumstatZ(%q) took malformed output", in)
		}
	}
}
