//go:build mage

package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

// lintStep is one check `mage lint` runs. Each mirrors a step of CI's lint
// job (.github/workflows/ci.yml); lint_test.go fails when the two drift.
type lintStep struct {
	name string
	dir  string // relative to the repo root
	args []string
	// needsUI marks a step that needs ui/node_modules, so it is skipped
	// when the install step fails, as CI skips it.
	needsUI bool
}

// uiInstallStep names the step the needsUI steps depend on.
const uiInstallStep = "ui install"

var lintSteps = []lintStep{
	{name: "golangci-lint", dir: ".", args: []string{"golangci-lint", "run", "./..."}},
	// magefiles/ is its own module and every file is `//go:build mage`, so
	// golangci-lint never sees it.
	{name: "magefiles vet", dir: "magefiles", args: []string{"go", "vet", "-tags", "mage", "./..."}},
	{name: uiInstallStep, dir: "ui", args: []string{"bun", "install", "--frozen-lockfile"}},
	{name: "ui format", dir: "ui", args: []string{"bun", "run", "format:check"}, needsUI: true},
	{name: "ui css scope", dir: "ui", args: []string{"bun", "run", "lint:css"}, needsUI: true},
	{name: "ui typecheck", dir: "ui", args: []string{"bun", "run", "typecheck"}, needsUI: true},
}

// Lint runs CI's lint job locally: golangci-lint, `go vet` on magefiles/,
// then in ui/ a frozen-lockfile install, the prettier format check, the CSS
// scope check (ui/scripts/check-css-scope.mjs) and the TypeScript typecheck.
// Every step runs even when an earlier one fails, and the error names each
// failed step. The tests in that job (magefiles' go test, vitest) are left
// to `go test -tags mage` in magefiles/ and `mage ui test`.
func Lint(ctx context.Context) error {
	root, err := repoRoot(ctx)
	if err != nil {
		return err
	}
	return runLint(lintSteps, func(s lintStep) error {
		return cmd.Run(ctx, cmd.WithDir(filepath.Join(root, s.dir)), cmd.WithCMD(s.args[0], s.args[1:]...))
	})
}

// runLint runs every step through run, skipping the needsUI steps when the
// install failed, and returns an error naming the failed and skipped steps.
func runLint(steps []lintStep, run func(lintStep) error) error {
	var failed, skipped []string
	uiOK := true
	for _, s := range steps {
		if s.needsUI && !uiOK {
			skipped = append(skipped, s.name)
			continue
		}
		fmt.Printf("==> lint: %s (%s)\n", s.name, strings.Join(s.args, " "))
		if err := run(s); err != nil {
			failed = append(failed, s.name)
			fmt.Printf("==> lint: %s failed: %v\n", s.name, err)
			if s.name == uiInstallStep {
				uiOK = false
			}
		}
	}
	if len(failed) == 0 {
		return nil
	}
	msg := "lint failed: " + strings.Join(failed, ", ")
	if len(skipped) > 0 {
		msg += " (skipped after the failed install: " + strings.Join(skipped, ", ") + ")"
	}
	return errors.New(msg)
}
