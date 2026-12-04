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

// orgCommand groups the org-namespace membership verbs. Orgs are first-class
// accounts: members with roles live in GitStack (seeded and synced from
// GitHub installations, managed here or on the org settings page), and the
// seat count is COUNT(org_members). All verbs are HTTP-only (they hit the
// server's admin API), like the plan verbs — the server enforces the
// last-owner guard so support tooling cannot strand an org.
func orgCommand() *cli.Command {
	return &cli.Command{
		Name:  "org",
		Usage: "Inspect or manage an org namespace's members",
		Commands: []*cli.Command{
			{
				Name:      "members",
				Usage:     "List an org's members, roles, and seat count",
				ArgsUsage: "<org-handle>",
				Action:    runOrgMembers,
			},
			{
				Name:  "member",
				Usage: "Manage a single org member",
				Commands: []*cli.Command{
					{
						Name:      "add",
						Usage:     "Add a user to an org by GitStack handle",
						ArgsUsage: "<org-handle> <user-handle>",
						Flags: []cli.Flag{
							&cli.StringFlag{Name: "role", Value: "member", Usage: "role to grant: owner, admin, or member"},
						},
						Action: runOrgMemberAdd,
					},
					{
						Name:      "remove",
						Usage:     "Remove a member from an org",
						ArgsUsage: "<org-handle> <user-handle>",
						Action:    runOrgMemberRemove,
					},
					{
						Name:      "set-role",
						Usage:     "Change an org member's role",
						ArgsUsage: "<org-handle> <user-handle> <owner|admin|member>",
						Action:    runOrgMemberSetRole,
					},
				},
			},
		},
	}
}

// orgMemberArgs parses the "<org-handle> <user-handle>" positional pair.
func orgMemberArgs(c *cli.Command) (org, handle string, err error) {
	org = strings.TrimSpace(c.Args().First())
	handle = strings.TrimSpace(c.Args().Get(1))
	if org == "" || handle == "" {
		return "", "", fmt.Errorf("usage: gsadmin org member %s <org-handle> <user-handle>%s", c.Name, orgMemberExtraArgs(c.Name))
	}
	return org, handle, nil
}

func orgMemberExtraArgs(verb string) string {
	if verb == "set-role" {
		return " <owner|admin|member>"
	}
	return ""
}

// orgMemberErr maps the admin API's error codes onto operator-friendly
// messages; unknown codes pass through unchanged.
func orgMemberErr(err error, org, handle string) error {
	switch {
	case adminclient.IsErrorCode(err, "org_not_found"):
		return fmt.Errorf("no such org: %s", org)
	case adminclient.IsErrorCode(err, "user_not_found"):
		return fmt.Errorf("no such user: %s", handle)
	case adminclient.IsErrorCode(err, "member_not_found"):
		return fmt.Errorf("%s is not a member of %s", handle, org)
	case adminclient.IsErrorCode(err, "member_exists"):
		return fmt.Errorf("%s is already a member of %s", handle, org)
	case adminclient.IsErrorCode(err, "last_owner"):
		return fmt.Errorf("refusing: %s is the last owner of %s (an org must keep at least one owner)", handle, org)
	case adminclient.IsErrorCode(err, "bad_role"):
		return fmt.Errorf("role must be one of: owner, admin, member")
	}
	return err
}

func runOrgMembers(ctx context.Context, c *cli.Command) error {
	org := strings.TrimSpace(c.Args().First())
	if org == "" {
		return fmt.Errorf("usage: gsadmin org members <org-handle>")
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	resp, err := cl.OrgMembers(ctx, org)
	if err != nil {
		return orgMemberErr(err, org, "")
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, resp)
	}
	renderOrgMembers(w, resp)
	return nil
}

func renderOrgMembers(w io.Writer, resp *adminclient.OrgMembersResponse) {
	fmt.Fprintf(w, "%s: %d %s\n", resp.Org, resp.SeatCount, pluralSeats(resp.SeatCount))
	if len(resp.Members) == 0 {
		fmt.Fprintln(w, "no members")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "HANDLE\tROLE\tSINCE")
	for _, m := range resp.Members {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", m.Handle, m.Role, shortDate(m.CreatedAt))
	}
	tw.Flush()
}

func pluralSeats(n int) string {
	if n == 1 {
		return "seat"
	}
	return "seats"
}

func runOrgMemberAdd(ctx context.Context, c *cli.Command) error {
	org, handle, err := orgMemberArgs(c)
	if err != nil {
		return err
	}
	role := strings.TrimSpace(c.String("role"))
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	m, err := cl.AddOrgMember(ctx, org, handle, role)
	if err != nil {
		return orgMemberErr(err, org, handle)
	}
	if c.Bool("json") {
		return printJSON(outWriter(c), m)
	}
	okf(c, "added %s to %s as %s", handle, org, m.Role)
	return nil
}

func runOrgMemberRemove(ctx context.Context, c *cli.Command) error {
	org, handle, err := orgMemberArgs(c)
	if err != nil {
		return err
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	if err := cl.RemoveOrgMember(ctx, org, handle); err != nil {
		return orgMemberErr(err, org, handle)
	}
	okf(c, "removed %s from %s", handle, org)
	return nil
}

func runOrgMemberSetRole(ctx context.Context, c *cli.Command) error {
	org, handle, err := orgMemberArgs(c)
	if err != nil {
		return err
	}
	role := strings.TrimSpace(c.Args().Get(2))
	if role == "" {
		return fmt.Errorf("usage: gsadmin org member set-role <org-handle> <user-handle> <owner|admin|member>")
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	m, err := cl.SetOrgMemberRole(ctx, org, handle, role)
	if err != nil {
		return orgMemberErr(err, org, handle)
	}
	if c.Bool("json") {
		return printJSON(outWriter(c), m)
	}
	okf(c, "set %s role in %s to %s", handle, org, m.Role)
	return nil
}
