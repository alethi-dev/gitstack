package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/addpass"
)

func addCommand() *cli.Command {
	return &cli.Command{
		Name:      "add",
		Usage:     "Stage files (passthrough to git add)",
		ArgsUsage: "<pathspec>...",
		Action: func(ctx context.Context, c *cli.Command) error {
			wd, _ := os.Getwd()
			return addpass.Run(ctx, wd, c.Args().Slice())
		},
	}
}

func rmCommand() *cli.Command {
	return &cli.Command{
		Name:            "rm",
		Usage:           "Stage file deletions (passthrough to git rm)",
		ArgsUsage:       "[<git rm options>] <pathspec>...",
		SkipFlagParsing: true,
		Action: func(ctx context.Context, c *cli.Command) error {
			if helpOnly(c) {
				return cli.ShowCommandHelp(ctx, c.Root(), c.Name)
			}
			wd, _ := os.Getwd()
			return addpass.Remove(ctx, wd, c.Args().Slice())
		},
	}
}

func mvCommand() *cli.Command {
	return &cli.Command{
		Name:            "mv",
		Usage:           "Stage file renames (passthrough to git mv)",
		ArgsUsage:       "[<git mv options>] <source>... <destination>",
		SkipFlagParsing: true,
		Action: func(ctx context.Context, c *cli.Command) error {
			if helpOnly(c) {
				return cli.ShowCommandHelp(ctx, c.Root(), c.Name)
			}
			wd, _ := os.Getwd()
			return addpass.Move(ctx, wd, c.Args().Slice())
		},
	}
}

// helpOnly reports a passthrough invoked as `gs <verb> --help`, which shows
// gs's help rather than git's man page.
func helpOnly(c *cli.Command) bool {
	args := c.Args().Slice()
	return len(args) == 1 && (args[0] == "--help" || args[0] == "-h")
}

func remoteCommand() *cli.Command {
	return &cli.Command{
		Name:            "remote",
		Usage:           "Inspect git remotes, or point one at a renamed repo (passthrough to read-only git remote forms and set-url)",
		ArgsUsage:       "[-v] | get-url <name> | show [name] | set-url <name> <url>",
		SkipFlagParsing: true,
		Action:          gitRemoteAction,
	}
}

func gitPassthroughCommand(name string) *cli.Command {
	return &cli.Command{
		Name:            name,
		Usage:           "(git) passthrough to git " + name,
		SkipFlagParsing: true,
		Action: func(ctx context.Context, c *cli.Command) error {
			return runGitPassthrough(ctx, name, c.Args().Slice())
		},
	}
}

func blockedGitCommand(name, guidance string) *cli.Command {
	return &cli.Command{
		Name:            name,
		Hidden:          true,
		SkipFlagParsing: true,
		Action: func(context.Context, *cli.Command) error {
			return errors.New(guidance)
		},
	}
}

func runGitPassthrough(ctx context.Context, name string, args []string) error {
	cmd := exec.CommandContext(ctx, "git", append([]string{name}, args...)...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func gitRemoteAction(ctx context.Context, c *cli.Command) error {
	if helpOnly(c) {
		return cli.ShowCommandHelp(ctx, c.Root(), c.Name)
	}
	args := c.Args().Slice()
	if !allowedRemoteArgs(args) {
		return errors.New("`gs remote` only supports `gs remote`, `gs remote -v`, `gs remote get-url <name>`, `gs remote show [name]`, and `gs remote set-url <name> <url>`")
	}
	return runGitPassthrough(ctx, "remote", args)
}

func allowedRemoteArgs(args []string) bool {
	if len(args) == 0 {
		return true
	}
	switch args[0] {
	case "-v":
		return len(args) == 1
	case "get-url":
		return len(args) >= 2
	case "show":
		return true
	case "set-url":
		// Only the remote's URL, as when a repo was renamed: it rewrites a
		// line of the clone's config and touches no commit, ref or
		// manifest. git's --push, --add and --delete forms are not taken.
		return len(args) == 3 && !strings.HasPrefix(args[1], "-") && !strings.HasPrefix(args[2], "-")
	default:
		return false
	}
}

func rootAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() == 0 {
		return runStack(ctx, newRenderer(c, os.Stdout), false)
	}
	name := c.Args().First()
	msg := fmt.Sprintf("unknown command %q", name)
	if suggestion := commandSuggestion(c.Commands, name); suggestion != "" {
		msg += fmt.Sprintf("\nDid you mean %q?", suggestion)
	}
	return errors.New(msg)
}

func commandSuggestion(commands []*cli.Command, provided string) string {
	best := ""
	bestDistance := 0
	for _, command := range commands {
		if command.Hidden {
			continue
		}
		for _, name := range command.Names() {
			distance := levenshtein(provided, name)
			if best == "" || distance < bestDistance {
				best = name
				bestDistance = distance
			}
		}
	}
	if best == "" || bestDistance > max(2, len(provided)/3) {
		return ""
	}
	return best
}

func levenshtein(a, b string) int {
	if a == "" {
		return len(b)
	}
	if b == "" {
		return len(a)
	}
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 0
			if a[i-1] != b[j-1] {
				cost = 1
			}
			cur[j] = min(
				cur[j-1]+1,
				prev[j]+1,
				prev[j-1]+cost,
			)
		}
		prev = cur
	}
	return prev[len(b)]
}
