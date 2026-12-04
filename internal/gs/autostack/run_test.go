package autostack

import (
	"reflect"
	"testing"

	"github.com/alethi-dev/gitstack/internal/autostack/toolchain"
)

func TestDepsFromSpecFloorsEmptyBuild(t *testing.T) {
	d := depsFromSpec(toolchain.Spec{}) // all empty
	if !reflect.DeepEqual(d.BuildCmd, []string{"true"}) {
		t.Fatalf("empty build should floor to [true], got %v", d.BuildCmd)
	}
	if len(d.TestCmd) != 0 || len(d.FormatCmd) != 0 {
		t.Fatalf("empty test/format should stay empty, got test=%v format=%v", d.TestCmd, d.FormatCmd)
	}
	if d.MaxRounds != 3 || d.Reviewer == nil || d.Proposer == nil {
		t.Fatalf("deps not fully populated: %+v", d)
	}
}

func TestDepsFromSpecPassesThrough(t *testing.T) {
	spec := toolchain.Spec{
		Build:  []string{"cargo", "build"},
		Test:   []string{"cargo", "test"},
		Format: []string{"cargo", "fmt"},
	}
	d := depsFromSpec(spec)
	if !reflect.DeepEqual(d.BuildCmd, spec.Build) ||
		!reflect.DeepEqual(d.TestCmd, spec.Test) ||
		!reflect.DeepEqual(d.FormatCmd, spec.Format) {
		t.Fatalf("passthrough failed: %+v", d)
	}
}
