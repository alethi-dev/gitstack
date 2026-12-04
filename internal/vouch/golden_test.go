package vouch

import (
	"os"
	"path/filepath"
	"testing"
)

// The golden files were written by Vouch itself (main at d66fa29a, 2026-07-12, on
// Nushell 0.117.0): testdata/golden/<input>__<op>.td is the file Vouch
// leaves after running op on testdata/<input>.td through its lib.nu
// functions with --default-platform github, as its GitHub actions call
// them. sample__cli_add_newuser_denounce_spammer.td is its CLI's `vouch add
// newuser --write` then `vouch denounce github:spammer --reason ...
// --write` on sample.td, with the CLI's default of no default platform.
// GitStack's writes must match them byte for byte, so a file edited by
// either tool reads the same to the other.

var goldenOps = map[string]func([]Line) []Line{
	"roundtrip":   func(l []Line) []Line { return l },
	"add_newuser": func(l []Line) []Line { return Add(l, ParseHandle("newuser"), DefaultPlatform, "") },
	"add_github_alice_details": func(l []Line) []Line {
		return Add(l, ParseHandle("github:alice"), DefaultPlatform, "reviewed R12")
	},
	"add_gitstack_alice":    func(l []Line) []Line { return Add(l, ParseHandle("gitstack:alice"), DefaultPlatform, "") },
	"add_uppercase":         func(l []Line) []Line { return Add(l, ParseHandle("GitHub:NewPerson"), DefaultPlatform, "") },
	"denounce_mitchellh":    func(l []Line) []Line { return Denounce(l, ParseHandle("github:mitchellh"), DefaultPlatform, "spam") },
	"denounce_new_noreason": func(l []Line) []Line { return Denounce(l, ParseHandle("zz-top"), DefaultPlatform, "") },
	"remove_alice":          func(l []Line) []Line { return Remove(l, ParseHandle("alice"), DefaultPlatform) },
	"remove_gitstack_bob":   func(l []Line) []Line { return Remove(l, ParseHandle("gitstack:bob"), DefaultPlatform) },
}

func TestGoldenMatchesVouch(t *testing.T) {
	for _, input := range []string{"sample", "messy", "empty", "comments"} {
		body, err := os.ReadFile(filepath.Join("testdata", input+".td"))
		if err != nil {
			t.Fatal(err)
		}
		for name, op := range goldenOps {
			t.Run(input+"/"+name, func(t *testing.T) {
				want, err := os.ReadFile(filepath.Join("testdata", "golden", input+"__"+name+".td"))
				if err != nil {
					t.Fatal(err)
				}
				if got := Format(op(Parse(body))); string(got) != string(want) {
					t.Errorf("got:\n%s\nwant (Vouch's):\n%s", got, want)
				}
			})
		}
	}
}

func TestGoldenMatchesVouchCLI(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("testdata", "sample.td"))
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "golden", "sample__cli_add_newuser_denounce_spammer.td"))
	if err != nil {
		t.Fatal(err)
	}
	lines := Add(Parse(body), ParseHandle("newuser"), "", "")
	lines = Denounce(Parse(Format(lines)), ParseHandle("github:spammer"), "", "Submitted AI slop")
	if got := Format(lines); string(got) != string(want) {
		t.Errorf("got:\n%s\nwant (Vouch's):\n%s", got, want)
	}
}
