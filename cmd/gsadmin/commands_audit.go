package main

import (
	"context"
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
)

func auditCommand() *cli.Command {
	return &cli.Command{
		Name:  "audit",
		Usage: "Show the admin audit trail",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "actor", Usage: "filter by actor handle"},
			&cli.StringFlag{Name: "target", Usage: "filter by target id (e.g. a repo or user)"},
			&cli.IntFlag{Name: "limit", Usage: "max rows", Value: 50},
		},
		Action: runAudit,
	}
}

func runAudit(ctx context.Context, c *cli.Command) error {
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	entries, err := cl.Audit(ctx, adminstate.AuditFilter{
		ActorHandle: c.String("actor"),
		Target:      c.String("target"),
		Limit:       c.Int("limit"),
	})
	if err != nil {
		return err
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, entries)
	}
	renderAudit(w, entries)
	return nil
}

func renderAudit(w io.Writer, entries []adminstate.AuditEntry) {
	if len(entries) == 0 {
		fmt.Fprintln(w, "no audit entries")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TIME\tACTOR\tACTION\tTARGET\tARGS")
	for _, e := range entries {
		target := e.TargetType
		if e.TargetID != "" {
			target = e.TargetType + ":" + e.TargetID
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			shortTimestamp(e.CreatedAt), orDash(e.Actor), e.Action, orDash(target), orDash(e.Args))
	}
	tw.Flush()
}
