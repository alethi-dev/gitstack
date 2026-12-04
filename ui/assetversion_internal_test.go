package ui

import (
	"regexp"
	"testing"
)

// The page version moves whenever any one page asset's bytes do, and only
// then: it is what tells a long-open tab that a deploy changed its scripts.
func TestPageVersionTracksEveryAsset(t *testing.T) {
	body, _, ok := Asset("shell.js")
	if !ok {
		t.Fatal("shell.js is not a registered asset")
	}
	t.Cleanup(func() { SetAsset("shell.js", body) })

	before := PageVersion()
	if !regexp.MustCompile(`^[0-9a-f]{12}$`).MatchString(before) {
		t.Fatalf("PageVersion = %q; want a 12-hex fingerprint", before)
	}
	if again := PageVersion(); again != before {
		t.Fatalf("PageVersion not stable: %q then %q", before, again)
	}
	SetAsset("shell.js", append(append([]byte(nil), body...), '\n'))
	if after := PageVersion(); after == before {
		t.Fatal("PageVersion did not change when shell.js did")
	}
	SetAsset("shell.js", body)
	if restored := PageVersion(); restored != before {
		t.Fatalf("PageVersion = %q after restoring shell.js; want %q", restored, before)
	}
}
