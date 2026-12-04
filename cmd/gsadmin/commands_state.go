package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gsadmin/adminclient"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
)

func reposCommand() *cli.Command {
	return &cli.Command{
		Name:   "repos",
		Usage:  "List all repos and their state",
		Action: runRepos,
	}
}

func repoCommand() *cli.Command {
	return &cli.Command{
		Name:  "repo",
		Usage: "Inspect or manage a repo",
		Commands: []*cli.Command{
			{Name: "show", Usage: "Show repo detail", ArgsUsage: "<ns>/<name>", Action: runRepo},
			deleteRepoCommand(),
			visibilityCommand(),
			renameRepoCommand(),
			archiveRepoCommand(true),
			archiveRepoCommand(false),
			githubLinkCommand(),
			restoreMainCommand(),
			pullCommand(),
			mirrorRetryCommand(),
			resyncCommand(),
			reviewAuditCommand(),
			pruneInvalidReviewsCommand(),
		},
	}
}

func statusCommand() *cli.Command {
	return &cli.Command{
		Name:   "status",
		Usage:  "Show server/gitstack state",
		Action: runStatus,
	}
}

func usersCommand() *cli.Command {
	return &cli.Command{
		Name:   "users",
		Usage:  "List all users",
		Action: runUsers,
	}
}

func userCommand() *cli.Command {
	return &cli.Command{
		Name:  "user",
		Usage: "Inspect or manage a user",
		Commands: []*cli.Command{
			{Name: "show", Usage: "Show user detail", ArgsUsage: "<handle>", Action: runUser},
			setAdminCommand(),
			unsetAdminCommand(),
			setInviteQuotaCommand(),
			userInvitesCommand(),
			disableUserCommand(),
			enableUserCommand(),
			logoutUserCommand(),
			deleteUserCommand(),
		},
	}
}

func runStatus(ctx context.Context, c *cli.Command) error {
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	st, err := cl.Status(ctx)
	if err != nil {
		return err
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, st)
	}
	renderStatus(w, st)
	return nil
}

func runRepos(ctx context.Context, c *cli.Command) error {
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	repos, err := cl.Repos(ctx)
	if err != nil {
		return err
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, repos)
	}
	renderRepos(w, repos)
	return nil
}

func runRepo(ctx context.Context, c *cli.Command) error {
	ns, name, err := splitRepoArg(c.Args().First())
	if err != nil {
		return err
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	rep, err := cl.Repo(ctx, ns, name)
	if err != nil {
		return err
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, rep)
	}
	renderRepoDetail(w, rep)
	return nil
}

func runUsers(ctx context.Context, c *cli.Command) error {
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	users, err := cl.Users(ctx)
	if err != nil {
		return err
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, users)
	}
	renderUsers(w, users)
	return nil
}

func runUser(ctx context.Context, c *cli.Command) error {
	handle := strings.TrimSpace(c.Args().First())
	if handle == "" {
		return fmt.Errorf("usage: gsadmin user <handle>")
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	rep, err := cl.User(ctx, handle)
	if err != nil {
		return err
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, rep)
	}
	renderUserDetail(w, rep)
	return nil
}

// --- rendering ---

func renderStatus(w io.Writer, st *adminclient.StatusResponse) {
	fmt.Fprintf(w, "version: %s   uptime: %s\n", st.Version, humanDuration(st.UptimeSeconds))
	fmt.Fprintf(w, "repos:   %d\n", st.Repos)
	fmt.Fprintf(w, "users:   %d (%d admin)\n", st.Users, st.Admins)
	fmt.Fprintf(w, "sessions:%d\n", st.Sessions)
	fmt.Fprintf(w, "db:      %s (%s)\n", st.DB, humanBytes(st.DBSizeBytes))
}

func renderRepos(w io.Writer, repos []adminstate.RepoSummary) {
	if len(repos) == 0 {
		fmt.Fprintln(w, "no repos")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "REPO\tOWNER\tVIS\tBRANCH\tCOLLABS\tMIRROR\tCREATED")
	for _, r := range repos {
		fmt.Fprintf(tw, "%s/%s\t%s\t%s\t%s\t%d\t%s\t%s\n",
			r.Namespace, r.Name, r.Owner, r.Visibility, r.DefaultBranch, r.Collaborators, r.GHMirror, shortDate(r.CreatedAt))
	}
	tw.Flush()
}

func renderRepoDetail(w io.Writer, r *adminstate.RepoReport) {
	fmt.Fprintf(w, "%s/%s\n", r.Namespace, r.Name)
	fmt.Fprintf(w, "  owner:       %s\n", r.Owner)
	fmt.Fprintf(w, "  visibility:  %s\n", r.Visibility)
	fmt.Fprintf(w, "  default:     %s\n", r.DefaultBranch)
	fmt.Fprintf(w, "  disk:        %s\n", humanBytes(r.DiskBytes))
	if r.GitHub.Slug != "" || r.GitHub.MirrorEnabled {
		fmt.Fprintf(w, "  github:      %s  mirror=%s\n", orDash(r.GitHub.Slug), r.GHMirror)
		if r.GitHub.LastMirrorErr != "" {
			fmt.Fprintf(w, "    mirror error: %s\n", r.GitHub.LastMirrorErr)
		}
		fmt.Fprintf(w, "    open issues: %d\n", r.GitHub.OpenIssueCount)
	}
	fmt.Fprintf(w, "  collaborators (%d):\n", len(r.CollaboratorList))
	for _, c := range r.CollaboratorList {
		fmt.Fprintf(w, "    %s\t%s\n", c.Handle, c.Role)
	}
	fmt.Fprintf(w, "  reviews:     %d open, %d landed, %d abandoned\n", r.Reviews.Open, r.Reviews.Landed, r.Reviews.Abandoned)
	for _, rv := range r.Reviews.OpenList {
		flag := ""
		if rv.NeedsRebase {
			flag = "  needs-rebase"
		}
		fmt.Fprintf(w, "    %s  %s  (%s)%s\n", rv.ReviewID, rv.Title, rv.Author, flag)
	}
}

func renderPullReport(w io.Writer, rep *adminstate.RepoPullReport) {
	if rep == nil || len(rep.Actions) == 0 {
		fmt.Fprintln(w, "no branches")
		return
	}
	if rep.DryRun {
		fmt.Fprintln(w, "(dry-run: no refs changed)")
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "BRANCH\tACTION\tLOCAL\tGITHUB")
	for _, a := range rep.Actions {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", a.Branch, a.Action, shortSHA(a.Local), shortSHA(a.GitHub))
	}
	tw.Flush()
}

func shortSHA(s string) string {
	if strings.HasPrefix(s, "v") {
		return s // a record version where the records are not git refs (v<n>)
	}
	if len(s) >= 7 {
		return s[:7]
	}
	return orDash(s)
}

func renderUsers(w io.Writer, users []adminstate.UserSummary) {
	if len(users) == 0 {
		fmt.Fprintln(w, "no users")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "HANDLE\tEMAIL\tADMIN\tDEVICES\tSESSIONS\tCREATED")
	for _, u := range users {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%s\n",
			u.Handle, orDash(u.Email), yesNo(u.IsAdmin), u.Devices, u.Sessions, shortDate(u.CreatedAt))
	}
	tw.Flush()
}

func renderUserDetail(w io.Writer, u *adminstate.UserReport) {
	fmt.Fprintf(w, "%s\n", u.Handle)
	fmt.Fprintf(w, "  ulid:     %s\n", u.ULID)
	fmt.Fprintf(w, "  email:    %s\n", orDash(u.Email))
	fmt.Fprintf(w, "  admin:    %s\n", yesNo(u.IsAdmin))
	fmt.Fprintf(w, "  plan:     %s\n", orDash(u.Tier))
	fmt.Fprintf(w, "  created:  %s\n", shortDate(u.CreatedAt))
	fmt.Fprintf(w, "  sessions: %d\n", u.Sessions)
	fmt.Fprintf(w, "  devices (%d):\n", len(u.DeviceList))
	for _, d := range u.DeviceList {
		fmt.Fprintf(w, "    %s\tlast-seen %s\t%s\n", orDash(d.Name), shortDate(d.LastSeenAt), orDash(d.LastSeenIP))
	}
}

// --- helpers ---

// outWriter is where a command prints: the root command's writer, or
// stdout, through safeWriter (sanitize.go), since what gsadmin prints
// comes from the server.
func outWriter(c *cli.Command) io.Writer {
	if w := c.Root().Writer; w != nil {
		return &safeWriter{w: w}
	}
	return &safeWriter{w: os.Stdout}
}

func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// splitRepoArg parses "<ns>/<name>" from a positional argument.
func splitRepoArg(arg string) (ns, name string, err error) {
	arg = strings.TrimSpace(arg)
	parts := strings.SplitN(arg, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("usage: gsadmin repo <namespace>/<name>")
	}
	return parts[0], parts[1], nil
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

func humanDuration(seconds int64) string {
	return (time.Duration(seconds) * time.Second).Truncate(time.Second).String()
}

// shortDate trims an RFC3339 timestamp to its date for table display.
func shortDate(ts string) string {
	if len(ts) >= 10 && ts[4] == '-' {
		return ts[:10]
	}
	return orDash(ts)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
