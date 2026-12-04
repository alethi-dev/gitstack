package marketing

import "testing"

// TestLinksFile parses the shipped links.txt: a bad line would otherwise
// only show up as every short link going to the homepage.
func TestLinksFile(t *testing.T) {
	if _, err := parseLinks(linksTxt); err != nil {
		t.Fatal(err)
	}
}

func TestParseLinks(t *testing.T) {
	got, err := parseLinks("# comment\n\nab12 /docs?utm_source=x\n")
	if err != nil {
		t.Fatal(err)
	}
	if got["ab12"] != "/docs?utm_source=x" || len(got) != 1 {
		t.Fatalf("parseLinks = %v", got)
	}

	for _, bad := range []string{
		"ab12",                   // no target
		"ab12 /docs extra",       // too many fields
		"AB12 /docs",             // uppercase code
		"a /docs",                // code too short
		"ab12 https://evil.test", // another host
		"ab12 //evil.test",       // protocol-relative
		`ab12 /\evil.test`,       // protocol-relative in browsers
		"ab12 docs",              // not a path
		"ab12 /a\nab12 /b",       // duplicate code
	} {
		if _, err := parseLinks(bad); err == nil {
			t.Errorf("parseLinks(%q): want an error", bad)
		}
	}
}
