package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gsadmin/adminclient"
)

// planCommand groups the namespace billing-plan verbs. A plan attaches to a
// namespace (a user handle or an org handle) and governs SKU enforcement when
// the server runs with GITSTACK_PLAN_ENFORCE=true. Every verb is HTTP-only
// (they hit the server's admin API), like the other write commands.
func planCommand() *cli.Command {
	return &cli.Command{
		Name:  "plan",
		Usage: "Inspect or assign a namespace's billing plan",
		Commands: []*cli.Command{
			{
				Name:      "show",
				Usage:     "Show a namespace's plan tier (free if unset)",
				ArgsUsage: "<namespace>",
				Action:    runPlanShow,
			},
			{
				Name:      "set",
				Usage:     "Assign a namespace's plan tier",
				ArgsUsage: "<namespace> <free|pro|max>",
				Action:    runPlanSet,
			},
			{
				Name:      "clear",
				Usage:     "Remove a staff-managed plan so the namespace is free and self-serve again",
				ArgsUsage: "<namespace>",
				Action:    runPlanClear,
			},
		},
	}
}

func runPlanShow(ctx context.Context, c *cli.Command) error {
	ns := strings.TrimSpace(c.Args().First())
	if ns == "" {
		return fmt.Errorf("usage: gsadmin plan show <namespace>")
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	plan, err := cl.GetPlan(ctx, ns)
	if err != nil {
		if adminclient.IsErrorCode(err, "namespace_not_found") {
			return fmt.Errorf("no such user or org: %s", ns)
		}
		return err
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, plan)
	}
	fmt.Fprintf(w, "%s: %s\n", plan.Namespace, plan.Tier)
	fmt.Fprintf(w, "  owner: %s (%s)\n", plan.Owner, ownerKindLabel(plan.OwnerKind))
	return nil
}

// ownerKindLabel describes how a namespace resolved: as a personal (user)
// namespace or as an org namespace.
func ownerKindLabel(kind string) string {
	switch kind {
	case "org":
		return "org namespace"
	case "user":
		return "personal namespace"
	default:
		return kind
	}
}

func runPlanSet(ctx context.Context, c *cli.Command) error {
	ns := strings.TrimSpace(c.Args().First())
	tier := strings.TrimSpace(c.Args().Get(1))
	if ns == "" || tier == "" {
		return fmt.Errorf("usage: gsadmin plan set <namespace> <free|pro|max>")
	}
	switch tier {
	case "free", "pro", "max":
	default:
		return fmt.Errorf("tier must be one of: free, pro, max")
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	plan, err := cl.SetPlan(ctx, ns, tier)
	if err != nil {
		if adminclient.IsErrorCode(err, "namespace_not_found") {
			return fmt.Errorf("no such user or org: %s", ns)
		}
		return err
	}
	if c.Bool("json") {
		return printJSON(outWriter(c), plan)
	}
	okf(c, "set plan for %s to %s", plan.Owner, tier)
	return nil
}

// runPlanClear hands a namespace set with `plan set` back to self-serve. A
// manual row at any tier makes Stripe webhooks skip the namespace and /buy
// refuse checkout, so without this verb a revoked comp or a lifted freeze
// would leave the namespace unable to ever pay.
func runPlanClear(ctx context.Context, c *cli.Command) error {
	ns := strings.TrimSpace(c.Args().First())
	if ns == "" {
		return fmt.Errorf("usage: gsadmin plan clear <namespace>")
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	return planClear(ctx, cl, outWriter(c), ns, c.Bool("json"))
}

// planClear is runPlanClear past config resolution, split out so a test can
// drive it against a stub admin API: the config node is cached process-wide,
// so an in-process `gsadmin` run cannot be repointed per test.
func planClear(ctx context.Context, cl *adminclient.Client, w io.Writer, ns string, asJSON bool) error {
	plan, err := cl.ClearPlan(ctx, ns)
	if err != nil {
		switch {
		case adminclient.IsErrorCode(err, "namespace_not_found"):
			return fmt.Errorf("no such user or org: %s", ns)
		case adminclient.IsErrorCode(err, "plan_stripe_managed"):
			return fmt.Errorf("%s's plan follows a Stripe subscription; manage it in Stripe, or override it with `gsadmin plan set`", ns)
		}
		return err
	}
	if asJSON {
		return printJSON(w, plan)
	}
	fmt.Fprintf(w, "ok: cleared plan for %s; it is free and self-serve again\n", plan.Owner)
	return nil
}
