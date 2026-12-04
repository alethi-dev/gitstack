package main

import (
	"context"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gsadmin/adminclient"
)

// webhooksCommand groups operator visibility into inbound GitHub webhook
// health. GitHub POSTs check_run (and other) deliveries to /hooks/github; the
// handler persists each to webhook_events and a background worker applies it
// into gh_checks. When that path lags or fails, check results only surface once
// the reconcile poll backstops them. `webhooks stats` reads webhook_events so an
// operator can see how often deliveries fail or stall, and how slowly they
// apply. Read-only.
func webhooksCommand() *cli.Command {
	return &cli.Command{
		Name:  "webhooks",
		Usage: "Inspect inbound GitHub webhook delivery health",
		Commands: []*cli.Command{
			{
				Name:  "stats",
				Usage: "Aggregate webhook_events by type and status: volume, apply latency, and failure reasons",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "event", Usage: "restrict to one event type (e.g. check_run); default all"},
					&cli.DurationFlag{Name: "since", Usage: "window to aggregate over (default 24h)"},
					&cli.IntFlag{Name: "limit", Usage: "max distinct failure reasons to list (default 10, cap 100)"},
				},
				Action: runWebhooksStats,
			},
		},
	}
}

func runWebhooksStats(ctx context.Context, c *cli.Command) error {
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	// since<=0 sends no since_secs, letting the server apply its default window;
	// the response echoes the effective SinceSecs the renderer labels with.
	report, err := cl.WebhookStats(ctx, c.String("event"), int64(c.Duration("since")/time.Second), c.Int("limit"))
	if err != nil {
		return err
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, report)
	}
	renderWebhookStats(w, report)
	return nil
}

// --- rendering ---

func renderWebhookStats(w io.Writer, r *adminclient.WebhookStatsResponse) {
	event := r.Event
	if event == "" {
		event = "all"
	}
	fmt.Fprintf(w, "window: last %s   event: %s\n\n", humanDuration(r.SinceSecs), event)

	if len(r.Stats) == 0 {
		fmt.Fprintln(w, "no webhook deliveries in window")
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "EVENT_TYPE\tSTATUS\tCOUNT\tPROCESSED\tAVG_LATENCY\tMAX_LATENCY")
		for _, s := range r.Stats {
			fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\t%s\n",
				s.EventType, s.Status, s.Total, s.Processed,
				latencyCell(s.Processed, s.AvgLatencySecs), latencyCell(s.Processed, s.MaxLatencySecs))
		}
		tw.Flush()
	}

	if len(r.Failures) > 0 {
		fmt.Fprintf(w, "\nfailure reasons (top %d):\n", len(r.Failures))
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "COUNT\tERROR")
		for _, f := range r.Failures {
			fmt.Fprintf(tw, "%d\t%s\n", f.Count, f.Error)
		}
		tw.Flush()
	}
}

// latencyCell renders an apply-latency value in seconds, or "-" when the bucket
// has no processed rows to measure (e.g. a still-pending bucket).
func latencyCell(processed int64, secs float64) string {
	if processed == 0 {
		return "-"
	}
	return fmt.Sprintf("%.2fs", secs)
}
