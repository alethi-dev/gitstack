package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/urfave/cli/v3"
	"golang.org/x/term"

	"github.com/alethi-dev/gitstack/internal/gs/branches"
	"github.com/alethi-dev/gitstack/internal/gs/checkout"
	"github.com/alethi-dev/gitstack/internal/gs/remoteinfo"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/gs/statuscmd"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

func stackCommand() *cli.Command {
	return &cli.Command{
		Name:  "stack",
		Usage: "Show the stack of reviews on the current branch",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "commits", Usage: "show commits and which review covers each"},
		},
		Action: stackAction,
		Commands: []*cli.Command{
			{
				Name:  "describe",
				Usage: "Set the stack-level description for the current branch's review stack",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "message", Aliases: []string{"m"}, Usage: "description text (opens $EDITOR when omitted)"},
					&cli.BoolFlag{Name: "clear", Usage: "remove the stack description"},
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: stackDescribeAction,
			},
			{
				Name:      "automerge",
				Usage:     "Turn automerge on or off for the current branch's stack (bare: show it); on, the server lands the whole stack once every review is approved and CI is green",
				ArgsUsage: "[on|off]",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
				},
				Action: stackAutomergeAction,
			},
			stackFixesCommand(),
			stackReadyCommand(),
			stackDraftCommand(),
		},
	}
}

func statusCommand() *cli.Command {
	return &cli.Command{
		Name:  "status",
		Usage: "Show working-tree state and where HEAD sits in the stack",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "remote", Usage: "also show remote branch diagnostics"},
		},
		Action: func(ctx context.Context, c *cli.Command) error {
			wd, _ := os.Getwd()
			if c.Bool("remote") {
				return remoteinfo.Run(ctx, remoteinfo.Options{Workdir: wd, Out: os.Stdout})
			}
			if err := maybeHydrateManifest(ctx, wd); err != nil {
				return err
			}
			return statuscmd.Run(ctx, newRenderer(c, os.Stdout), wd)
		},
	}
}

func checkoutCommand() *cli.Command {
	return &cli.Command{
		Name:      "checkout",
		Usage:     "Move to a review, commit, or branch",
		ArgsUsage: "<ref>",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "branch", Usage: "force branch checkout when a name also looks like a review/commit"},
		},
		Action: checkoutAction,
	}
}

func switchCommand() *cli.Command {
	return &cli.Command{
		Name:      "switch",
		Usage:     "Switch branches",
		ArgsUsage: "<branch> | -c <branch> [<start-point>]",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "c", Usage: "create and switch to a new branch, at <start-point> (default HEAD)"},
		},
		Action: switchAction,
	}
}

func topCommand() *cli.Command {
	return &cli.Command{
		Name:  "top",
		Usage: "Go back to the top of the stack",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "discard", Usage: "discard tracked changes first"},
		},
		Action: topAction,
	}
}

func branchCommand() *cli.Command {
	return &cli.Command{
		Name:  "branch",
		Usage: "List branches with GitStack review state (local by default; -r remote, -a all)",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "remotes", Aliases: []string{"r"}, Usage: "list remote-tracking branches instead of local ones"},
			&cli.BoolFlag{Name: "all", Aliases: []string{"a"}, Usage: "list local and remote-tracking branches"},
			&cli.StringFlag{Name: "remote", Usage: "remote a local branch without an upstream is compared against", Value: "origin"},
		},
		Action: branchesAction,
	}
}

func stackAction(ctx context.Context, c *cli.Command) error {
	return runStack(ctx, newRenderer(c, os.Stdout), c.Bool("commits"))
}

// stackDescribeAction implements `gs stack describe`. The description is
// stack-level state keyed by branch on the server: it is
// independent of any single review, so carving, split, fold, and reorder
// never lose it.
func stackDescribeAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repo, err := resolveRepoName(c, wd)
	if err != nil {
		return err
	}
	branch, err := manifest.CurrentBranch(ctx, wd)
	if err != nil {
		return err
	}
	client := reviewclient.New(cfg)
	description := ""
	if c.Bool("clear") {
		if strings.TrimSpace(c.String("message")) != "" {
			return fmt.Errorf("--clear conflicts with --message/-m")
		}
	} else {
		description = strings.TrimSpace(c.String("message"))
		if description == "" {
			if !term.IsTerminal(int(os.Stdin.Fd())) {
				return fmt.Errorf("description required (-m)")
			}
			// Prefill the editor with the current description so an
			// interactive edit revises the text instead of blindly
			// overwriting it. A fetch failure aborts before the user
			// composes text: silently opening an empty buffer would let
			// the save clobber an existing description (and a
			// branch_not_found here would make the later
			// SetBranchDescription fail anyway).
			bm, ferr := reviewclient.FetchBranch(ctx, client, repo, branch)
			if ferr != nil {
				return ferr
			}
			current := ""
			if bm != nil {
				current = bm.Description
			}
			// Descriptions are Markdown ('#' starts a heading, not an
			// editor comment), so use the non-stripping editor variant.
			description, err = editTextRaw(ctx, wd, "description", current)
			if err != nil {
				return err
			}
			if description == "" {
				return fmt.Errorf("description required (-m); use --clear to remove it")
			}
		}
	}
	if err := reviewclient.SetBranchDescription(ctx, client, repo, branch, description); err != nil {
		return err
	}
	if description == "" {
		fmt.Printf("cleared stack description for %s\n", branch)
		return nil
	}
	fmt.Printf("set stack description for %s\n", branch)
	return nil
}

func branchesAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() > 0 {
		return fmt.Errorf("to create and switch: gs switch -c %s", c.Args().First())
	}
	wd, _ := os.Getwd()
	return branches.Run(ctx, newRenderer(c, os.Stdout), branches.Options{
		Workdir: wd,
		Remote:  c.String("remote"),
		Remotes: c.Bool("remotes"),
		All:     c.Bool("all"),
	})
}

func checkoutAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() < 1 {
		return fmt.Errorf("usage: gs checkout <ref>")
	}
	wd, _ := os.Getwd()
	if err := repostate.BisectRefusal(wd); err != nil {
		return err
	}
	if c.Args().First() == "top" {
		return checkout.Return(ctx, wd, checkout.ReturnOpts{})
	}
	if strings.HasPrefix(c.Args().First(), "@") {
		return checkoutLane(ctx, wd, c.Args().First())
	}
	if err := maybeHydrateManifest(ctx, wd); err != nil {
		return err
	}
	res, err := checkout.CheckoutWithOptions(ctx, wd, c.Args().First(), checkout.CheckoutOpts{
		Branch: c.Bool("branch"),
	})
	if err != nil {
		return err
	}
	if res.SwitchedBranch {
		return syncBranchState(ctx, wd)
	}
	return nil
}

func switchAction(ctx context.Context, c *cli.Command) error {
	const usage = "usage: gs switch <branch> | gs switch -c <branch> [<start-point>]"
	switch {
	case c.NArg() < 1 || c.NArg() > 2:
		return errors.New(usage)
	case c.NArg() == 2 && !c.Bool("c"):
		// git switch takes a start point only when it creates a branch;
		// switching to an existing branch has nowhere to put one.
		return fmt.Errorf("a start point needs -c: gs switch -c %s %s", c.Args().Get(0), c.Args().Get(1))
	}
	wd, _ := os.Getwd()
	if err := repostate.BisectRefusal(wd); err != nil {
		return err
	}
	// The switch hydrates the new branch's stack from the server after
	// moving; refuse a server below the floor before moving.
	if err := requireServer(ctx); err != nil {
		return err
	}
	if err := checkout.Switch(ctx, wd, c.Args().First(), checkout.SwitchOpts{Create: c.Bool("c"), StartPoint: c.Args().Get(1)}); err != nil {
		return err
	}
	return syncBranchState(ctx, wd)
}

func topAction(ctx context.Context, c *cli.Command) error {
	wd, _ := os.Getwd()
	if err := repostate.BisectRefusal(wd); err != nil {
		return err
	}
	return checkout.Return(ctx, wd, checkout.ReturnOpts{Discard: c.Bool("discard")})
}

func syncBranchState(ctx context.Context, wd string) error {
	branch, err := manifest.CurrentBranch(ctx, wd)
	if err == nil && branch != "" {
		if _, lerr := manifest.LoadForBranch(wd, branch); lerr != nil {
			var bme *manifest.BranchMismatchError
			if errors.As(lerr, &bme) {
				// The manifest slot holds another branch's state. Clear it so
				// this branch can hydrate — but ONLY when there is nothing to
				// lose: a review-less manifest, one the server has already
				// seen (it matches the mirror ref), or one whose reviews the
				// server reports landed or abandoned. An unpushed carve with
				// reviews exists nowhere else; clearing it would destroy the
				// stack mapping.
				if foreign, ferr := manifest.Load(wd); ferr == nil &&
					!repostate.ManifestDisposable(ctx, wd, foreign, branchReviewsLister(wd)) {
					fmt.Fprintf(os.Stderr, "gs: keeping unpushed manifest for branch %s; switch back and 'gs push' to preserve its stack\n", foreign.Branch)
					return nil
				}
				_ = manifest.Clear(wd)
			}
		}
	}
	return maybeHydrateManifest(ctx, wd)
}
