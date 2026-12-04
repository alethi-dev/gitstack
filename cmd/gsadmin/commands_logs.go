package main

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gsadmin/config"
	"github.com/alethi-dev/gitstack/internal/gsadmin/posthog"
)

func errorsCommand() *cli.Command {
	return &cli.Command{
		Name:  "errors",
		Usage: "Show recent server exceptions from PostHog, grouped",
		Flags: []cli.Flag{
			&cli.IntFlag{Name: "since", Usage: "look back this many days", Value: 7},
			&cli.IntFlag{Name: "limit", Usage: "max exception events to scan", Value: 1000},
		},
		Action: runErrors,
	}
}

func eventsCommand() *cli.Command {
	return &cli.Command{
		Name:  "events",
		Usage: "Show recent product events from PostHog",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "type", Usage: "comma-separated event names (default: all product events)"},
			&cli.StringFlag{Name: "repo", Usage: "filter to events mentioning this repo (substring)"},
			&cli.StringFlag{Name: "user", Usage: "filter to events by this distinct id (substring)"},
			&cli.IntFlag{Name: "since", Usage: "look back this many days", Value: 7},
			&cli.IntFlag{Name: "limit", Usage: "max events to return", Value: 50},
		},
		Action: runEvents,
	}
}

// newPostHog builds the PostHog query client from the resolved environment.
// errors/events query PostHog directly, not the server.
func newPostHog(env config.Env) (*posthog.Client, error) {
	if env.PostHogProject == "" || env.PostHogKey == "" {
		return nil, fmt.Errorf("posthog is not configured for this environment; set posthog_project and posthog_key in ~/.config/gsadmin/config.toml")
	}
	host := env.PostHogHost
	if host == "" {
		host = config.DefaultPostHogHost
	}
	return posthog.New(host, env.PostHogProject, env.PostHogKey), nil
}

func runErrors(ctx context.Context, c *cli.Command) error {
	_, env, err := resolveEnv(ctx, c)
	if err != nil {
		return err
	}
	ph, err := newPostHog(env)
	if err != nil {
		return err
	}
	groups, err := ph.RecentExceptions(ctx, c.Int("since"), c.Int("limit"))
	if err != nil {
		return err
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, groups)
	}
	renderExceptions(w, groups)
	return nil
}

func runEvents(ctx context.Context, c *cli.Command) error {
	_, env, err := resolveEnv(ctx, c)
	if err != nil {
		return err
	}
	ph, err := newPostHog(env)
	if err != nil {
		return err
	}
	events, err := ph.RecentEvents(ctx, splitTypes(c.String("type")), c.Int("since"), c.Int("limit"))
	if err != nil {
		return err
	}
	events = filterEvents(events, c.String("repo"), c.String("user"))
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, events)
	}
	renderEvents(w, events)
	return nil
}

// splitTypes parses a comma-separated --type value into trimmed names.
func splitTypes(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// filterEvents applies best-effort substring filters: --repo matches any
// property value, --user matches the distinct id.
func filterEvents(events []posthog.Event, repo, user string) []posthog.Event {
	if repo == "" && user == "" {
		return events
	}
	out := events[:0]
	for _, e := range events {
		if user != "" && !strings.Contains(e.DistinctID, user) {
			continue
		}
		if repo != "" && !propsContain(e.Properties, repo) {
			continue
		}
		out = append(out, e)
	}
	return out
}

func propsContain(props map[string]any, needle string) bool {
	for _, v := range props {
		if s, ok := v.(string); ok && strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

func renderExceptions(w io.Writer, groups []posthog.ExceptionGroup) {
	if len(groups) == 0 {
		fmt.Fprintln(w, "no exceptions in the selected window")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "COUNT\tLAST SEEN\tTYPE\tMESSAGE")
	for _, g := range groups {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\n", g.Count, shortTimestamp(g.LastSeen), truncate(g.Type, 50), truncate(g.Message, 80))
	}
	tw.Flush()
}

func renderEvents(w io.Writer, events []posthog.Event) {
	if len(events) == 0 {
		fmt.Fprintln(w, "no events in the selected window")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TIME\tEVENT\tDISTINCT_ID\tDETAILS")
	for _, e := range events {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", shortTimestamp(e.Timestamp), e.Event, orDash(e.DistinctID), summarizeProps(e.Properties))
	}
	tw.Flush()
}

// summarizeProps renders a compact, stable key=val list of event properties.
func summarizeProps(props map[string]any) string {
	if len(props) == 0 {
		return "-"
	}
	keys := make([]string, 0, len(props))
	for k := range props {
		if strings.HasPrefix(k, "$") {
			continue // skip PostHog internal props
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%v", k, props[k]))
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, " ")
}

// shortTimestamp trims an RFC3339 timestamp to "YYYY-MM-DD HH:MM:SS".
func shortTimestamp(ts string) string {
	if len(ts) >= 19 && ts[10] == 'T' {
		return ts[:10] + " " + ts[11:19]
	}
	return orDash(ts)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n <= 1 {
		return s[:n]
	}
	return s[:n-1] + "…"
}
