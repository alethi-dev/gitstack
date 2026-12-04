package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/skill"
)

func skillCommand() *cli.Command {
	return &cli.Command{
		Name:  "skill",
		Usage: "Manage the GitStack agent skill",
		Commands: []*cli.Command{
			{
				Name:      "install",
				Usage:     "Print the GitStack agent skill, or install it to a path",
				ArgsUsage: "[path]",
				Description: "With no path, the skill is written to stdout so it can be piped or\n" +
					"redirected anywhere. With a path, the skill is written to that file,\n" +
					"creating parent directories as needed. If the path is an existing\n" +
					"directory (or ends in a separator), the skill is written to\n" +
					"<path>/" + skill.Name + "/SKILL.md.\n\n" +
					"An installed skill is stamped and remembered, so later gs releases\n" +
					"update it automatically unless you edited it. A release never\n" +
					"replaces a copy written by a newer one, and a development build of\n" +
					"gs never updates it on its own. Reinstalling over a copy gs wrote\n" +
					"needs no --force. To only be reminded instead, set\n" +
					"auto_refresh = false under [skill] in ~/.config/gs/config.toml.",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "force", Aliases: []string{"f"}, Usage: "overwrite an edited or unrelated file"},
				},
				Action: skillInstallAction,
			},
		},
	}
}

func skillInstallAction(_ context.Context, c *cli.Command) error {
	// No path: emit to stdout (also the "just show me the skill" path).
	if c.NArg() == 0 {
		_, err := commandWriter(c).Write(skill.Content())
		return err
	}

	dest := skillInstallPath(c.Args().First())

	// A copy gs stamped and nobody edited is safe to replace; anything else
	// (edited, or a file gs did not write) needs --force.
	if existing, err := os.ReadFile(dest); err == nil && !c.Bool("force") {
		if in := skill.Inspect(existing); !in.Stamped || in.Edited {
			return fmt.Errorf("%s already exists and was edited or not written by gs; pass --force to overwrite", dest)
		}
	}

	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(dest, skill.Stamped(buildinfo.Version), 0o644); err != nil {
		return err
	}
	if dir, err := config.Dir(); err == nil {
		skill.RecordInstall(filepath.Join(dir, skill.StateFile), dest)
	}

	errw := commandErrWriter(c)
	if !skill.IsRelease(buildinfo.Version) {
		fmt.Fprintf(errw, "installed a dev copy of the %s skill -> %s\n", skill.Name, dest)
		fmt.Fprintf(errw, "this gs is a development build (version %q); the skill may describe commands that are not released yet\n", buildinfo.Version)
		return nil
	}
	fmt.Fprintf(errw, "installed %s skill -> %s\n", skill.Name, dest)
	return nil
}

func commandErrWriter(c *cli.Command) io.Writer {
	if c.Root().ErrWriter != nil {
		return c.Root().ErrWriter
	}
	return os.Stderr
}

// skillInstallPath resolves the destination file for an install path. A path is
// treated as a directory when it ends in a separator or already exists as a
// directory; in that case the skill lands at <arg>/<Name>/SKILL.md (the skills
// directory layout). Otherwise the arg is the exact file to write.
func skillInstallPath(arg string) string {
	isDir := strings.HasSuffix(arg, string(os.PathSeparator)) || strings.HasSuffix(arg, "/")
	if !isDir {
		if info, err := os.Stat(arg); err == nil && info.IsDir() {
			isDir = true
		}
	}
	if isDir {
		return filepath.Join(arg, skill.Name, "SKILL.md")
	}
	return arg
}
