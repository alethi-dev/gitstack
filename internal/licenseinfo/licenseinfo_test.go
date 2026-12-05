package licenseinfo

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestIsCandidate(t *testing.T) {
	for name, want := range map[string]bool{
		"LICENSE":         true,
		"license":         true,
		"LICENSE.md":      true,
		"LICENSE.txt":     true,
		"LICENSE-MIT":     true,
		"LICENSE-APACHE":  true,
		"license_bsd":     true,
		"LICENCE":         true,
		"COPYING":         true,
		"COPYING.LESSER":  true,
		"UNLICENSE":       true,
		"Unlicense.txt":   true,
		"LICENSING.md":    false,
		"LICENSES":        false,
		"README.md":       false,
		"MY-LICENSE":      false,
		"COPYINGS":        false,
		"license-checker": true,
	} {
		if got := IsCandidate(name); got != want {
			t.Errorf("IsCandidate(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestSort(t *testing.T) {
	names := []string{"LICENSE-MIT", "COPYING.LESSER", "LICENSE-APACHE", "COPYING"}
	Sort(names)
	want := []string{"COPYING", "COPYING.LESSER", "LICENSE-APACHE", "LICENSE-MIT"}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("Sort = %v, want %v", names, want)
	}
	names = []string{"LICENSE-APACHE", "LICENSE"}
	Sort(names)
	if names[0] != "LICENSE" {
		t.Errorf("Sort = %v, want LICENSE first", names)
	}
}

func TestIdentify(t *testing.T) {
	mit := readFile(t, "testdata/MIT")
	// The MIT text with most of its words swapped for a custom grant.
	mangled := strings.Replace(string(mit), "Permission is hereby granted", "Robin grants you a personal right only", 1) +
		strings.Repeat("You may not sell, rent, host or bundle this software, and you must ask before sharing a changed copy.\n", 12)
	for _, tc := range []struct {
		name string
		text []byte
		want string
	}{
		{"MIT", mit, "MIT"},
		{"Apache-2.0", readFile(t, "../../LICENSE-APACHE"), "Apache-2.0"},
		{"AGPL-3.0", readFile(t, "../../LICENSE"), "AGPL-3.0"},
		{"custom", readFile(t, "testdata/custom"), ""},
		{"mangled MIT", []byte(mangled), ""},
		{"empty", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := Identify(tc.text)
			if m.ID != tc.want || m.Recognized() != (tc.want != "") {
				t.Errorf("Identify = %+v, want %q", m, tc.want)
			}
		})
	}
}

func TestLookup(t *testing.T) {
	for _, id := range []string{"MIT", "Apache-2.0", "BSD-2-Clause", "BSD-3-Clause", "ISC", "MPL-2.0",
		"GPL-2.0", "GPL-3.0", "LGPL-2.1", "LGPL-3.0", "AGPL-3.0", "Unlicense", "CC0-1.0", "BSL-1.0", "EPL-2.0",
		"GPL-3.0-only", "GPL-3.0-or-later", "AGPL-3.0-only", "LGPL-2.1-or-later"} {
		r, ok := Lookup(id)
		if !ok || r.Name == "" || len(r.Permits) == 0 || len(r.Excludes) == 0 {
			t.Errorf("Lookup(%q) = %+v, %v", id, r, ok)
		}
	}
	if _, ok := Lookup("0BSD"); ok {
		t.Error("Lookup(0BSD) found an entry; want none")
	}
	r, _ := Lookup("Apache-2.0")
	if want := []string{"License and copyright notice", "State changes"}; !reflect.DeepEqual(r.Requires, want) {
		t.Errorf("Apache-2.0 requires %v, want %v", r.Requires, want)
	}
	r, _ = Lookup("AGPL-3.0")
	if want := []string{"Disclose source", "License and copyright notice", "Network use is distribution", "Same license", "State changes"}; !reflect.DeepEqual(r.Requires, want) {
		t.Errorf("AGPL-3.0 requires %v, want %v", r.Requires, want)
	}
}

func TestReflow(t *testing.T) {
	text := "\n\n                  Example License\n               Version 1, May 2026\n\n" +
		"   TERMS AND CONDITIONS FOR USE\n\n" +
		"   1. Definitions.\n\n" +
		"   2. Grant. You may use\n   this <code> & more.\n\n" +
		"Plain text that\nwraps by hand.\r\n\n" +
		"        A second centered block\n\n" +
		"END\n"
	got := Reflow(text)
	want := []Block{
		{Kind: Centered, Lines: []string{"Example License", "Version 1, May 2026"}, Title: true},
		{Kind: Caption, Text: "TERMS AND CONDITIONS FOR USE"},
		{Kind: Section, Text: "1. Definitions."},
		{Kind: Section, Text: "2. Grant."},
		{Kind: Paragraph, Text: "You may use this <code> & more."},
		{Kind: Paragraph, Text: "Plain text that wraps by hand."},
		{Kind: Centered, Lines: []string{"A second centered block"}},
		{Kind: Paragraph, Text: "END"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Reflow =\n%#v\nwant\n%#v", got, want)
	}
}

// The Apache text's title block keeps its indentation through the blank
// line split, so it reads as a centered title.
func TestReflowApache(t *testing.T) {
	blocks := Reflow(string(readFile(t, "../../LICENSE-APACHE")))
	if len(blocks) < 4 {
		t.Fatalf("%d blocks", len(blocks))
	}
	if b := blocks[0]; b.Kind != Centered || !b.Title || b.Lines[0] != "Apache License" {
		t.Errorf("first block = %+v, want the centered title", b)
	}
	if b := blocks[1]; b.Kind != Caption || b.Text != "TERMS AND CONDITIONS FOR USE, REPRODUCTION, AND DISTRIBUTION" {
		t.Errorf("second block = %+v, want the caption", b)
	}
	if b := blocks[2]; b.Kind != Section || b.Text != "1. Definitions." {
		t.Errorf("third block = %+v, want section 1", b)
	}
}
