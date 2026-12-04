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

// userInvitesCommand lists a user's invites (issued/accepted/remaining) for
// support conversations — the usual follow-up to "I'm out of invites".
// Invite state lives behind the server's admin API.
func userInvitesCommand() *cli.Command {
	return &cli.Command{
		Name:      "invites",
		Usage:     "List a user's invites (issued/accepted/remaining)",
		ArgsUsage: "<handle>",
		Action: func(ctx context.Context, c *cli.Command) error {
			handle := strings.TrimSpace(c.Args().First())
			if handle == "" {
				return fmt.Errorf("usage: gsadmin user invites <handle>")
			}
			cl, err := adminClient(ctx, c)
			if err != nil {
				return err
			}
			rep, err := cl.UserInvites(ctx, handle)
			if err != nil {
				return err
			}
			w := outWriter(c)
			if c.Bool("json") {
				return printJSON(w, rep)
			}
			renderUserInvites(w, rep)
			return nil
		},
	}
}

// invitesCommand groups invite-graph tools. HTTP-only, like user invites.
func invitesCommand() *cli.Command {
	return &cli.Command{
		Name:  "invites",
		Usage: "Invite-graph tools",
		Commands: []*cli.Command{
			invitesTreeCommand(),
		},
	}
}

// invitesTreeCommand dumps the whole invite forest for launch-growth
// analysis: who invited whom, at every depth, plus the total number of
// invite-admitted accounts.
func invitesTreeCommand() *cli.Command {
	return &cli.Command{
		Name:  "tree",
		Usage: "Dump the invite forest (who invited whom, at every depth)",
		Action: func(ctx context.Context, c *cli.Command) error {
			cl, err := adminClient(ctx, c)
			if err != nil {
				return err
			}
			rep, err := cl.InvitesTree(ctx)
			if err != nil {
				return err
			}
			w := outWriter(c)
			if c.Bool("json") {
				return printJSON(w, rep)
			}
			renderInvitesTree(w, rep)
			return nil
		},
	}
}

func renderInvitesTree(w io.Writer, rep *adminclient.InvitesTreeResponse) {
	fmt.Fprintf(w, "invited accounts: %d\n", rep.TotalInvited)
	if len(rep.Roots) == 0 {
		fmt.Fprintln(w, "no invite-admitted accounts")
		return
	}
	for _, root := range rep.Roots {
		renderInviteTreeNode(w, root, 0)
	}
}

// renderInviteTreeNode prints one node and its subtree, two spaces per
// depth. Handles are always present (the server only walks live accounts).
func renderInviteTreeNode(w io.Writer, n *adminclient.InviteTreeNode, depth int) {
	fmt.Fprintf(w, "%s@%s\n", strings.Repeat("  ", depth), n.Handle)
	for _, kid := range n.Invited {
		renderInviteTreeNode(w, kid, depth+1)
	}
}

func renderUserInvites(w io.Writer, rep *adminclient.UserInvitesResponse) {
	if rep.Unlimited {
		fmt.Fprintf(w, "user: %s   quota: unlimited (site admin)\n", rep.Handle)
	} else {
		fmt.Fprintf(w, "user: %s   quota: %d   remaining: %d\n", rep.Handle, rep.InviteQuota, rep.Remaining)
	}
	// Impact stats (#172): direct accepted-of-created plus the whole
	// subtree. "created" matches the settings-page copy: with the flow
	// link-first (#176), many invites are only ever generated, never sent.
	// The JSON field is still named "sent" (API surface, not copy).
	fmt.Fprintf(w, "accepted: %d of %d created   invite subtree: %d accepted at any depth\n",
		rep.Accepted, rep.Sent, rep.TransitiveAccepted)
	if len(rep.Invites) == 0 {
		fmt.Fprintln(w, "no invites issued")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "STATUS\tEMAIL\tCREATED\tEXPIRES\tREDEEMED BY")
	for _, inv := range rep.Invites {
		redeemer := ""
		if inv.RedeemedByHandle != "" {
			redeemer = "@" + inv.RedeemedByHandle
		} else if inv.RedeemedBy != "" {
			redeemer = inv.RedeemedBy
		}
		// Link-only invites (#176) have no invitee email on record.
		email := inv.Email
		if email == "" {
			email = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			inv.Status, email, inv.CreatedAt, inv.ExpiresAt, redeemer)
	}
	_ = tw.Flush()
}
