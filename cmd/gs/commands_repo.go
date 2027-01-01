package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/clone"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/initrepo"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repocreate"
	"github.com/alethi-dev/gitstack/internal/gs/repoimport"
	"github.com/alethi-dev/gitstack/internal/gs/reporestore"
	"github.com/alethi-dev/gitstack/internal/gs/reposeed"
	"github.com/alethi-dev/gitstack/internal/gs/repoutil"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/gs/serverurl"
	"github.com/alethi-dev/gitstack/internal/stackref"
)

func repoCommand() *cli.Command {
	cmd := &cli.Command{
		Name:  "repo",
		Usage: "Repo operations",
		Commands: []*cli.Command{
			{
				Name:      "create",
				Usage:     "Create a new repository on the server",
				ArgsUsage: "<name>",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "github", Usage: "Also create and mirror a GitHub repository"},
					&cli.StringFlag{Name: "github-owner", Usage: "GitHub user or org for --github (default: your GitHub login)"},
					&cli.StringFlag{Name: "visibility", Usage: "private|public (default private); with --github, the GitHub repository's too"},
					&cli.BoolFlag{Name: "seed", Usage: "Give main an empty first commit (same as gs repo seed)"},
					&cli.BoolFlag{Name: "clone", Usage: "Clone the new repository into ./<name>"},
					&cli.IntFlag{Name: "first-review", Usage: "Number its first review N (R<N>), above a renamed repo's numbers when it takes that repo's old name"},
				},
				Action: repoCreateAction,
			},
			{
				Name:      "delete",
				Usage:     "Delete a repository you own (destructive)",
				ArgsUsage: "<ns>/<name> | <name>",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "force", Aliases: []string{"f"}, Usage: "skip the confirmation prompt"},
				},
				Action: repoDeleteAction,
			},
			{
				Name:      "visibility",
				Usage:     "Make a repository you own public or private",
				ArgsUsage: "<public|private> [<ns>/<name>]",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "force", Aliases: []string{"f"}, Usage: "skip the confirmation prompt"},
				},
				Action: repoVisibilityAction,
			},
			{
				Name:      "rename",
				Usage:     "Rename a repository you own within its namespace; the old name redirects until someone reuses it",
				ArgsUsage: "<new-name> [<ns>/<name>]",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "force", Aliases: []string{"f"}, Usage: "skip the confirmation prompt"},
				},
				Action: repoRenameAction,
			},
			{
				Name:      "archive",
				Usage:     "Make a repository you own read-only until it is unarchived",
				ArgsUsage: "[<ns>/<name>]",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "force", Aliases: []string{"f"}, Usage: "skip the confirmation prompt"},
				},
				Action: repoArchiveAction,
			},
			{
				Name:      "unarchive",
				Usage:     "Let an archived repository you own take writes again",
				ArgsUsage: "[<ns>/<name>]",
				Action:    repoUnarchiveAction,
			},
			{
				Name:      "prune",
				Usage:     "Delete branches already merged into the default branch, squash merges included (GitStack + GitHub)",
				ArgsUsage: "[<ns>/<name>]",
				Flags: []cli.Flag{
					&cli.StringSliceFlag{Name: "keep", Usage: "glob of branches to never delete (repeatable; adds to the [prune] keep list in .gitstack/policy.toml)"},
					&cli.BoolFlag{Name: "dry-run", Usage: "show what would be deleted; delete nothing"},
					&cli.BoolFlag{Name: "force", Aliases: []string{"f"}, Usage: "skip the confirmation prompt"},
					&cli.BoolFlag{Name: "json", Usage: "print the plan as JSON and exit (deletes nothing)"},
				},
				Action: repoPruneAction,
			},
			{
				Name:  "restore",
				Usage: "Re-anchor a freshly restored server from this clone",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "repo", Usage: "repo name (default: infer from origin)"},
					&cli.StringFlag{Name: "branch", Usage: "stack branch to restore (default: current branch)"},
					&cli.StringFlag{Name: "base", Usage: "local base branch/ref", Value: "main"},
					&cli.StringFlag{Name: "remote", Usage: "git remote", Value: "origin"},
				},
				Action: repoRestoreAction,
			},
			{
				Name:      "seed",
				Usage:     "Give an empty repo's default branch an empty first commit so reviews have a base (in a clone, also moves the current branch onto it)",
				ArgsUsage: "[<ns>/<name>]",
				Action:    repoSeedAction,
			},
			{
				Name:      "mirror-github",
				Usage:     "Mirror an existing repository to a new GitHub repository and push every branch to it",
				ArgsUsage: "[<ns>/<name>]",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "owner", Usage: "GitHub user or org to create it under (default: the namespace when the GitStack app is installed there, else your GitHub login)"},
					&cli.StringFlag{Name: "name", Usage: "GitHub repository name (default: the repository's name)"},
					&cli.StringFlag{Name: "visibility", Usage: "private|public (default private)"},
				},
				Action: repoMirrorGitHubAction,
			},
			{
				Name:      "resync-github",
				Usage:     "Push branches GitHub is missing or behind on to the GitHub mirror; branches changed on GitHub are left alone unless named with --force",
				ArgsUsage: "[<ns>/<name>]",
				Flags: []cli.Flag{
					&cli.StringSliceFlag{Name: "force", Usage: "branch to overwrite on GitHub even though it was changed there (repeatable)"},
				},
				Action: repoResyncGitHubAction,
			},
			{
				Name:      "pull-github",
				Usage:     "Bring GitHub's branches into GitStack (fast-forward only; --force <branch> keeps GitHub's version of a branch the two sides disagree on)",
				ArgsUsage: "[<ns>/<name>]",
				Flags: []cli.Flag{
					&cli.StringSliceFlag{Name: "force", Usage: "branch to set to GitHub's version even though the two sides differ (repeatable; never the default branch, or one with open reviews)"},
					&cli.BoolFlag{Name: "dry-run", Usage: "show what would change; change nothing"},
					&cli.BoolFlag{Name: "accept-owner-files", Usage: "let the default branch take GitHub commits that change .gitstack/policy.toml or policy.star (repo owners only)"},
					&cli.BoolFlag{Name: "tags", Usage: "also create every tag GitHub has and GitStack lacks; a tag the two sides disagree on stays as GitStack has it"},
				},
				Action: repoPullGitHubAction,
			},
			{
				Name:      "mirror-status",
				Usage:     "Show per-branch GitHub mirror health, checked against GitHub's live branches",
				ArgsUsage: "[<ns>/<name>]",
				Action:    repoMirrorStatusAction,
			},
			{
				Name:  "import",
				Usage: "Import a repository from another forge",
				Commands: []*cli.Command{
					{
						Name:      "github",
						Usage:     "Import a GitHub repository into GitStack",
						ArgsUsage: "<owner>/<repo>",
						Action:    repoImportGitHubAction,
					},
				},
			},
		},
	}
	cmd.Commands = append(cmd.Commands, repoReadCommands()...)
	cmd.Commands = append(cmd.Commands, repoGetCommand(), repoCommitCommand(), repoRewriteHistoryCommand())
	return cmd
}

func cloneCommand() *cli.Command {
	return &cli.Command{
		Name:      "clone",
		Usage:     "Clone an existing repository",
		ArgsUsage: "<ns>/<name> | <url> [dir]",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "partial", Usage: "skip old file versions; each downloads the first time a command needs it"},
			&cli.StringSliceFlag{Name: "sparse", Usage: "check out only this folder (repeatable); implies --partial, so other folders are not downloaded"},
		},
		Action: cloneAction,
	}
}

func initCommand() *cli.Command {
	return &cli.Command{
		Name:      "init",
		Usage:     "Initialize a directory as a new GitStack repository",
		ArgsUsage: "[dir]",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "repo", Usage: "GitStack repo name (default: directory basename)"},
			&cli.StringFlag{Name: "branch", Usage: "branch to check out after init", Value: "main"},
			&cli.BoolFlag{Name: "github", Usage: "Also create and mirror a GitHub repository"},
			&cli.StringFlag{Name: "github-owner", Usage: "GitHub user or org for --github (default: your GitHub login)"},
			&cli.StringFlag{Name: "visibility", Usage: "private|public for --github"},
		},
		Action: initAction,
	}
}

func repoCreateAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() < 1 {
		return fmt.Errorf("usage: gs repo create <ns>/<name> | <name>")
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	handle, err := fetchMyHandle(ctx, cfg)
	if err != nil {
		return err
	}
	ns, name, err := repocreate.ParseRepoArg(c.Args().First(), handle)
	if err != nil {
		return err
	}
	visibility := c.String("visibility")
	if visibility != "" && visibility != "private" && visibility != "public" {
		return fmt.Errorf("--visibility must be private or public")
	}
	var cloneURL string
	if c.Bool("github") {
		if c.Bool("seed") {
			return fmt.Errorf("--seed is only supported for GitStack-hosted repositories")
		}
		if visibility == "" {
			visibility = "private"
		}
		var res repocreate.GitHubBackedResult
		res, err = repocreate.RunGitHubBacked(ctx, cfg, repocreate.GitHubBackedOptions{
			Namespace:   ns,
			Name:        name,
			GitHubOwner: c.String("github-owner"),
			Visibility:  visibility,
			FirstReview: c.Int("first-review"),
		})
		cloneURL = res.CloneURL
		printServerWarnings(os.Stderr, res.Warnings)
	} else {
		cloneURL, err = repocreate.RunWithOptions(ctx, cfg, repocreate.Options{
			Namespace:   ns,
			Name:        name,
			Seed:        c.Bool("seed"),
			Visibility:  visibility,
			FirstReview: c.Int("first-review"),
		})
	}
	if err != nil {
		return err
	}
	fmt.Println(render.SafeLine(cloneURL))
	if c.Bool("clone") {
		// The server names the URL; git gets only one on the server's host.
		if err := serverurl.CheckClone(cfg.Server, cloneURL); err != nil {
			return err
		}
		return cloneCreatedRepo(ctx, cloneURL, name, maybeHydrateManifest)
	}
	return nil
}

// cloneCreatedRepo clones a freshly created repository into ./<dir> and
// hydrates the local stack manifest, the same follow-up `gs clone` does.
// hydrate is maybeHydrateManifest in production; it is a parameter so
// tests can observe the call without a server.
func cloneCreatedRepo(ctx context.Context, cloneURL, dir string, hydrate func(context.Context, string) error) error {
	if err := clone.Run(ctx, cloneURL, dir); err != nil {
		return err
	}
	if hydrate != nil {
		return hydrate(ctx, dir)
	}
	return nil
}

func repoRestoreAction(ctx context.Context, c *cli.Command) error {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	wd, _ := os.Getwd()
	repo := c.String("repo")
	if repo == "" {
		repo = repoutil.InferRepoFromOrigin(wd)
	}
	if repo == "" {
		return fmt.Errorf("repo name required (--repo or run inside a clone with origin set)")
	}
	return reporestore.Run(ctx, cfg, reporestore.Options{
		Repo:    repo,
		Workdir: wd,
		Branch:  c.String("branch"),
		BaseRef: c.String("base"),
		Remote:  c.String("remote"),
		Out:     os.Stdout,
	})
}

func repoSeedAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() > 1 {
		return fmt.Errorf("usage: gs repo seed [<ns>/<name>]")
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	ns, name, err := resolveRepoTarget(ctx, c, cfg)
	if err != nil {
		return err
	}
	var repo struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := reviewclient.New(cfg).Do(ctx, "GET", "/repos/"+ns+"/"+name, nil, &repo); err != nil {
		return err
	}
	// The seed's refspecs and refs are built from the name.
	if repo.DefaultBranch != "" && stackref.ValidBranchName(repo.DefaultBranch) != nil {
		return fmt.Errorf("the server sent the default branch as %q, which is not a branch name", repo.DefaultBranch)
	}
	opts := reposeed.Options{
		Base: repo.DefaultBranch,
		URL:  clone.BuildCloneURL(cfg.Server, ns, name),
		Out:  os.Stdout,
	}
	// Inside a clone of this repo, seed through its origin so the current
	// branch can move onto the new commit.
	wd, _ := os.Getwd()
	if repoutil.InferRepoFromOrigin(wd) == ns+"/"+name {
		if top, err := exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "--show-toplevel").Output(); err == nil {
			opts.Workdir = strings.TrimSpace(string(top))
		}
	}
	return reposeed.Run(ctx, opts)
}

func repoImportGitHubAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() < 1 {
		return fmt.Errorf("usage: gs repo import github <owner>/<repo>")
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	ghOwner, ghRepo, err := repoimport.ParseGitHubRepo(c.Args().First())
	if err != nil {
		return err
	}
	out, err := repoimport.Run(ctx, cfg, repoimport.Options{
		GitHubOwner: ghOwner,
		GitHubRepo:  ghRepo,
	})
	if err != nil {
		return err
	}
	fmt.Println(render.SafeLine(out.CloneURL))
	printServerWarnings(os.Stderr, out.Warnings)
	return nil
}

// printServerWarnings prints the warnings a create or import response
// carries, one "warning:" line each, on stderr so scripts reading the clone
// URL from stdout are unaffected.
func printServerWarnings(w io.Writer, warnings []string) {
	for _, warn := range warnings {
		fmt.Fprintf(w, "warning: %s\n", render.Safe(warn))
	}
}

// fetchMyHandle is the signed-in user's handle (GET /api/v1/me, or the
// token's user for a scoped token).
func fetchMyHandle(ctx context.Context, cfg *config.Config) (string, error) {
	me, err := reviewclient.New(cfg).Me(ctx)
	if err != nil {
		return "", err
	}
	return me.Handle, nil
}

func cloneAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() < 1 {
		return fmt.Errorf("usage: gs clone <ns>/<name> | <url> [dir]")
	}
	args := c.Args().Slice()
	first := args[0]
	var cfg *config.Config
	repoName := ""
	if !clone.IsPassThroughURL(first) {
		var err error
		cfg, err = loadServerConfig(ctx)
		if err != nil {
			return err
		}
		if ns, name, err := repocreate.ParseRepoArg(first, ""); err == nil {
			repoName = ns + "/" + name
			args[0] = clone.BuildCloneURL(cfg.Server, ns, name)
		} else {
			handle, err := fetchMyHandle(ctx, cfg)
			if err != nil {
				return err
			}
			ns, name, err := repocreate.ParseRepoArg(first, handle)
			if err != nil {
				return err
			}
			repoName = ns + "/" + name
			args[0] = clone.BuildCloneURL(cfg.Server, ns, name)
		}
	}
	if len(args) > 2 {
		return fmt.Errorf("usage: gs clone <ns>/<name> | <url> [dir]")
	}
	dir := ""
	if len(args) == 2 {
		dir = args[1]
	}
	opts := clone.Options{Partial: c.Bool("partial"), Sparse: c.StringSlice("sparse")}
	if err := clone.RunWith(ctx, opts, args[0], dir); err != nil {
		return err
	}
	// The clone keeps talking to the server it came from: pin it to the
	// profile that signs in there.
	if wd := clone.WorkdirForArgs(args...); wd != "" {
		if name, pinned, err := config.PinClone(wd); err != nil {
			fmt.Fprintf(os.Stderr, "gs: %s\n", render.Safe(err.Error()))
		} else if pinned {
			fmt.Fprintf(os.Stdout, "pinned the clone to profile %s\n", name)
		}
	}
	if cfg != nil && repoName != "" {
		if wd := clone.WorkdirForArgs(args...); wd != "" {
			// A caller without write on a public repo is a lane
			// contributor: their stacks go to their own lane.
			if contributor, err := ensureContributorClone(ctx, reviewclient.New(cfg), wd, repoName); err != nil {
				fmt.Fprintf(os.Stderr, "gs: could not read your permission on %s (%s); if you cannot write it, run gs submit later to set up your lane\n", repoName, render.Safe(err.Error()))
			} else if contributor {
				fmt.Fprintf(os.Stdout, "you can't write %s, so your stacks go to your own lane; gs submit sends them for review\n", repoName)
			}
			return maybeHydrateManifest(ctx, wd)
		}
	}
	return nil
}

func initAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() > 1 {
		return fmt.Errorf("usage: gs init [dir] [--repo <ns>/<name> | <name>]")
	}
	// gs init writes the folder before it asks the server anything.
	if err := requireServer(ctx); err != nil {
		return err
	}
	dir := "."
	if c.NArg() == 1 {
		dir = c.Args().First()
	}
	absDir, err := initrepo.PrepareWorkdir(ctx, dir)
	if err != nil {
		return err
	}
	branch := c.String("branch")
	if branch == "" {
		branch = "main"
	}
	if err := initrepo.ValidateBranch(ctx, absDir, branch); err != nil {
		return err
	}

	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return err
	}
	handle, err := fetchMyHandle(ctx, cfg)
	if err != nil {
		return err
	}
	repoArg := c.String("repo")
	if repoArg == "" {
		repoArg = filepath.Base(absDir)
	}
	ns, name, err := repocreate.ParseRepoArg(repoArg, handle)
	if err != nil {
		return err
	}
	cloneURL, err := createRepoForInit(ctx, cfg, ns, name,
		c.Bool("github"), c.String("github-owner"), c.String("visibility"))
	if err != nil {
		return err
	}
	if err := initrepo.Run(ctx, initrepo.Options{
		Workdir:  absDir,
		CloneURL: cloneURL,
		Branch:   branch,
		Out:      os.Stdout,
	}); err != nil {
		repo := ns + "/" + name
		if c.Bool("github") {
			return fmt.Errorf("%w\nnote: %s and its GitHub repository were already created; recover with: gs clone %s", err, repo, repo)
		}
		return fmt.Errorf("%w\nnote: %s was already created on the server; recover with: gs clone %s", err, repo, repo)
	}
	return nil
}

// createRepoForInit creates the server-side repo backing `gs init` and
// returns the clone URL to initialize the directory against. The GitHub
// path uses the clone URL the server returns; the plain path keeps the
// existing behavior of building the URL from the configured server
// address (ignoring the server's response body).
func createRepoForInit(ctx context.Context, cfg *config.Config, ns, name string, github bool, githubOwner, visibility string) (string, error) {
	if github {
		if visibility == "" {
			visibility = "private"
		}
		res, err := repocreate.RunGitHubBacked(ctx, cfg, repocreate.GitHubBackedOptions{
			Namespace:   ns,
			Name:        name,
			GitHubOwner: githubOwner,
			Visibility:  visibility,
		})
		if err != nil {
			return "", err
		}
		printServerWarnings(os.Stderr, res.Warnings)
		// gs init makes this URL the new clone's origin.
		if err := serverurl.CheckClone(cfg.Server, res.CloneURL); err != nil {
			return "", err
		}
		return res.CloneURL, nil
	}
	if _, err := repocreate.Run(ctx, cfg, ns, name); err != nil {
		return "", err
	}
	return clone.BuildCloneURL(cfg.Server, ns, name), nil
}
