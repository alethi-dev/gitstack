package cisetup

import (
	"slices"
	"testing"
)

func TestReads(t *testing.T) {
	for path, want := range map[string]bool{
		".github/workflows/ci.yml":        true,
		".github/ci-scope.sh":             true,
		".buildkite/lib/tools.sh":         true,
		".buildkite/pipeline.yml":         true,
		"go.mod":                          true,
		"tools/go.mod":                    true,
		"go.work":                         true,
		"ui/.nvmrc":                       true,
		"ui/package.json":                 true,
		"ui/bun.lock":                     true,
		"Dockerfile":                      true,
		".tool-versions":                  true,
		"buildkite.yml":                   true,
		"buildkite.yaml":                  true,
		"buildkite.json":                  true,
		"buildkite/pipeline.yml":          true,
		"buildkite/pipeline.yaml":         true,
		"buildkite/pipeline.json":         true,
		"sub/buildkite.yml":               false,
		"buildkite/other.sh":              false,
		"internal/buildkite/pipeline.yml": false,
		"go.sum":                          false,
		"internal/server/x.go":            false,
		"docs/github.md":                  false,
		"ui/src/package.json.ts":          false,
		"github/workflows/ci.yml":         false,
	} {
		if got := Reads(path); got != want {
			t.Errorf("Reads(%q) = %v; want %v", path, got, want)
		}
	}
}

func TestFilesKeepsOrder(t *testing.T) {
	got := Files([]string{"ui/package.json", "main.go", ".github/workflows/ci.yml", "go.sum"})
	if want := []string{"ui/package.json", ".github/workflows/ci.yml"}; !slices.Equal(got, want) {
		t.Fatalf("Files = %v; want %v", got, want)
	}
	if got := Files([]string{"main.go"}); got != nil {
		t.Fatalf("Files with no setup file = %v; want nil", got)
	}
}
