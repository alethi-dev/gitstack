package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/urfave/cli/v3"

	gsui "github.com/alethi-dev/gitstack/cmd/gs/ui"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/gs/serverurl"
)

// gs issue: a repo's issues, from every tracker it uses, through
// /api/v1/repos/{ns}/{name}/issues. Each verb takes --repo <ns>/<name> and
// works without a clone; in a clone the repo is the one origin names. An
// issue is named by its reference: I12 for GitStack's own, #12 (or a bare
// 12) for GitHub's.

func issueCommand() *cli.Command {
	repoFlag := func() cli.Flag {
		return &cli.StringFlag{Name: "repo", Usage: "the repo, as <ns>/<name> (default: the clone's origin)"}
	}
	return &cli.Command{
		Name:  "issue",
		Usage: "List, show, file and change a repo's issues; bare, the open issues assigned to you",
		Flags: []cli.Flag{repoFlag()},
		Action: func(ctx context.Context, c *cli.Command) error {
			if c.Args().Len() > 0 {
				return fmt.Errorf("gs issue: unknown command %q; gs issue --help lists them", c.Args().First())
			}
			return issueListMine(ctx, c)
		},
		Commands: []*cli.Command{
			{
				Name:  "list",
				Usage: "List the repo's issues from every tracker, newest update first",
				Flags: []cli.Flag{
					repoFlag(),
					&cli.StringFlag{Name: "state", Value: "open", Usage: "open, closed or all"},
					&cli.StringFlag{Name: "tracker", Usage: "only this tracker's issues (gitstack, github)"},
					&cli.BoolFlag{Name: "mine", Usage: "only the issues assigned to you"},
					&cli.StringFlag{Name: "label", Usage: "only the issues with this label"},
					&cli.StringFlag{Name: "assignee", Usage: "only the issues assigned to this handle (none: no one)"},
					&cli.StringFlag{Name: "author", Usage: "only the issues this handle filed"},
					&cli.StringFlag{Name: "cursor", Hidden: true, Usage: "the page after the one a list printed"},
				},
				Action: issueListAction,
			},
			{
				Name:      "open",
				Usage:     "Open an issue's page in your browser (prints its URL)",
				ArgsUsage: "<ref>",
				Flags:     []cli.Flag{repoFlag()},
				Action:    issueOpenAction,
			},
			{
				Name:      "show",
				Usage:     "Show an issue with its comments and the stacks that name it",
				ArgsUsage: "<ref>",
				Flags:     []cli.Flag{repoFlag()},
				Action:    issueShowAction,
			},
			{
				Name:  "create",
				Usage: "File an issue (in the repo's default tracker unless --tracker says)",
				Flags: []cli.Flag{
					repoFlag(),
					&cli.StringFlag{Name: "title", Aliases: []string{"t"}, Usage: "the issue's title", Required: true},
					&cli.StringFlag{Name: "message", Aliases: []string{"m"}, Usage: "the issue's body (Markdown)"},
					&cli.StringFlag{Name: "body-file", Usage: "read the body from a file (- for stdin)"},
					&cli.StringSliceFlag{Name: "label", Usage: "a label to put on it (repeatable; needs write)"},
					&cli.StringSliceFlag{Name: "assign", Usage: "a handle to assign (repeatable; needs write)"},
					&cli.StringFlag{Name: "tracker", Usage: "the tracker to file in (gitstack, github)"},
					&cli.StringFlag{Name: "template", Usage: "start from an issue template in .gitstack/issue_templates (its file name or its name): its title prefix, its text when -m is empty, its labels"},
				},
				Action: issueCreateAction,
			},
			{
				Name:      "comment",
				Usage:     "Comment on an issue, or edit or delete a comment",
				ArgsUsage: "<ref>",
				Flags: []cli.Flag{
					repoFlag(),
					&cli.StringFlag{Name: "message", Aliases: []string{"m"}, Usage: "the comment (Markdown)"},
					&cli.StringFlag{Name: "body-file", Usage: "read the comment from a file (- for stdin)"},
					&cli.StringFlag{Name: "edit", Usage: "replace the text of your comment with this id (gs issue show lists the ids)"},
					&cli.StringFlag{Name: "delete", Usage: "delete the comment with this id (yours, or any with write)"},
				},
				Action: issueCommentAction,
			},
			{
				Name:      "edit",
				Usage:     "Change an issue's title, body, labels or assignees",
				ArgsUsage: "<ref>",
				Flags: []cli.Flag{
					repoFlag(),
					&cli.StringFlag{Name: "title", Aliases: []string{"t"}, Usage: "a new title"},
					&cli.StringFlag{Name: "message", Aliases: []string{"m"}, Usage: "a new body"},
					&cli.StringSliceFlag{Name: "label", Usage: "+name adds a label, -name removes it (repeatable)"},
					&cli.StringSliceFlag{Name: "assign", Usage: "+handle assigns, -handle unassigns (repeatable)"},
				},
				Action: issueEditAction,
			},
			{
				Name:      "close",
				Usage:     "Close an issue as done, not planned, or a duplicate of another",
				ArgsUsage: "<ref>",
				Flags: []cli.Flag{
					repoFlag(),
					&cli.StringFlag{Name: "reason", Usage: "completed (the default), not-planned or duplicate"},
					&cli.StringFlag{Name: "duplicate-of", Usage: "the issue this one repeats (I4, '#4'); closes it as a duplicate"},
					&cli.BoolFlag{Name: "not-planned", Usage: "close it as not planned (--reason not-planned)", Hidden: true},
					&cli.StringFlag{Name: "message", Aliases: []string{"m"}, Usage: "a comment to leave as it closes"},
				},
				Action: func(ctx context.Context, c *cli.Command) error { return issueStateAction(ctx, c, "closed") },
			},
			issueStartCommand(),
			{
				Name:      "reopen",
				Usage:     "Reopen a closed issue",
				ArgsUsage: "<ref>",
				Flags:     []cli.Flag{repoFlag()},
				Action:    func(ctx context.Context, c *cli.Command) error { return issueStateAction(ctx, c, "open") },
			},
		},
	}
}

// issueLabel and issue are the API's issue shape (httpapi issueJSON).
type issueLabel struct {
	Name  string `json:"name"`
	Color string `json:"color"`
}

type issue struct {
	Ref         string       `json:"ref"`
	Tracker     string       `json:"tracker"`
	Source      string       `json:"source"`
	Key         string       `json:"key"`
	Title       string       `json:"title"`
	State       string       `json:"state"`
	Reason      string       `json:"reason,omitempty"`
	DuplicateOf string       `json:"duplicate_of,omitempty"`
	Status      string       `json:"status,omitempty"`
	Labels      []issueLabel `json:"labels"`
	Assignees   []string     `json:"assignees"`
	Author      string       `json:"author"`
	Body        string       `json:"body,omitempty"`
	Comments    *int         `json:"comments,omitempty"`
	CreatedAt   string       `json:"created_at,omitempty"`
	UpdatedAt   string       `json:"updated_at,omitempty"`
	ClosedAt    string       `json:"closed_at,omitempty"`
	URL         string       `json:"url"`
	SourceURL   string       `json:"source_url,omitempty"`
}

type issueComment struct {
	ID          string `json:"id"`
	Author      string `json:"author"`
	Body        string `json:"body"`
	CreatedAt   string `json:"created_at,omitempty"`
	Edited      bool   `json:"edited,omitempty"`
	ViaGitStack bool   `json:"via_gitstack,omitempty"`
}

type issueStack struct {
	Branch   string `json:"branch"`
	State    string `json:"state"`
	ReviewID string `json:"review_id,omitempty"`
	Title    string `json:"title,omitempty"`
	URL      string `json:"url,omitempty"`
	LandedAt string `json:"landed_at,omitempty"`
	ClosedAt string `json:"closed_at,omitempty"`
}

// issueDetail is GET /issues/{ref}.
type issueDetail struct {
	Issue    issue          `json:"issue"`
	Comments []issueComment `json:"comments"`
	Stacks   []issueStack   `json:"stacks"`
	// Events is the issue's history, passed through to --json as the
	// server answers it.
	Events []json.RawMessage `json:"events"`
}

// issueList is GET /issues.
type issueList struct {
	Issues []issue `json:"issues"`
	Next   string  `json:"next,omitempty"`
	Counts *struct {
		Open   int `json:"open"`
		Closed int `json:"closed"`
	} `json:"counts,omitempty"`
	// Unavailable names the sources that could not answer in time.
	Unavailable []string `json:"unavailable,omitempty"`
}

// issueClient is the API client and the issues path of the repo the
// command names.
func issueClient(ctx context.Context, c *cli.Command) (*reviewclient.Client, string, error) {
	cfg, err := loadServerConfig(ctx)
	if err != nil {
		return nil, "", err
	}
	ns, name, err := resolveRepoArg(ctx, cfg, c.String("repo"))
	if err != nil {
		return nil, "", err
	}
	return reviewclient.New(cfg), "/repos/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/issues", nil
}

// issueRefArg is the command's one reference, as the API path names it:
// "#12" and "12" are GitHub's 12, anything else as typed.
func issueRefArg(c *cli.Command) (string, error) {
	if c.Args().Len() != 1 {
		return "", fmt.Errorf("gs issue %s: name one issue, such as I12 or #12", c.Name)
	}
	ref := strings.TrimSpace(c.Args().First())
	if ref == "" || ref == "#" {
		return "", fmt.Errorf("gs issue %s: name one issue, such as I12 or #12", c.Name)
	}
	return "/" + url.PathEscape(strings.TrimPrefix(ref, "#")), nil
}

// bodyFlag is the -m text or the --body-file contents, "" for neither.
func bodyFlag(c *cli.Command) (string, error) {
	path := c.String("body-file")
	if path == "" {
		return c.String("message"), nil
	}
	if c.String("message") != "" {
		return "", errors.New("pass -m or --body-file, not both")
	}
	var r io.Reader = os.Stdin
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		defer f.Close()
		r = f
	}
	b, err := io.ReadAll(r)
	return string(b), err
}

// issueListMine is bare gs issue: the open issues assigned to you.
func issueListMine(ctx context.Context, c *cli.Command) error {
	return listIssues(ctx, c, issueListOpts{state: "open", mine: true})
}

// issueListOpts is what a list asks for.
type issueListOpts struct {
	state, tracker, label, assignee, author, cursor string
	mine                                            bool
}

func issueListAction(ctx context.Context, c *cli.Command) error {
	o := issueListOpts{state: c.String("state"), tracker: c.String("tracker"), label: c.String("label"),
		assignee: c.String("assignee"), author: c.String("author"), cursor: c.String("cursor"), mine: c.Bool("mine")}
	if o.mine && o.assignee != "" {
		return errors.New("gs issue list: --mine or --assignee, not both")
	}
	return listIssues(ctx, c, o)
}

func listIssues(ctx context.Context, c *cli.Command, o issueListOpts) error {
	rc, base, err := issueClient(ctx, c)
	if err != nil {
		return err
	}
	state := o.state
	switch state {
	case "open", "closed", "all":
	default:
		return fmt.Errorf("gs issue list: --state is open, closed or all, not %q", state)
	}
	q := url.Values{"state": {state}}
	if o.tracker != "" {
		q.Set("source", o.tracker)
	}
	if o.mine {
		var me struct {
			Handle string `json:"handle"`
		}
		if err := rc.Do(ctx, "GET", "/me", nil, &me); err != nil {
			return err
		}
		o.assignee = me.Handle
	}
	for k, v := range map[string]string{"label": o.label, "assignee": strings.TrimPrefix(o.assignee, "@"), "author": strings.TrimPrefix(o.author, "@")} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if o.cursor != "" {
		q.Set("cursor", o.cursor)
	}
	var out issueList
	if err := rc.Do(ctx, "GET", base+"?"+q.Encode(), nil, &out); err != nil {
		return err
	}
	if out.Issues == nil {
		out.Issues = []issue{}
	}
	if ok, err := printReadJSON(c, out); ok || err != nil {
		return err
	}
	for _, src := range out.Unavailable {
		fmt.Fprintf(os.Stderr, "%s unavailable\n", render.SafeLine(src))
	}
	if len(out.Issues) == 0 {
		what := "no " + strings.TrimSuffix(state+" ", "all ") + "issues"
		if o.mine {
			what += " assigned to you"
		}
		fmt.Println(what)
		return nil
	}
	refW, stateW := 0, 0
	for _, iss := range out.Issues {
		refW, stateW = max(refW, len(iss.Ref)), max(stateW, len(issueStateWord(iss)))
	}
	now := time.Now()
	for _, iss := range out.Issues {
		line := fmt.Sprintf("%-*s  %-*s  %s", refW, render.SafeLine(iss.Ref), stateW, issueStateWord(iss), render.SafeLine(iss.Title))
		if names := issueLabelNames(iss); names != "" {
			line += "  [" + names + "]"
		}
		if when := issueAgo(iss.UpdatedAt, now); when != "" {
			line += "  " + when
		}
		fmt.Println(line)
	}
	if out.Next != "" {
		more := "gs issue list --state " + state
		for _, f := range []struct{ flag, v string }{{"--tracker", o.tracker}, {"--label", o.label}, {"--assignee", o.assignee}, {"--author", o.author}} {
			if f.v != "" {
				more += " " + f.flag + " " + shellQuoteRef(f.v)
			}
		}
		fmt.Printf("more: %s --cursor %s\n", more, render.SafeLine(out.Next))
	}
	return nil
}

// issueOpenAction opens an issue's page: it prints the URL, and opens it
// in the browser where it can.
func issueOpenAction(ctx context.Context, c *cli.Command) error {
	rc, base, err := issueClient(ctx, c)
	if err != nil {
		return err
	}
	path, err := issueRefArg(c)
	if err != nil {
		return err
	}
	var d issueDetail
	if err := rc.Do(ctx, "GET", base+path, nil, &d); err != nil {
		return err
	}
	if ok, err := printReadJSON(c, map[string]string{"ref": d.Issue.Ref, "url": d.Issue.URL}); ok || err != nil {
		return err
	}
	fmt.Println(render.SafeLine(d.Issue.URL))
	// The server names the page; gs opens only a page on the server itself.
	if cfg, err := loadServerConfig(ctx); err != nil {
		return err
	} else if err := serverurl.CheckPage(cfg.Server, d.Issue.URL); err != nil {
		fmt.Fprintf(os.Stderr, "gs did not open it: %s\n", render.Safe(err.Error()))
		return nil
	}
	if err := gsui.OpenBrowser(ctx, d.Issue.URL); err != nil {
		fmt.Fprintf(os.Stderr, "could not open a browser (%s); the URL is above\n", render.Safe(err.Error()))
	}
	return nil
}

func issueShowAction(ctx context.Context, c *cli.Command) error {
	rc, base, err := issueClient(ctx, c)
	if err != nil {
		return err
	}
	path, err := issueRefArg(c)
	if err != nil {
		return err
	}
	var d issueDetail
	if err := rc.Do(ctx, "GET", base+path, nil, &d); err != nil {
		return err
	}
	if ok, err := printReadJSON(c, d); ok || err != nil {
		return err
	}
	iss := d.Issue
	fmt.Printf("%s  %s  [%s]\n", render.SafeLine(iss.Ref), render.SafeLine(iss.Title), issueStateWord(iss))
	meta := []string{render.SafeLine(iss.Source)}
	if iss.Author != "" {
		meta = append(meta, "opened by "+render.SafeLine(iss.Author))
	}
	if names := issueLabelNames(iss); names != "" {
		meta = append(meta, "labels: "+names)
	}
	if len(iss.Assignees) > 0 {
		meta = append(meta, "assigned: "+render.SafeLine(strings.Join(iss.Assignees, ", ")))
	}
	fmt.Println(strings.Join(meta, " · "))
	fmt.Println(render.SafeLine(iss.URL))
	if body := strings.TrimSpace(iss.Body); body != "" {
		fmt.Printf("\n%s\n", render.Safe(body))
	}
	if len(d.Stacks) > 0 {
		fmt.Println("\nstacks:")
		for _, st := range d.Stacks {
			who := st.ReviewID
			if who == "" {
				who = st.Branch
			}
			fmt.Printf("  %s %s (%s)\n", render.SafeLine(who), render.SafeLine(st.Title), render.SafeLine(st.State))
		}
	}
	if len(d.Comments) > 0 {
		fmt.Printf("\ncomments (%d):\n", len(d.Comments))
		for _, cm := range d.Comments {
			day := render.SafeLine(cm.CreatedAt)
			if t, err := time.Parse(time.RFC3339, cm.CreatedAt); err == nil {
				day = t.Local().Format("2006-01-02")
			}
			edited := ""
			if cm.Edited {
				edited = ", edited"
			}
			fmt.Printf("  %s %s (%s%s):\n", render.SafeLine(cm.Author), day, render.SafeLine(cm.ID), edited)
			for _, l := range strings.Split(render.Safe(strings.TrimSpace(cm.Body)), "\n") {
				fmt.Printf("    %s\n", l)
			}
		}
	}
	return nil
}

func issueCreateAction(ctx context.Context, c *cli.Command) error {
	rc, base, err := issueClient(ctx, c)
	if err != nil {
		return err
	}
	body, err := bodyFlag(c)
	if err != nil {
		return err
	}
	req := map[string]any{"title": c.String("title"), "body": body, "tracker": c.String("tracker")}
	if t := strings.TrimSpace(c.String("template")); t != "" {
		req["template"] = t
	}
	if l := c.StringSlice("label"); len(l) > 0 {
		req["labels"] = l
	}
	if a := c.StringSlice("assign"); len(a) > 0 {
		req["assignees"] = a
	}
	var made issue
	if err := rc.Do(ctx, "POST", base, req, &made); err != nil {
		return err
	}
	if ok, err := printReadJSON(c, map[string]string{"ref": made.Ref, "url": made.URL}); ok || err != nil {
		return err
	}
	fmt.Printf("filed %s %s\n%s\n", render.SafeLine(made.Ref), render.SafeLine(made.Title), render.SafeLine(made.URL))
	fmt.Printf("next: gs review create --fixes %s\n", render.SafeLine(shellQuoteRef(made.Ref)))
	return nil
}

func issueCommentAction(ctx context.Context, c *cli.Command) error {
	rc, base, err := issueClient(ctx, c)
	if err != nil {
		return err
	}
	path, err := issueRefArg(c)
	if err != nil {
		return err
	}
	edit, del := strings.TrimSpace(c.String("edit")), strings.TrimSpace(c.String("delete"))
	if edit != "" && del != "" {
		return errors.New("gs issue comment: --edit or --delete, not both")
	}
	if del != "" {
		if err := rc.Do(ctx, "DELETE", base+path+"/comments/"+url.PathEscape(del), nil, nil); err != nil {
			return err
		}
		if ok, err := printReadJSON(c, map[string]bool{"ok": true}); ok || err != nil {
			return err
		}
		fmt.Printf("deleted comment %s on %s\n", del, c.Args().First())
		return nil
	}
	body, err := bodyFlag(c)
	if err != nil {
		return err
	}
	if strings.TrimSpace(body) == "" {
		return errors.New("gs issue comment: say something with -m or --body-file")
	}
	method, at, done := "POST", base+path+"/comments", "commented on "+c.Args().First()
	if edit != "" {
		method, at, done = "PATCH", at+"/"+url.PathEscape(edit), "edited comment "+edit+" on "+c.Args().First()
	}
	if err := rc.Do(ctx, method, at, map[string]string{"body": body}, nil); err != nil {
		return err
	}
	if ok, err := printReadJSON(c, map[string]bool{"ok": true}); ok || err != nil {
		return err
	}
	fmt.Println(done)
	return nil
}

// plusMinus splits +name/-name values into the names to add and remove; a
// bare name adds.
func plusMinus(values []string) (add, remove []string) {
	for _, v := range values {
		v = strings.TrimSpace(v)
		switch {
		case strings.HasPrefix(v, "-"):
			remove = append(remove, strings.TrimPrefix(v, "-"))
		case v != "":
			add = append(add, strings.TrimPrefix(v, "+"))
		}
	}
	return add, remove
}

func issueEditAction(ctx context.Context, c *cli.Command) error {
	rc, base, err := issueClient(ctx, c)
	if err != nil {
		return err
	}
	path, err := issueRefArg(c)
	if err != nil {
		return err
	}
	req := map[string]any{}
	if c.IsSet("title") {
		req["title"] = c.String("title")
	}
	if c.IsSet("message") {
		req["body"] = c.String("message")
	}
	addL, rmL := plusMinus(c.StringSlice("label"))
	addA, rmA := plusMinus(c.StringSlice("assign"))
	for k, v := range map[string][]string{"add_labels": addL, "remove_labels": rmL, "add_assignees": addA, "remove_assignees": rmA} {
		if len(v) > 0 {
			req[k] = v
		}
	}
	if len(req) == 0 {
		return errors.New("gs issue edit: nothing to change; pass -t, -m, --label or --assign")
	}
	var out issue
	if err := rc.Do(ctx, "PATCH", base+path, req, &out); err != nil {
		return err
	}
	if ok, err := printReadJSON(c, out); ok || err != nil {
		return err
	}
	fmt.Printf("updated %s %s\n", render.SafeLine(out.Ref), render.SafeLine(out.Title))
	return nil
}

func issueStateAction(ctx context.Context, c *cli.Command, state string) error {
	rc, base, err := issueClient(ctx, c)
	if err != nil {
		return err
	}
	path, err := issueRefArg(c)
	if err != nil {
		return err
	}
	if msg := strings.TrimSpace(c.String("message")); msg != "" && state == "closed" {
		if err := rc.Do(ctx, "POST", base+path+"/comments", map[string]string{"body": msg}, nil); err != nil {
			return err
		}
	}
	req := map[string]string{"state": state}
	if state == "closed" {
		reason, err := issueCloseReason(c)
		if err != nil {
			return err
		}
		req["reason"] = reason
		if reason == "duplicate" {
			req["duplicate_of"] = strings.TrimSpace(c.String("duplicate-of"))
		}
	}
	var out issue
	if err := rc.Do(ctx, "PATCH", base+path, req, &out); err != nil {
		return err
	}
	if ok, err := printReadJSON(c, out); ok || err != nil {
		return err
	}
	verb := "reopened"
	if state == "closed" {
		switch out.Reason {
		case "not_planned":
			verb = "closed as not planned"
		case "duplicate":
			fmt.Printf("closed %s %s as a duplicate of %s\n", render.SafeLine(out.Ref), render.SafeLine(out.Title), render.SafeLine(out.DuplicateOf))
			return nil
		default:
			verb = "closed"
		}
	}
	fmt.Printf("%s %s %s\n", verb, render.SafeLine(out.Ref), render.SafeLine(out.Title))
	return nil
}

// issueCloseReason is the API's close reason the flags name: --reason
// (completed, not-planned or duplicate), which --duplicate-of implies and
// a duplicate needs, or the old --not-planned.
func issueCloseReason(c *cli.Command) (string, error) {
	reason := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(c.String("reason"))), "-", "_")
	dup := strings.TrimSpace(c.String("duplicate-of"))
	if reason == "" && c.Bool("not-planned") {
		reason = "not_planned"
	}
	if reason == "" && dup != "" {
		reason = "duplicate"
	}
	switch reason {
	case "", "completed":
		reason = "completed"
	case "not_planned", "duplicate":
	default:
		return "", fmt.Errorf("--reason is completed, not-planned or duplicate, not %q", c.String("reason"))
	}
	if reason == "duplicate" && dup == "" {
		return "", errors.New("a duplicate names the issue it repeats: --duplicate-of I4")
	}
	if reason != "duplicate" && dup != "" {
		return "", errors.New("--duplicate-of closes as a duplicate; leave out --reason or pass --reason duplicate")
	}
	return reason, nil
}

// issueStateWord is open, closed, not planned or a duplicate.
func issueStateWord(iss issue) string {
	if iss.State == "closed" && iss.Reason == "not_planned" {
		return "not planned"
	}
	if iss.State == "closed" && iss.Reason == "duplicate" {
		if iss.DuplicateOf != "" {
			return "duplicate of " + render.SafeLine(iss.DuplicateOf)
		}
		return "duplicate"
	}
	return render.SafeLine(iss.State)
}

func issueLabelNames(iss issue) string {
	names := make([]string, 0, len(iss.Labels))
	for _, l := range iss.Labels {
		names = append(names, render.SafeLine(l.Name))
	}
	return strings.Join(names, ", ")
}

// issueAgo is how long since stamp, roughly ("3h ago"); "" when unknown.
func issueAgo(stamp string, now time.Time) string {
	t, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return ""
	}
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
	return t.Local().Format("Jan 2, 2006")
}
