package pathglob

import (
	"errors"
	"testing"
)

func TestMatch(t *testing.T) {
	for _, tt := range []struct {
		glob, path string
		want       bool
	}{
		{"docs/**", "docs/a.md", true},
		{"docs/**", "docs/x/y/z.md", true},
		{"docs/**", "docs", true},
		{"docs/**", "docsx/a.md", false},
		{"docs/**", "src/docs/a.md", false},
		{"docs/*", "docs/a.md", true},
		{"docs/*", "docs/x/a.md", false},
		{"*.md", "README.md", true},
		{"*.md", "docs/README.md", false},
		{"**/*.md", "README.md", true},
		{"**/*.md", "docs/x/README.md", true},
		{"**/*.md", "docs/x/README.go", false},
		{"internal/**/policy/*.go", "internal/policy/a.go", true},
		{"internal/**/policy/*.go", "internal/server/review/policy/a.go", true},
		{"internal/**/policy/*.go", "internal/server/review/policy/x/a.go", false},
		{"**", "anything/at/all", true},
		{"a/?.go", "a/b.go", true},
		{"a/?.go", "a/bc.go", false},
		{"a/[bc].go", "a/c.go", true},
		{".gitstack/policy.toml", ".gitstack/policy.toml", true},
		{".gitstack/policy.toml", ".gitstack/checks.toml", false},
		{"a/b", "a/b/c", false},
	} {
		g, err := Compile(tt.glob)
		if err != nil {
			t.Fatalf("Compile(%q): %v", tt.glob, err)
		}
		if got := g.Match(tt.path); got != tt.want {
			t.Errorf("%q ~ %q = %v; want %v", tt.glob, tt.path, got, tt.want)
		}
	}
}

func TestCompileRefuses(t *testing.T) {
	for _, bad := range []string{"", "/docs/**", "docs/", "docs//x", "a**b/c", "docs/**.md", "[", "a/[b", "a\x00b"} {
		if _, err := Compile(bad); !errors.Is(err, ErrMalformed) {
			t.Errorf("Compile(%q) err = %v; want ErrMalformed", bad, err)
		}
	}
}

func TestZeroGlobMatchesNothing(t *testing.T) {
	if (Glob{}).Match("a") {
		t.Fatal("zero Glob matched")
	}
}
