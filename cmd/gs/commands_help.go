package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/protocol"
)

func versionCommand() *cli.Command {
	return &cli.Command{
		Name:   "version",
		Usage:  "Print version and build metadata",
		Action: versionAction,
	}
}

func helpCommand() *cli.Command {
	return &cli.Command{
		Name:      "help",
		Usage:     "Show help or a GitStack help topic",
		ArgsUsage: "[command|workflow|refs]",
		Commands: []*cli.Command{
			{
				Name:   "workflow",
				Usage:  "Show the everyday stacked review workflow",
				Action: helpWorkflowAction,
			},
			{
				Name:   "refs",
				Usage:  "Show review, commit, and thread reference syntax",
				Action: helpRefsAction,
			},
		},
		Action: helpAction,
	}
}

func versionAction(ctx context.Context, c *cli.Command) error {
	w := c.Root().Writer
	if w == nil {
		w = os.Stdout
	}
	_, err := fmt.Fprintf(w, "gs %s\ncommit: %s\nbuilt: %s\nbuilt-by: %s\ngo: %s\nplatform: %s\n%s\n",
		buildinfo.Version,
		buildinfo.Commit,
		buildinfo.Date,
		buildinfo.BuiltBy,
		buildinfo.GoVersion(),
		buildinfo.Platform(),
		serverVersionLine(ctx),
	)
	return err
}

// serverVersionTimeout bounds gs version's server probe, so the command
// stays instant offline.
const serverVersionTimeout = 2 * time.Second

// serverVersionLine names the configured server and the build it runs, read
// from the X-GS-Server-Version header of its public health endpoint:
// "server: gitstack.sh build 0.10.1+2026.11.01.01ad601". Never an error: with no
// login it says "server: not configured", and a server that cannot be
// reached in time is "server: unreachable", so gs version always exits 0.
func serverVersionLine(ctx context.Context) string {
	cfg, err := config.Load()
	if err != nil || cfg.Server == "" {
		return "server: not configured"
	}
	host := cfg.Server
	if u, err := url.Parse(cfg.Server); err == nil && u.Host != "" {
		host = u.Host
	}
	ctx, cancel := context.WithTimeout(ctx, serverVersionTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(cfg.Server, "/")+"/api/v1/health", nil)
	if err != nil {
		return "server: unreachable"
	}
	res, err := gshttp.Client().Do(req)
	var outdated *gshttp.OutdatedError
	if errors.As(err, &outdated) {
		// The server refuses this gs; say so rather than "unreachable".
		build := outdated.ServerVersion
		if build == "" {
			build = "unknown"
		}
		need := "a newer gs"
		if outdated.MinVersion != "" {
			need = "gs " + outdated.MinVersion + " or newer"
		}
		return "server: " + host + " build " + build + " (needs " + need + ")"
	}
	if err != nil {
		return "server: unreachable"
	}
	res.Body.Close()
	build := gshttp.HeaderVersion(res.Header, protocol.HeaderServer)
	if build == "" {
		build = "unknown"
	}
	line := "server: " + host + " build " + build
	if build != "unknown" && protocol.Compare(build, buildinfo.MinServer) < 0 {
		line += " (below " + buildinfo.MinServer + ", the oldest this gs works with)"
	}
	return line
}

func commandWriter(c *cli.Command) io.Writer {
	if c.Root().Writer != nil {
		return c.Root().Writer
	}
	return os.Stdout
}

func helpAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() == 0 {
		return cli.ShowRootCommandHelp(c.Root())
	}
	switch c.Args().First() {
	case "workflow":
		return helpWorkflowAction(ctx, c)
	case "refs":
		return helpRefsAction(ctx, c)
	}
	return cli.ShowCommandHelp(ctx, c.Root(), c.Args().First())
}

func helpWorkflowAction(_ context.Context, c *cli.Command) error {
	_, err := io.WriteString(commandWriter(c), `GitStack workflow

1. Create or switch to a branch:
   gs switch -c feature

2. Commit normally:
   gs add <files>
   gs commit -m "small change"

3. Carve reviews from uncovered commits (pushes automatically;
   --no-push defers to a manual gs push):
   gs stack --commits
   gs review create c1..c3 -t "review title"
   gs review create --last 1 -t "next slice"

4. Push later edits:
   gs push

5. Read and respond (review ids are the global R<n> shown by gs stack):
   gs review show
   gs review comments --unresolved
   gs checkout R48
   gs amend -m "address feedback" --resolves <thread-prefix>
   gs push
   gs review reply R48 <thread-prefix> -m "done"

6. Submit and clean up:
   gs submit
   gs submit --stack
   gs cleanup
   gs cleanup <branch>   (clean a landed branch from anywhere)
`)
	return err
}

func helpRefsAction(_ context.Context, c *cli.Command) error {
	_, err := io.WriteString(commandWriter(c), `GitStack refs

R<n>       Review id, allocated by the server and GLOBAL to the repo — never
           a position in your stack. Copy the exact id from gs stack.
           Lowercase is accepted (r48 == R48). Example: R48.
c<n>       The nth commit on the branch after its merge-base, covered or uncovered,
           as shown by gs stack --commits. Example: c3.
range      A..B covers the commits after A up through B. A bare endpoint
           (c3, a sha, HEAD~1) covers just that one commit; use c3..HEAD
           for everything after c3 through the branch tip.
<thread>   Unique short prefix of a thread ULID from gs review comments.
top        Top of the current stack. Example: gs checkout top.
branch     Any local or remote branch name accepted by git checkout.
sha        Any commit SHA or git revision such as HEAD~2.

Common examples:
  gs checkout R48
  gs review create c2..c4 -t "slice title"
  gs review comments --unresolved
  gs commit -m "fix" --resolves 01H3
  gs review reply R48 01H3 -m "done"
`)
	return err
}
