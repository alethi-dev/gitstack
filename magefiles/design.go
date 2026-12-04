//go:build mage

package main

import (
	"context"
	"path/filepath"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
	"go.uber.org/zap"
)

// design dispatches the design-system subcommands.
func design(ctx context.Context) error {
	sub, args := GetConfig(ctx).sub()
	switch sub {
	case "-h", "--help", "help":
		return helpFor("design")
	}
	root, err := repoRoot(ctx)
	if err != nil {
		return err
	}
	switch sub {
	case "kit", "":
		out := filepath.Join(root, "dev", "design-kit")
		if len(args) > 0 {
			if out, err = filepath.Abs(args[0]); err != nil {
				return err
			}
		}
		return designKit(ctx, root, out)
	default:
		return unknownSub("design", sub)
	}
}

// designKit writes the claude.ai/design kit (package ui/designkit) to out:
// it builds the stylesheets the previews link, then runs TestDesignKit,
// which renders every card from an in-process server and writes the
// bundle. Uploading it is a separate, manual step (ui/.design-sync/NOTES.md).
func designKit(ctx context.Context, root, out string) error {
	if err := templGenerate(ctx, root); err != nil {
		return err
	}
	uiDir := filepath.Join(root, "ui")
	if err := cmd.Run(ctx, cmd.WithDir(uiDir), cmd.WithCMD("bun", "install", "--frozen-lockfile")); err != nil {
		return errors.Wrap(err, "bun install (ui)")
	}
	// The stylesheets are embedded at compile time, so they must exist
	// before the test binary builds.
	if err := cmd.Run(ctx, cmd.WithDir(uiDir), cmd.WithCMD("bun", "run", "build:css")); err != nil {
		return errors.Wrap(err, "build:css (ui)")
	}
	env, cleanup, err := testEnv()
	if err != nil {
		return err
	}
	defer cleanup()
	if err := cmd.Run(ctx, cmd.WithDir(root), cmd.WithEnv(env...), cmd.WithCMD("go", "test", "./ui/designkit/",
		"-run", "^TestDesignKit$", "-count=1", "-args", "-designkit.out="+out)); err != nil {
		return errors.Wrap(err, "render design kit")
	}
	zap.S().Infof("design kit written to %s", out)
	return nil
}
