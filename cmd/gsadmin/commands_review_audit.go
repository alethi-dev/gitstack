package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gsadmin/adminclient"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// errReviewAuditFindings is the non-zero exit for a review audit that found
// something, so `gsadmin repo review-audit --all` can gate a script. The
// findings themselves are already on stdout by the time it is returned.
var errReviewAuditFindings = errors.New("review audit found invalid review records or foreign refs")

// errReviewAuditDrift is the non-zero exit for an audit whose only findings
// are drift that puts data at risk (store.AuditReport.DriftAtRisk): a tip
// nothing pins, a pin with no record, a review number that could be handed
// out again. Manifest and catch-up drift is listed but exits 0.
var errReviewAuditDrift = errors.New("review audit found review records out of step with git")

// auditExit is the exit for the audited repos: errReviewAuditFindings for
// an invalid record or a foreign ref, errReviewAuditDrift for drift that
// puts data at risk, nil otherwise.
func auditExit(reps ...*store.AuditReport) error {
	atRisk := false
	for _, rep := range reps {
		if len(rep.Invalid) > 0 || len(rep.ForeignRefs) > 0 {
			return errReviewAuditFindings
		}
		atRisk = atRisk || rep.DriftAtRisk()
	}
	if atRisk {
		return errReviewAuditDrift
	}
	return nil
}

// reviewAuditCommand is the read-only half of the cleanup for older
// imports: it lists review records the store refuses to load (and so hides
// from every other read path) plus refs outside the forge's namespaces.
func reviewAuditCommand() *cli.Command {
	return &cli.Command{
		Name:      "review-audit",
		Usage:     "List review records that fail store validation, dangling patchsets, and foreign refs (read-only)",
		ArgsUsage: "<ns>/<name> | --all",
		Description: "The audit takes no repo lock, so it can run against a live server. A push still being " +
			"recorded can show as a branch owed a catch-up; the audit reads such branches a second time and " +
			"lists only those still owed.",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "all", Usage: "audit every registered repo and list only those with findings"},
		},
		Action: func(ctx context.Context, c *cli.Command) error {
			cl, err := adminClient(ctx, c)
			if err != nil {
				return err
			}
			w := outWriter(c)
			if c.Bool("all") {
				if c.Args().Len() > 0 {
					return fmt.Errorf("usage: gsadmin repo review-audit --all (no repo argument)")
				}
				rep, err := cl.ReviewAuditAll(ctx)
				if err != nil {
					return err
				}
				if c.Bool("json") {
					if err := printJSON(w, rep); err != nil {
						return err
					}
				} else {
					renderReviewAuditAll(w, rep)
				}
				reps := make([]*store.AuditReport, len(rep.Repos))
				for i := range rep.Repos {
					reps[i] = &rep.Repos[i].AuditReport
				}
				return auditExit(reps...)
			}
			ns, name, err := splitRepoArg(c.Args().First())
			if err != nil {
				return err
			}
			rep, err := cl.ReviewAudit(ctx, ns, name)
			if err != nil {
				return err
			}
			if c.Bool("json") {
				if err := printJSON(w, rep); err != nil {
					return err
				}
			} else {
				renderReviewAudit(w, rep)
			}
			return auditExit(&rep.AuditReport)
		},
	}
}

func renderReviewAudit(w io.Writer, rep *adminstate.ReviewAuditReport) {
	fmt.Fprintf(w, "%s/%s: %d review records walked\n", rep.Namespace, rep.Name, rep.Walked)
	if !rep.HasFindings() {
		fmt.Fprintln(w, "no findings: every record loads and every ref is in a forge namespace")
		return
	}
	if len(rep.Invalid) > 0 {
		fmt.Fprintf(w, "invalid records (%d):\n", len(rep.Invalid))
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "  REVIEW\tKIND\tBLOB\tERROR")
		for _, f := range rep.Invalid {
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", f.ReviewID, f.Kind, shortSHA(f.BlobSHA), f.Error)
		}
		tw.Flush()
	}
	if len(rep.ForeignRefs) > 0 {
		fmt.Fprintf(w, "foreign refs (%d, informational; never pruned automatically):\n", len(rep.ForeignRefs))
		for _, ref := range rep.ForeignRefs {
			fmt.Fprintf(w, "  %s\n", ref)
		}
	}
	if len(rep.Drift) > 0 {
		fmt.Fprintf(w, "records out of step with git (%d, informational; never pruned automatically):\n", len(rep.Drift))
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "  REVIEW\tBRANCH\tKIND\tERROR")
		for _, f := range rep.Drift {
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", orDash(f.ReviewID), orDash(f.Branch), f.Kind, f.Error)
		}
		tw.Flush()
	}
}

func renderReviewAuditAll(w io.Writer, rep *adminstate.ReviewAuditAllReport) {
	fmt.Fprintf(w, "%d repos scanned, %d with findings\n", rep.Scanned, len(rep.Repos))
	for _, s := range rep.Skipped {
		fmt.Fprintf(w, "skipped: %s (in registry, not in storage; see gsadmin storage doctor)\n", s)
	}
	for i := range rep.Repos {
		fmt.Fprintln(w)
		renderReviewAudit(w, &rep.Repos[i])
	}
}

// pruneInvalidReviewsCommand is the write half: it deletes only the records
// `repo review-audit` flags (plus their patchset pins and op refs; see
// store.PruneInvalidReviews). Well-formed records are never touched, and
// foreign refs are only ever reported. It is a dry run unless --yes names
// the repo, on top of the usual --dry-run flag, because the operator
// question is always "what would go" before "go".
func pruneInvalidReviewsCommand() *cli.Command {
	return &cli.Command{
		Name:      "prune-invalid-reviews",
		Usage:     "Delete review records that fail store validation and repair dangling patchsets (destructive; dry run without --yes)",
		ArgsUsage: "<ns>/<name>",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "dry-run", Usage: "report the refs that would be deleted without changing any"},
			&cli.StringFlag{Name: "yes", Usage: "confirm by repeating ns/name; without it the command only reports"},
		},
		Action: func(ctx context.Context, c *cli.Command) error {
			ns, name, err := splitRepoArg(c.Args().First())
			if err != nil {
				return err
			}
			target := ns + "/" + name
			dryRun := c.Bool("dry-run") || c.String("yes") == ""
			if !dryRun {
				if err := confirmDestructive(c, target, "prune invalid review records from"); err != nil {
					return err
				}
			}
			cl, err := adminClient(ctx, c)
			if err != nil {
				return err
			}
			rep, err := cl.PruneInvalidReviews(ctx, ns, name, dryRun)
			if err != nil {
				return err
			}
			w := outWriter(c)
			if c.Bool("json") {
				return printJSON(w, rep)
			}
			renderPruneReport(w, rep, target)
			return nil
		},
	}
}

func renderPruneReport(w io.Writer, rep *adminclient.PruneInvalidReviewsReport, target string) {
	if len(rep.Findings) == 0 {
		fmt.Fprintf(w, "%s: no invalid review records or dangling patchsets; nothing to prune\n", rep.Repo)
		return
	}
	verb := "deleted"
	if rep.DryRun {
		verb = "would delete"
	}
	if len(rep.Records) > 0 {
		fmt.Fprintf(w, "%s: %s %d records, %d refs and %d patchset rows for %d findings\n", rep.Repo, verb, len(rep.Records), len(rep.Refs), len(rep.Rows), len(rep.Findings))
	} else {
		fmt.Fprintf(w, "%s: %s %d refs and %d patchset rows for %d findings\n", rep.Repo, verb, len(rep.Refs), len(rep.Rows), len(rep.Findings))
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "  REVIEW\tKIND\tERROR")
	for _, f := range rep.Findings {
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", f.ReviewID, f.Kind, f.Error)
	}
	tw.Flush()
	for _, id := range rep.Records {
		fmt.Fprintf(w, "  %s record %s\n", verb, id)
	}
	for _, ref := range rep.Refs {
		fmt.Fprintf(w, "  %s %s\n", verb, ref)
	}
	rowVerb := "dropped patchset row"
	if rep.DryRun {
		rowVerb = "would drop patchset row"
	}
	for _, row := range rep.Rows {
		fmt.Fprintf(w, "  %s %s\n", rowVerb, row)
	}
	if rep.DryRun {
		fmt.Fprintf(w, "dry run: re-run with --yes %s to delete\n", target)
	}
}
