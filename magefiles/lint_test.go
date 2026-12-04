//go:build mage

package main

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/pkg/errors"
	"gopkg.in/yaml.v3"
)

// ciOnlyLint lists the commands of CI's lint job that `mage lint` leaves out
// on purpose, keyed as ciLintCommands prints them.
var ciOnlyLint = map[string]string{
	".: bash .github/ci-scope.sh --reuse-tested-tree": "CI's docs-only and already-tested skip; locally every step runs",
	"magefiles: go test -tags mage ./...":             "a test suite; run it in magefiles/ when you change it",
	"ui: bun run test":                                "vitest; `mage ui test` runs it",
	".: bash .github/secret-scan.sh":                  "needs Docker; run it from the repo root",
}

// TestLintMatchesCI fails when CI's lint job and `mage lint` drift: a new CI
// step must be added to lintSteps or to ciOnlyLint, and a local step must
// still exist in CI.
func TestLintMatchesCI(t *testing.T) {
	ci := ciLintCommands(t)
	local := map[string]bool{}
	for _, s := range lintSteps {
		local[s.dir+": "+strings.Join(s.args, " ")] = true
	}
	inCI := map[string]bool{}
	for _, c := range ci {
		inCI[c] = true
		if !local[c] && ciOnlyLint[c] == "" {
			t.Errorf("CI lint runs %q but mage lint does not; add it to lintSteps or ciOnlyLint", c)
		}
	}
	for c := range local {
		if !inCI[c] {
			t.Errorf("mage lint runs %q, which CI's lint job does not", c)
		}
	}
	for c := range ciOnlyLint {
		if !inCI[c] {
			t.Errorf("ciOnlyLint lists %q, which CI's lint job no longer runs", c)
		}
	}
}

// ciLintCommands parses the lint job of .github/workflows/ci.yml and returns each command it runs as "<dir>: <command>", honoring working-directory and splitting `cd x && a && b` and multi-line run blocks.
func ciLintCommands(t *testing.T) []string {
	t.Helper()
	body, err := os.ReadFile("../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Steps []struct {
				Uses string
				Run  string
				Dir  string `yaml:"working-directory"`
			}
		}
	}
	if err := yaml.Unmarshal(body, &wf); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range wf.Jobs["lint"].Steps {
		if strings.HasPrefix(s.Uses, "golangci/golangci-lint-action@") {
			out = append(out, ".: golangci-lint run ./...")
		}
		dir := "."
		if s.Dir != "" {
			dir = s.Dir
		}
		for _, line := range strings.Split(strings.TrimSpace(s.Run), "\n") {
			for _, part := range strings.Split(line, " && ") {
				if part == "" {
					continue
				}
				if d, ok := strings.CutPrefix(part, "cd "); ok {
					dir = d
					continue
				}
				out = append(out, dir+": "+part)
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("found no commands in CI's lint job")
	}
	return out
}

func TestRunLintRunsEveryStep(t *testing.T) {
	var ran []string
	err := runLint(lintSteps, func(s lintStep) error {
		ran = append(ran, s.name)
		if s.name == "golangci-lint" || s.name == "ui typecheck" {
			return errors.New("exit status 1")
		}
		return nil
	})
	if len(ran) != len(lintSteps) {
		t.Errorf("ran %v, want all %d steps", ran, len(lintSteps))
	}
	if err == nil || err.Error() != "lint failed: golangci-lint, ui typecheck" {
		t.Errorf("err = %v", err)
	}
	if err := runLint(lintSteps, func(lintStep) error { return nil }); err != nil {
		t.Errorf("clean run: %v", err)
	}
}

func TestRunLintSkipsUIAfterFailedInstall(t *testing.T) {
	var ran []string
	err := runLint(lintSteps, func(s lintStep) error {
		ran = append(ran, s.name)
		if s.name == uiInstallStep {
			return errors.New("lockfile out of date")
		}
		return nil
	})
	for _, s := range lintSteps {
		if s.needsUI && slices.Contains(ran, s.name) {
			t.Errorf("ran %s after the install failed", s.name)
		}
	}
	want := "lint failed: ui install (skipped after the failed install: ui format, ui css scope, ui typecheck)"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v\nwant %s", err, want)
	}
}
