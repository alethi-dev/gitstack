package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gsadmin/adminclient"
)

// billingCommand groups the operator money-visibility verbs: what does
// GitStack think a namespace's billing state is, what recent webhook
// deliveries looked like, and whether local state matches Stripe. Day-to-day
// money work (refunds, invoice edits, comping) happens in the Stripe
// dashboard, or via `gsadmin plan set` for comps -- nothing here ever writes
// to Stripe.
func billingCommand() *cli.Command {
	return &cli.Command{
		Name:  "billing",
		Usage: "Inspect billing state, webhook events, and reconcile against Stripe",
		Commands: []*cli.Command{
			{
				Name:      "show",
				Usage:     "Show a namespace's billing state (tier, customer, subscription, seats, effective plan)",
				ArgsUsage: "<namespace>",
				Action:    runBillingShow,
			},
			{
				Name:  "events",
				Usage: "List recent Stripe webhook deliveries",
				Flags: []cli.Flag{
					&cli.IntFlag{Name: "limit", Usage: "max events to return (default 50, cap 500)"},
					&cli.BoolFlag{Name: "payload", Usage: "include the raw event payload (contains customer emails)"},
				},
				Action: runBillingEvents,
			},
			{
				Name:  "reconcile",
				Usage: "Diff local billing state against Stripe (HTTP-only; needs a reachable server with Stripe credentials)",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "fix", Usage: "correct local state and re-assert the plan for drifted subscriptions (never writes to Stripe)"},
				},
				Action: runBillingReconcile,
			},
		},
	}
}

func runBillingShow(ctx context.Context, c *cli.Command) error {
	ns := strings.TrimSpace(c.Args().First())
	if ns == "" {
		return fmt.Errorf("usage: gsadmin billing show <namespace>")
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	b, err := cl.GetBilling(ctx, ns)
	if err != nil {
		if adminclient.IsErrorCode(err, "namespace_not_found") {
			return fmt.Errorf("no such user or org: %s", ns)
		}
		return err
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, b)
	}
	renderBillingShow(w, b)
	return nil
}

func runBillingEvents(ctx context.Context, c *cli.Command) error {
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	events, err := cl.ListBillingEvents(ctx, c.Int("limit"), c.Bool("payload"))
	if err != nil {
		return err
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, events)
	}
	renderBillingEvents(w, events)
	return nil
}

func runBillingReconcile(ctx context.Context, c *cli.Command) error {
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	report, err := cl.ReconcileBilling(ctx, c.Bool("fix"))
	if err != nil {
		return err
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, report)
	}
	renderBillingReconcile(w, report, c.Bool("fix"))
	return nil
}

// --- rendering ---

func renderBillingShow(w io.Writer, b *adminclient.BillingResponse) {
	fmt.Fprintf(w, "%s: %s (%s)\n", b.Namespace, b.Tier, ownerKindLabel(b.OwnerKind))
	fmt.Fprintf(w, "  managed by:  %s\n", b.ManagedBy)
	fmt.Fprintf(w, "  seats:       %d\n", b.SeatsCurrent)
	if b.CustomerID == "" {
		fmt.Fprintf(w, "  customer:    none (never checked out)\n")
	} else {
		fmt.Fprintf(w, "  customer:    %s\n", b.CustomerID)
		if b.DashboardURL != "" {
			fmt.Fprintf(w, "  dashboard:   %s\n", b.DashboardURL)
		}
	}
	if b.Subscription.ID == "" {
		fmt.Fprintf(w, "  subscription: none\n")
	} else {
		fmt.Fprintf(w, "  subscription: %s\n", b.Subscription.ID)
		fmt.Fprintf(w, "    status:    %s\n", b.Subscription.Status)
		fmt.Fprintf(w, "    quantity:  %d\n", b.Subscription.Quantity)
		fmt.Fprintf(w, "    price:     %s\n", orDash(b.Subscription.PriceID))
		fmt.Fprintf(w, "    period end: %s\n", orDash(b.Subscription.CurrentPeriodEnd))
		if b.Subscription.GraceUntil != "" {
			fmt.Fprintf(w, "    grace until: %s\n", b.Subscription.GraceUntil)
		}
	}
	fmt.Fprintf(w, "  effective:   tier=%s in_grace=%s", b.Effective.Tier, yesNo(b.Effective.InGrace))
	fmt.Fprintf(w, " read_only=%s\n", yesNo(b.Effective.ReadOnly))
}

func renderBillingEvents(w io.Writer, events []adminclient.BillingEvent) {
	if len(events) == 0 {
		fmt.Fprintln(w, "no billing events")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tTYPE\tRECEIVED\tPROCESSED\tERROR")
	for _, e := range events {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", e.ID, e.Type, shortTimestamp(e.ReceivedAt), shortTimestamp(e.ProcessedAt), orDash(e.Error))
	}
	tw.Flush()
}

func renderBillingReconcile(w io.Writer, r *adminclient.BillingReconcileReport, fix bool) {
	fmt.Fprintf(w, "checked %d subscription(s)\n", r.Checked)
	if len(r.Drift) == 0 {
		fmt.Fprintln(w, "no drift from Stripe")
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "NAMESPACE\tSUBSCRIPTION\tFIELD\tLOCAL\tSTRIPE")
		for _, d := range r.Drift {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", d.Namespace, d.Subscription, d.Field, d.Local, d.Stripe)
		}
		tw.Flush()
	}
	for _, m := range r.ManualConflicts {
		fmt.Fprintf(w, "manual conflict: %s: %s\n", m.Namespace, m.Note)
	}
	if fix {
		fmt.Fprintf(w, "fixed %d subscription(s)\n", r.Fixed)
	}
}
