package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/repocreate"
	"github.com/alethi-dev/gitstack/internal/gs/reporead"
)

// The `gs repo` read commands: look at a repo's files, history and diffs
// over the API, with no clone. Each takes the repo as its first argument.

func repoReadCommands() []*cli.Command {
	return []*cli.Command{
		{
			Name:      "cat",
			Usage:     "Print a file from a repo, without a clone",
			ArgsUsage: "<ns>/<name> <rev>:<path>",
			Action:    repoCatAction,
		},
		{
			Name:      "ls",
			Usage:     "List a folder in a repo, without a clone",
			ArgsUsage: "<ns>/<name> <rev>[:<path>]",
			Action:    repoLsAction,
		},
		{
			Name:      "search",
			Usage:     "Search a repo's code, without a clone",
			ArgsUsage: "<ns>/<name> <query>",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "rev", Usage: "branch, tag or commit to search (default: the default branch)"},
				&cli.BoolFlag{Name: "case", Usage: "match case"},
				&cli.BoolFlag{Name: "word", Usage: "match whole words only"},
				&cli.BoolFlag{Name: "regex", Usage: "treat the query as an RE2 regular expression"},
				&cli.StringSliceFlag{Name: "path", Usage: "only search files matching this glob (repeatable)"},
				&cli.IntFlag{Name: "limit", Usage: "most matching lines to return (server default 500, at most 2000)"},
			},
			Action: repoSearchAction,
		},
		{
			Name:      "symbols",
			Usage:     "Find functions, types, constants and variables by name, without a clone",
			ArgsUsage: "<ns>/<name> <query>",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "rev", Usage: "branch, tag or commit (default: the default branch)"},
				&cli.IntFlag{Name: "limit", Usage: "most symbols to return (server default 10, at most 100)"},
			},
			Action: repoSymbolsAction,
		},
		{
			Name:      "refs",
			Usage:     "Show where a name is defined and used, without a clone",
			ArgsUsage: "<ns>/<name> <identifier>",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "rev", Usage: "branch, tag or commit (default: the default branch)"},
				&cli.StringFlag{Name: "from", Usage: "file the name is used in; ranks nearby results first"},
				&cli.IntFlag{Name: "line", Usage: "line in --from where the name is used, to resolve it there"},
			},
			Action: repoRefsAction,
		},
		{
			Name:      "log",
			Usage:     "Show a repo's history, without a clone",
			ArgsUsage: "<ns>/<name> [<rev> [[--] <path>]]",
			Flags: []cli.Flag{
				&cli.IntFlag{Name: "limit", Aliases: []string{"n"}, Usage: "most commits to show (server default 50, at most 500)"},
			},
			Action: repoLogAction,
		},
		{
			Name:      "diff",
			Usage:     "Show what one branch or commit changes relative to another, without a clone",
			ArgsUsage: "<ns>/<name> <base>...<head> [[--] <path>]",
			Flags: []cli.Flag{
				&cli.BoolFlag{Name: "stat", Usage: "list the changed files with line counts instead of the diff"},
				&cli.BoolFlag{Name: "name-only", Usage: "list only the changed files' paths"},
			},
			Action: repoDiffAction,
		},
	}
}

// repoReadClient builds the read client for the repo named by the first
// argument, checking the command got between minArgs and maxArgs
// arguments (the repo included).
func repoReadClient(ctx context.Context, c *cli.Command, minArgs, maxArgs int) (*reporead.Client, []string, error) {
	client, _, args, err := repoClient(ctx, c, minArgs, maxArgs)
	return client, args, err
}

// repoClient is repoReadClient that also returns the loaded config, for
// the commands that write (gs repo get, gs repo commit).
func repoClient(ctx context.Context, c *cli.Command, minArgs, maxArgs int) (*reporead.Client, *config.Config, []string, error) {
	args := c.Args().Slice()
	if len(args) < minArgs || (maxArgs >= 0 && len(args) > maxArgs) {
		return nil, nil, nil, fmt.Errorf("usage: gs repo %s %s", c.Name, c.ArgsUsage)
	}
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	ns, name, err := repocreate.ParseRepoArg(args[0], "")
	if err != nil && !strings.Contains(args[0], "/") {
		var handle string
		if handle, err = fetchMyHandle(ctx, cfg); err == nil {
			ns, name, err = repocreate.ParseRepoArg(args[0], handle)
		}
	}
	if err != nil {
		return nil, nil, nil, err
	}
	return reporead.New(cfg, ns, name), cfg, args[1:], nil
}

// printReadJSON prints v as indented JSON when the command runs with
// --json, and reports whether it did.
func printReadJSON(c *cli.Command, v any) (bool, error) {
	if !newRenderer(c, os.Stdout).JSON() {
		return false, nil
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return true, enc.Encode(v)
}

// catJSON is `gs repo cat --json`: the file as a string, base64 when it
// is not UTF-8 text.
type catJSON struct {
	Repo     string `json:"repo"`
	Rev      string `json:"rev"`
	Path     string `json:"path"`
	Size     int    `json:"size"`
	Encoding string `json:"encoding"`
	Content  string `json:"content"`
}

func repoCatAction(ctx context.Context, c *cli.Command) error {
	client, args, err := repoReadClient(ctx, c, 2, 2)
	if err != nil {
		return err
	}
	rev, path, err := reporead.ParseRevPath(args[0])
	if err != nil {
		return err
	}
	if path == "" {
		return fmt.Errorf("%q names no file; use <rev>:<path> (or gs repo ls to list a folder)", args[0])
	}
	body, err := client.Cat(ctx, rev, path)
	if err != nil {
		return err
	}
	out := catJSON{Repo: client.Namespace + "/" + client.Name, Rev: rev, Path: path, Size: len(body), Encoding: "utf-8", Content: string(body)}
	if !utf8.Valid(body) {
		out.Encoding, out.Content = "base64", base64.StdEncoding.EncodeToString(body)
	}
	if done, err := printReadJSON(c, out); done || err != nil {
		return err
	}
	_, err = os.Stdout.Write(body)
	return err
}

func repoLsAction(ctx context.Context, c *cli.Command) error {
	client, args, err := repoReadClient(ctx, c, 2, 2)
	if err != nil {
		return err
	}
	rev, path, err := reporead.ParseRevPath(args[0])
	if err != nil {
		return err
	}
	tree, err := client.Ls(ctx, rev, path)
	if err != nil {
		return err
	}
	if done, err := printReadJSON(c, tree); done || err != nil {
		return err
	}
	reporead.PrintTree(newRenderer(c, os.Stdout), tree)
	return nil
}

func repoSearchAction(ctx context.Context, c *cli.Command) error {
	client, args, err := repoReadClient(ctx, c, 2, 2)
	if err != nil {
		return err
	}
	res, err := client.Search(ctx, reporead.SearchOptions{
		Query:         args[0],
		Rev:           c.String("rev"),
		CaseSensitive: c.Bool("case"),
		WholeWord:     c.Bool("word"),
		Regex:         c.Bool("regex"),
		Paths:         c.StringSlice("path"),
		Limit:         int(c.Int("limit")),
	})
	if err != nil {
		return err
	}
	if done, err := printReadJSON(c, res); done || err != nil {
		return err
	}
	reporead.PrintSearch(newRenderer(c, os.Stdout), os.Stderr, res)
	return nil
}

func repoSymbolsAction(ctx context.Context, c *cli.Command) error {
	client, args, err := repoReadClient(ctx, c, 2, 2)
	if err != nil {
		return err
	}
	res, err := client.Symbols(ctx, args[0], c.String("rev"), int(c.Int("limit")))
	if err != nil {
		return err
	}
	if done, err := printReadJSON(c, res); done || err != nil {
		return err
	}
	reporead.PrintSymbols(newRenderer(c, os.Stdout), os.Stderr, res)
	return nil
}

func repoRefsAction(ctx context.Context, c *cli.Command) error {
	client, args, err := repoReadClient(ctx, c, 2, 2)
	if err != nil {
		return err
	}
	if c.Int("line") > 0 && c.String("from") == "" {
		return fmt.Errorf("--line needs --from, the file the line is in")
	}
	res, err := client.References(ctx, reporead.RefsOptions{
		Name: args[0], Rev: c.String("rev"), From: c.String("from"), Line: int(c.Int("line")),
	})
	if err != nil {
		return err
	}
	if done, err := printReadJSON(c, res); done || err != nil {
		return err
	}
	reporead.PrintRefs(newRenderer(c, os.Stdout), os.Stderr, res)
	return nil
}

func repoLogAction(ctx context.Context, c *cli.Command) error {
	client, args, err := repoReadClient(ctx, c, 1, 3)
	if err != nil {
		return err
	}
	// urfave drops a "--", so <rev> <path> and <rev> -- <path> read alike.
	var rev, path string
	if len(args) > 0 {
		rev = args[0]
	}
	if len(args) > 1 {
		path = strings.Trim(args[1], "/")
	}
	l, err := client.Log(ctx, rev, path, int(c.Int("limit")))
	if err != nil {
		return err
	}
	if done, err := printReadJSON(c, l); done || err != nil {
		return err
	}
	reporead.PrintLog(newRenderer(c, os.Stdout), os.Stderr, l)
	return nil
}

func repoDiffAction(ctx context.Context, c *cli.Command) error {
	client, args, err := repoReadClient(ctx, c, 2, 3)
	if err != nil {
		return err
	}
	spec := args[0]
	if err := reporead.CheckCompareSpec(spec); err != nil {
		return err
	}
	var path string
	if len(args) > 1 {
		path = strings.Trim(args[1], "/")
	}
	listOnly := c.Bool("stat") || c.Bool("name-only")
	cmp, err := client.Compare(ctx, spec, path, !listOnly)
	if err != nil {
		return err
	}
	if done, err := printReadJSON(c, cmp); done || err != nil {
		return err
	}
	r := newRenderer(c, os.Stdout)
	switch {
	case c.Bool("name-only"):
		reporead.PrintNames(r, cmp)
	case c.Bool("stat"):
		reporead.PrintDiffStat(r, cmp)
	default:
		repo := client.Namespace + "/" + client.Name
		reporead.PrintDiff(r, os.Stderr, cmp, func(p string) string {
			return fmt.Sprintf("gs repo diff %s %s -- %s", repo, spec, p)
		})
	}
	return nil
}
