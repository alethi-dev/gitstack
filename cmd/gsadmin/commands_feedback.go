package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/urfave/cli/v3"
	"golang.org/x/term"

	"github.com/alethi-dev/gitstack/internal/gsadmin/adminclient"
)

func feedbackCommand() *cli.Command {
	return &cli.Command{
		Name:  "feedback",
		Usage: "Query and manage feature requests and bug reports",
		Commands: []*cli.Command{
			feedbackListCommand(),
			feedbackShowCommand(),
			feedbackRespondCommand(),
			feedbackResolveCommand(),
			feedbackReopenCommand(),
			feedbackArchiveCommand(),
			feedbackRestoreCommand(),
			feedbackDeleteCommand(),
		},
	}
}

func feedbackListCommand() *cli.Command {
	return &cli.Command{
		Name:  "list",
		Usage: "List all feedback and bug reports",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "kind", Usage: "filter to feature or bug"},
			&cli.BoolFlag{Name: "archived", Usage: "list archived items instead of active"},
		},
		Action: runFeedbackList,
	}
}

func feedbackShowCommand() *cli.Command {
	return &cli.Command{
		Name:      "show",
		Usage:     "Show one feedback item",
		ArgsUsage: "<feedback-id>",
		Action:    runFeedbackShow,
	}
}

func feedbackRespondCommand() *cli.Command {
	return &cli.Command{
		Name:      "respond",
		Usage:     "Create or replace the visible GitStack response",
		ArgsUsage: "<feedback-id>",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "message", Aliases: []string{"m"}, Usage: "response text"},
			&cli.StringFlag{Name: "file", Aliases: []string{"F"}, Usage: "read response text from file, or '-' for stdin"},
		},
		Action: runFeedbackRespond,
	}
}

func feedbackResolveCommand() *cli.Command {
	return &cli.Command{
		Name:      "resolve",
		Usage:     "Mark a feedback item resolved",
		ArgsUsage: "<feedback-id>",
		Action:    runFeedbackResolve,
	}
}

func feedbackReopenCommand() *cli.Command {
	return &cli.Command{
		Name:      "reopen",
		Usage:     "Reopen a resolved feedback item",
		ArgsUsage: "<feedback-id>",
		Action:    runFeedbackReopen,
	}
}

func feedbackArchiveCommand() *cli.Command {
	return &cli.Command{
		Name:      "archive",
		Usage:     "Archive a feedback item (recoverable; hides it from the active list)",
		ArgsUsage: "<feedback-id>",
		Action:    runFeedbackArchive,
	}
}

func feedbackRestoreCommand() *cli.Command {
	return &cli.Command{
		Name:      "restore",
		Usage:     "Restore a previously archived feedback item to the active list",
		ArgsUsage: "<feedback-id>",
		Action:    runFeedbackRestore,
	}
}

func feedbackDeleteCommand() *cli.Command {
	return &cli.Command{
		Name:      "delete",
		Usage:     "Permanently delete a feedback item (destructive and irreversible; use archive to hide it recoverably)",
		ArgsUsage: "<feedback-id>",
		Flags:     []cli.Flag{&cli.StringFlag{Name: "yes", Usage: "confirm by repeating the feedback id (non-interactive)"}},
		Action:    runFeedbackDelete,
	}
}

func runFeedbackList(ctx context.Context, c *cli.Command) error {
	kind, err := normalizeFeedbackKindFlag(c.String("kind"))
	if err != nil {
		return err
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	items, err := fetchAllFeedback(ctx, cl, kind, c.Bool("archived"))
	if err != nil {
		return err
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, items)
	}
	renderFeedbackList(w, items)
	return nil
}

func runFeedbackShow(ctx context.Context, c *cli.Command) error {
	id := strings.TrimSpace(c.Args().First())
	if id == "" {
		return fmt.Errorf("usage: gsadmin feedback show <feedback-id>")
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	item, err := cl.FeedbackItem(ctx, id)
	if err != nil {
		return err
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, item)
	}
	renderFeedbackDetail(w, item)
	return nil
}

func runFeedbackRespond(ctx context.Context, c *cli.Command) error {
	id := strings.TrimSpace(c.Args().First())
	if id == "" {
		return fmt.Errorf("usage: gsadmin feedback respond <feedback-id> --message <text>")
	}
	response, err := responseFromFlags(c)
	if err != nil {
		return err
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	item, err := cl.RespondFeedback(ctx, id, response)
	if err != nil {
		return err
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, item)
	}
	okf(c, "responded to feedback %s", id)
	return nil
}

func runFeedbackResolve(ctx context.Context, c *cli.Command) error {
	return runFeedbackSetStatus(ctx, c, "resolve", "resolved")
}

func runFeedbackReopen(ctx context.Context, c *cli.Command) error {
	return runFeedbackSetStatus(ctx, c, "reopen", "open")
}

// runFeedbackSetStatus backs the resolve/reopen subcommands: verb names the
// subcommand for the usage hint, status is the wire value ("resolved"/"open").
func runFeedbackSetStatus(ctx context.Context, c *cli.Command, verb, status string) error {
	id := strings.TrimSpace(c.Args().First())
	if id == "" {
		return fmt.Errorf("usage: gsadmin feedback %s <feedback-id>", verb)
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	item, err := cl.SetFeedbackStatus(ctx, id, status)
	if err != nil {
		return err
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, item)
	}
	okf(c, "feedback %s is now %s", id, status)
	return nil
}

func runFeedbackArchive(ctx context.Context, c *cli.Command) error {
	id := strings.TrimSpace(c.Args().First())
	if id == "" {
		return fmt.Errorf("usage: gsadmin feedback archive <feedback-id>")
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	if err := cl.ArchiveFeedback(ctx, id); err != nil {
		return err
	}
	okf(c, "archived feedback %s", id)
	return nil
}

func runFeedbackRestore(ctx context.Context, c *cli.Command) error {
	id := strings.TrimSpace(c.Args().First())
	if id == "" {
		return fmt.Errorf("usage: gsadmin feedback restore <feedback-id>")
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	if err := cl.RestoreFeedback(ctx, id); err != nil {
		return err
	}
	okf(c, "restored feedback %s", id)
	return nil
}

func runFeedbackDelete(ctx context.Context, c *cli.Command) error {
	id := strings.TrimSpace(c.Args().First())
	if id == "" {
		return fmt.Errorf("usage: gsadmin feedback delete <feedback-id>")
	}
	if err := confirmDestructive(c, id, "delete feedback"); err != nil {
		return err
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	if err := cl.DeleteFeedback(ctx, id); err != nil {
		return err
	}
	okf(c, "deleted feedback %s", id)
	return nil
}

func fetchAllFeedback(ctx context.Context, cl *adminclient.Client, kind string, archived bool) ([]adminclient.FeedbackItem, error) {
	const pageSize = 200
	var all []adminclient.FeedbackItem
	offset := 0
	for {
		resp, err := cl.Feedback(ctx, adminclient.FeedbackFilter{Kind: kind, Limit: pageSize, Offset: offset, Archived: archived})
		if err != nil {
			return nil, err
		}
		all = append(all, resp.Items...)
		if resp.NextOffset == nil {
			break
		}
		offset = *resp.NextOffset
	}
	return all, nil
}

func responseFromFlags(c *cli.Command) (string, error) {
	msg := c.String("message")
	file := c.String("file")
	if msg != "" && file != "" {
		return "", fmt.Errorf("use either --message or --file, not both")
	}
	if file != "" {
		var body []byte
		var err error
		if file == "-" {
			body, err = io.ReadAll(os.Stdin)
		} else {
			body, err = os.ReadFile(file)
		}
		if err != nil {
			return "", err
		}
		return string(body), nil
	}
	if msg != "" {
		return msg, nil
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		body, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", err
		}
		return string(body), nil
	}
	return "", fmt.Errorf("provide a response with --message, --file, or stdin")
}

func normalizeFeedbackKindFlag(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return "", nil
	case "feature", "features":
		return "feature", nil
	case "bug", "bugs":
		return "bug", nil
	default:
		return "", fmt.Errorf("--kind must be feature or bug")
	}
}

func renderFeedbackList(w io.Writer, items []adminclient.FeedbackItem) {
	if len(items) == 0 {
		fmt.Fprintln(w, "no feedback")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tKIND\tVISIBILITY\tSTATUS\tTITLE\tAUTHOR\tVOTES\tRESPONSE\tCREATED")
	for _, item := range items {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s\n",
			item.ID, item.Kind, orDash(item.Visibility), feedbackStatusLabel(item.Status), oneLine(item.Title, 48),
			feedbackUserLabel(item.Author), item.VoteCount, yesNo(item.Response != ""), shortDate(item.CreatedAt))
	}
	tw.Flush()
}

func renderFeedbackDetail(w io.Writer, item *adminclient.FeedbackDetail) {
	fmt.Fprintf(w, "%s\n", item.ID)
	fmt.Fprintf(w, "  kind:       %s\n", item.Kind)
	fmt.Fprintf(w, "  visibility: %s\n", orDash(item.Visibility))
	fmt.Fprintf(w, "  status:     %s\n", feedbackStatusLabel(item.Status))
	if item.ArchivedAt != "" {
		fmt.Fprintf(w, "  archived:   %s\n", item.ArchivedAt)
	}
	fmt.Fprintf(w, "  title:      %s\n", item.Title)
	fmt.Fprintf(w, "  author:     %s\n", feedbackUserLabel(item.Author))
	fmt.Fprintf(w, "  created:    %s\n", item.CreatedAt)
	if item.Page != "" {
		fmt.Fprintf(w, "  page:       %s\n", item.Page)
	}
	if item.HasScreenshot {
		fmt.Fprintf(w, "  screenshot: %s\n", orDash(item.ScreenshotURL))
	}
	if item.Visibility == "public" {
		fmt.Fprintf(w, "  votes:      %d\n", item.VoteCount)
		if len(item.Voters) > 0 {
			fmt.Fprintf(w, "  voters:     %s\n", feedbackUsersLabel(item.Voters))
		}
	}
	if item.Details != "" {
		fmt.Fprintf(w, "\ndetails:\n%s\n", item.Details)
	}
	if item.Response != "" {
		fmt.Fprintf(w, "\nresponse")
		if item.Responder != nil || item.RespondedAt != "" {
			fmt.Fprintf(w, " (%s, %s)", feedbackUserLabel(item.Responder), orDash(item.RespondedAt))
		}
		fmt.Fprintf(w, ":\n%s\n", item.Response)
	}
}

// feedbackStatusLabel renders an item's lifecycle status, falling back to a
// dash for legacy rows that predate the status column ("" from the store).
func feedbackStatusLabel(status string) string {
	if status == "" {
		return "-"
	}
	return status
}

func feedbackUserLabel(u *adminclient.FeedbackUser) string {
	if u == nil {
		return "anonymous"
	}
	if u.Handle != "" {
		if u.Email != "" {
			return u.Handle + " <" + u.Email + ">"
		}
		return u.Handle
	}
	return u.ULID
}

func feedbackUsersLabel(users []adminclient.FeedbackUser) string {
	parts := make([]string, 0, len(users))
	for i := range users {
		parts = append(parts, feedbackUserLabel(&users[i]))
	}
	return strings.Join(parts, ", ")
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= max {
		return s
	}
	if max <= 1 {
		return s[:max]
	}
	return s[:max-1] + "..."
}
