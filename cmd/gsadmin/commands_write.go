package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/urfave/cli/v3"
	"golang.org/x/term"

	"github.com/alethi-dev/gitstack/internal/gsadmin/adminclient"
)

// adminClient builds the HTTP admin client against the resolved
// environment's server, for a read or a write.
func adminClient(ctx context.Context, c *cli.Command) (*adminclient.Client, error) {
	_, env, err := resolveEnv(ctx, c)
	if err != nil {
		return nil, err
	}
	if env.Server == "" {
		return nil, fmt.Errorf("environment has no server URL; set server")
	}
	if env.Token == "" {
		return nil, fmt.Errorf("environment has no token; run: gsadmin login --env <name>")
	}
	return newAdminClient(env), nil
}

// confirmDestructive gates a destructive op behind a typed confirmation. With
// --yes <name> it checks the value matches; on a TTY it prompts; otherwise it
// refuses.
func confirmDestructive(c *cli.Command, target, what string) error {
	if y := c.String("yes"); y != "" {
		if y != target {
			return fmt.Errorf("--yes %q does not match %q", y, target)
		}
		return nil
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return fmt.Errorf("refusing to %s %q without confirmation; pass --yes %s", what, target, target)
	}
	fmt.Fprintf(os.Stderr, "This will %s %q. Type the name to confirm: ", what, target)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if strings.TrimSpace(line) != target {
		return fmt.Errorf("confirmation did not match; aborted")
	}
	return nil
}

func userArg(c *cli.Command) (string, error) {
	h := strings.TrimSpace(c.Args().First())
	if h == "" {
		return "", fmt.Errorf("usage: gsadmin user %s <handle>", c.Name)
	}
	return h, nil
}

func ptrBool(b bool) *bool { return &b }

func okf(c *cli.Command, format string, args ...any) {
	fmt.Fprintf(outWriter(c), "ok: "+format+"\n", args...)
}

// --- user write verbs ---

func setAdminCommand() *cli.Command {
	return &cli.Command{Name: "set-admin", Usage: "Grant site admin", ArgsUsage: "<handle>", Action: func(ctx context.Context, c *cli.Command) error {
		return patchUserAction(ctx, c, ptrBool(true), nil, nil, "granted admin to")
	}}
}

func unsetAdminCommand() *cli.Command {
	return &cli.Command{Name: "unset-admin", Usage: "Revoke site admin", ArgsUsage: "<handle>", Action: func(ctx context.Context, c *cli.Command) error {
		return patchUserAction(ctx, c, ptrBool(false), nil, nil, "revoked admin from")
	}}
}

func disableUserCommand() *cli.Command {
	return &cli.Command{Name: "disable", Usage: "Block login and revoke active credentials", ArgsUsage: "<handle>", Action: func(ctx context.Context, c *cli.Command) error {
		return patchUserAction(ctx, c, nil, ptrBool(true), nil, "disabled")
	}}
}

func enableUserCommand() *cli.Command {
	return &cli.Command{Name: "enable", Usage: "Re-enable a disabled user", ArgsUsage: "<handle>", Action: func(ctx context.Context, c *cli.Command) error {
		return patchUserAction(ctx, c, nil, ptrBool(false), nil, "enabled")
	}}
}

// setInviteQuotaCommand raises (or lowers) a user's invite quota. There is
// no self-serve path for this by design: users who run out are told to
// contact us, and an operator runs this verb.
func setInviteQuotaCommand() *cli.Command {
	return &cli.Command{
		Name:      "set-invite-quota",
		Usage:     "Set a user's invite quota",
		ArgsUsage: "<handle> <n>",
		Action: func(ctx context.Context, c *cli.Command) error {
			handle := strings.TrimSpace(c.Args().First())
			rawN := strings.TrimSpace(c.Args().Get(1))
			if handle == "" || rawN == "" {
				return fmt.Errorf("usage: gsadmin user set-invite-quota <handle> <n>")
			}
			n, err := strconv.Atoi(rawN)
			if err != nil || n < 0 {
				return fmt.Errorf("invite quota must be a non-negative integer, got %q", rawN)
			}
			cl, err := adminClient(ctx, c)
			if err != nil {
				return err
			}
			if err := cl.PatchUser(ctx, handle, nil, nil, &n); err != nil {
				return err
			}
			okf(c, "set invite quota for %s to %d", handle, n)
			return nil
		},
	}
}

func patchUserAction(ctx context.Context, c *cli.Command, isAdmin, disabled *bool, inviteQuota *int, verb string) error {
	handle, err := userArg(c)
	if err != nil {
		return err
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	if err := cl.PatchUser(ctx, handle, isAdmin, disabled, inviteQuota); err != nil {
		return err
	}
	okf(c, "%s %s", verb, handle)
	return nil
}

func logoutUserCommand() *cli.Command {
	return &cli.Command{Name: "logout", Usage: "Revoke a user's sessions and device tokens", ArgsUsage: "<handle>", Action: func(ctx context.Context, c *cli.Command) error {
		handle, err := userArg(c)
		if err != nil {
			return err
		}
		cl, err := adminClient(ctx, c)
		if err != nil {
			return err
		}
		if err := cl.LogoutUser(ctx, handle); err != nil {
			return err
		}
		okf(c, "logged out %s", handle)
		return nil
	}}
}

func deleteUserCommand() *cli.Command {
	return &cli.Command{
		Name:      "delete",
		Usage:     "Delete a user (destructive)",
		ArgsUsage: "<handle>",
		Flags:     []cli.Flag{&cli.StringFlag{Name: "yes", Usage: "confirm by repeating the handle (non-interactive)"}},
		Action: func(ctx context.Context, c *cli.Command) error {
			handle, err := userArg(c)
			if err != nil {
				return err
			}
			if err := confirmDestructive(c, handle, "delete user"); err != nil {
				return err
			}
			cl, err := adminClient(ctx, c)
			if err != nil {
				return err
			}
			if err := cl.DeleteUser(ctx, handle); err != nil {
				return err
			}
			okf(c, "deleted user %s", handle)
			return nil
		},
	}
}

// --- repo write verbs ---

func deleteRepoCommand() *cli.Command {
	return &cli.Command{
		Name:      "delete",
		Usage:     "Delete a repo (destructive)",
		ArgsUsage: "<ns>/<name>",
		Flags:     []cli.Flag{&cli.StringFlag{Name: "yes", Usage: "confirm by repeating ns/name (non-interactive)"}},
		Action: func(ctx context.Context, c *cli.Command) error {
			ns, name, err := splitRepoArg(c.Args().First())
			if err != nil {
				return err
			}
			if err := confirmDestructive(c, ns+"/"+name, "delete repo"); err != nil {
				return err
			}
			cl, err := adminClient(ctx, c)
			if err != nil {
				return err
			}
			if err := cl.DeleteRepo(ctx, ns, name); err != nil {
				return err
			}
			okf(c, "deleted repo %s/%s", ns, name)
			return nil
		},
	}
}

func visibilityCommand() *cli.Command {
	return &cli.Command{
		Name:      "visibility",
		Usage:     "Set repo visibility",
		ArgsUsage: "<ns>/<name> <public|private>",
		Action: func(ctx context.Context, c *cli.Command) error {
			ns, name, err := splitRepoArg(c.Args().First())
			if err != nil {
				return err
			}
			vis := strings.TrimSpace(c.Args().Get(1))
			if vis != "public" && vis != "private" {
				return fmt.Errorf("visibility must be 'public' or 'private'")
			}
			cl, err := adminClient(ctx, c)
			if err != nil {
				return err
			}
			if err := cl.SetRepoVisibility(ctx, ns, name, vis); err != nil {
				return err
			}
			okf(c, "set %s/%s visibility to %s", ns, name, vis)
			return nil
		},
	}
}

// renameRepoCommand renames a repo within its namespace; the old name
// redirects to it until someone creates a repo there.
func renameRepoCommand() *cli.Command {
	return &cli.Command{
		Name:      "rename",
		Usage:     "Rename a repo within its namespace (the old name redirects until reused)",
		ArgsUsage: "<ns>/<name> <new-name>",
		Flags:     []cli.Flag{&cli.StringFlag{Name: "yes", Usage: "confirm by repeating ns/name (non-interactive)"}},
		Action: func(ctx context.Context, c *cli.Command) error {
			ns, name, err := splitRepoArg(c.Args().First())
			if err != nil {
				return err
			}
			newName := strings.TrimSpace(c.Args().Get(1))
			if newName == "" || strings.Contains(newName, "/") {
				return fmt.Errorf("usage: gsadmin repo rename <ns>/<name> <new-name>")
			}
			if err := confirmDestructive(c, ns+"/"+name, "rename repo"); err != nil {
				return err
			}
			cl, err := adminClient(ctx, c)
			if err != nil {
				return err
			}
			if err := cl.RenameRepo(ctx, ns, name, newName); err != nil {
				return err
			}
			okf(c, "renamed %s/%s to %s/%s", ns, name, ns, newName)
			return nil
		},
	}
}

// archiveRepoCommand is repo archive (archived) or repo unarchive.
func archiveRepoCommand(archived bool) *cli.Command {
	verb, usage := "unarchive", "Let an archived repo take writes again"
	if archived {
		verb, usage = "archive", "Make a repo read-only until it is unarchived"
	}
	return &cli.Command{
		Name:      verb,
		Usage:     usage,
		ArgsUsage: "<ns>/<name>",
		Action: func(ctx context.Context, c *cli.Command) error {
			ns, name, err := splitRepoArg(c.Args().First())
			if err != nil {
				return err
			}
			cl, err := adminClient(ctx, c)
			if err != nil {
				return err
			}
			if err := cl.SetRepoArchived(ctx, ns, name, archived); err != nil {
				return err
			}
			okf(c, "%sd %s/%s", verb, ns, name)
			return nil
		},
	}
}

// githubLinkCommand points a repo's GitHub link at the repository's name
// after a rename on GitHub that the link did not follow. It reads the link
// and sends it back with only the owner and name changed; the server checks
// them against the repository id the link records.
func githubLinkCommand() *cli.Command {
	return &cli.Command{
		Name:      "github-link",
		Usage:     "Set the GitHub owner and name a repo's link records (the repository id stays)",
		ArgsUsage: "<ns>/<name>",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "owner", Usage: "GitHub owner the repository has now", Required: true},
			&cli.StringFlag{Name: "repo", Usage: "GitHub name the repository has now", Required: true},
		},
		Action: func(ctx context.Context, c *cli.Command) error {
			ns, name, err := splitRepoArg(c.Args().First())
			if err != nil {
				return err
			}
			cl, err := adminClient(ctx, c)
			if err != nil {
				return err
			}
			link, err := cl.RepoGitHubLink(ctx, ns, name)
			if err != nil {
				return err
			}
			if link.InstallationID == 0 || link.Owner == "" {
				return fmt.Errorf("%s/%s has no GitHub link", ns, name)
			}
			from := link.Owner + "/" + link.Repo
			link.Owner, link.Repo = c.String("owner"), c.String("repo")
			if err := cl.SetRepoGitHubLink(ctx, ns, name, link); err != nil {
				return err
			}
			okf(c, "%s/%s's GitHub link: %s -> %s/%s", ns, name, from, link.Owner, link.Repo)
			return nil
		},
	}
}

func restoreMainCommand() *cli.Command {
	return &cli.Command{
		Name:      "restore-main",
		Usage:     "Reset the repo's default branch to a SHA",
		ArgsUsage: "<ns>/<name>",
		Flags:     []cli.Flag{&cli.StringFlag{Name: "sha", Usage: "target commit SHA", Required: true}},
		Action: func(ctx context.Context, c *cli.Command) error {
			ns, name, err := splitRepoArg(c.Args().First())
			if err != nil {
				return err
			}
			cl, err := adminClient(ctx, c)
			if err != nil {
				return err
			}
			if err := cl.RestoreRepoMain(ctx, ns, name, c.String("sha")); err != nil {
				return err
			}
			okf(c, "restored %s/%s main to %s", ns, name, c.String("sha"))
			return nil
		},
	}
}

func pullCommand() *cli.Command {
	return &cli.Command{
		Name:      "pull",
		Usage:     "Pull GitHub's branches into the GitStack bare repo (advance-only)",
		ArgsUsage: "<ns>/<name>",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "dry-run", Usage: "report the plan without changing any ref"},
			&cli.StringSliceFlag{Name: "force", Usage: "force-overwrite this branch even if divergent (repeatable)"},
		},
		Action: func(ctx context.Context, c *cli.Command) error {
			ns, name, err := splitRepoArg(c.Args().First())
			if err != nil {
				return err
			}
			cl, err := adminClient(ctx, c)
			if err != nil {
				return err
			}
			rep, err := cl.RepoPull(ctx, ns, name, c.StringSlice("force"), c.Bool("dry-run"))
			if err != nil {
				return err
			}
			w := outWriter(c)
			if c.Bool("json") {
				return printJSON(w, rep)
			}
			renderPullReport(w, rep)
			return nil
		},
	}
}

func mirrorRetryCommand() *cli.Command {
	return &cli.Command{
		Name:      "mirror-retry",
		Usage:     "Retry the GitHub mirror",
		ArgsUsage: "<ns>/<name>",
		Action: func(ctx context.Context, c *cli.Command) error {
			ns, name, err := splitRepoArg(c.Args().First())
			if err != nil {
				return err
			}
			cl, err := adminClient(ctx, c)
			if err != nil {
				return err
			}
			if err := cl.MirrorRetry(ctx, ns, name); err != nil {
				return err
			}
			okf(c, "retried mirror for %s/%s", ns, name)
			return nil
		},
	}
}

func resyncCommand() *cli.Command {
	return &cli.Command{
		Name:      "resync",
		Usage:     "Re-pull GitHub issues and pull requests for a repo",
		ArgsUsage: "<ns>/<name>",
		Action: func(ctx context.Context, c *cli.Command) error {
			ns, name, err := splitRepoArg(c.Args().First())
			if err != nil {
				return err
			}
			cl, err := adminClient(ctx, c)
			if err != nil {
				return err
			}
			if err := cl.ResyncRepo(ctx, ns, name); err != nil {
				return err
			}
			okf(c, "resynced %s/%s", ns, name)
			return nil
		},
	}
}

// --- maintenance ---

// demoCommand groups operations on the seeded demo repos.
func demoCommand() *cli.Command {
	return &cli.Command{
		Name:  "demo",
		Usage: "Manage the seeded demo repos",
		Commands: []*cli.Command{
			{
				Name:  "reseed",
				Usage: "Rebuild the demo repos (demo/acme-pay, acme-web, acme-infra) from the running server's seed code (no restart)",
				Action: func(ctx context.Context, c *cli.Command) error {
					cl, err := adminClient(ctx, c)
					if err != nil {
						return err
					}
					if err := cl.ReseedDemo(ctx); err != nil {
						return err
					}
					okf(c, "reseeded the demo repos in demo/")
					return nil
				},
			},
		},
	}
}

// activityCommand groups operations on the contribution chart's rollup.
func activityCommand() *cli.Command {
	return &cli.Command{
		Name:  "activity",
		Usage: "Manage the profile contribution chart's daily rollup",
		Commands: []*cli.Command{
			{
				Name: "backfill",
				Usage: "Rebuild contribution chart rows for days before --before from review history " +
					"(review pushes, lands, LGTMs; in each user's current time zone). Days on or after the cutoff " +
					"keep their live rows, so a rerun with the same cutoff writes the same rows",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "before", Usage: "first day (YYYY-MM-DD) left to the live writers: pass the day the chart shipped", Required: true},
					&cli.StringFlag{Name: "user", Usage: "rebuild one user's rows, by handle (default: every user)"},
				},
				Action: func(ctx context.Context, c *cli.Command) error {
					cl, err := adminClient(ctx, c)
					if err != nil {
						return err
					}
					res, err := cl.BackfillActivity(ctx, c.String("before"), c.String("user"))
					if err != nil {
						return err
					}
					okf(c, "rebuilt %d rows for %d users from %d repos, days before %s", res.Rows, res.Users, res.Repos, res.Before)
					return nil
				},
			},
			{
				Name: "commits",
				Usage: "Count default-branch commits for the chart's Commits mode: catch every repo (or --repo) up " +
					"from where its index stopped, so a rerun changes nothing. --rebuild recounts whole histories; " +
					"run it after a user's email, verified emails, GitHub link or time zone changes",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "repo", Usage: "index one repo, ns/name (default: every repo)"},
					&cli.BoolFlag{Name: "rebuild", Usage: "walk each whole history again and replace its counts"},
				},
				Action: func(ctx context.Context, c *cli.Command) error {
					cl, err := adminClient(ctx, c)
					if err != nil {
						return err
					}
					res, err := cl.IndexActivityCommits(ctx, c.String("repo"), c.Bool("rebuild"))
					if err != nil {
						return err
					}
					okf(c, "indexed %d repos (%d from scratch): %d commits read, %d matched to users, %d rows written",
						res.Repos, res.Rebuilt, res.Commits, res.Matched, res.Rows)
					return nil
				},
			},
		},
	}
}
