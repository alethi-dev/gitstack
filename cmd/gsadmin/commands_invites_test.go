package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gsadmin/adminclient"
)

func TestRenderUserInvitesIncludesTransitiveStats(t *testing.T) {
	var buf bytes.Buffer
	renderUserInvites(&buf, &adminclient.UserInvitesResponse{
		Handle: "alice", InviteQuota: 10, Remaining: 7,
		Sent: 3, Accepted: 2, TransitiveAccepted: 5,
		Invites: []adminclient.UserInviteRow{
			{ULID: "01A", Email: "b@example.com", Status: "accepted", RedeemedByHandle: "bea"},
		},
	})
	out := buf.String()
	if !strings.Contains(out, "accepted: 2 of 3 created") {
		t.Errorf("missing direct stats; out=%s", out)
	}
	if !strings.Contains(out, "invite subtree: 5 accepted at any depth") {
		t.Errorf("missing transitive stat; out=%s", out)
	}
	if !strings.Contains(out, "@bea") {
		t.Errorf("missing redeemer handle; out=%s", out)
	}
}

// TestRenderUserInvitesLinkOnlyEmailDash: a link-only invite (#176) has no
// email on record; the table renders a dash instead of a blank cell.
func TestRenderUserInvitesLinkOnlyEmailDash(t *testing.T) {
	var buf bytes.Buffer
	renderUserInvites(&buf, &adminclient.UserInvitesResponse{
		Handle: "alice", InviteQuota: 10, Remaining: 9,
		Invites: []adminclient.UserInviteRow{
			{ULID: "01A", Email: "", Status: "pending"},
		},
	})
	out := buf.String()
	if !strings.Contains(out, "pending") || !strings.Contains(out, "-") {
		t.Errorf("link-only row missing dash placeholder; out=%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "pending") && !strings.Contains(line, "-") {
			t.Errorf("pending row lacks email dash; line=%q", line)
		}
	}
}

func TestRenderInvitesTreeIndentsByDepth(t *testing.T) {
	var buf bytes.Buffer
	renderInvitesTree(&buf, &adminclient.InvitesTreeResponse{
		TotalInvited: 3,
		Roots: []*adminclient.InviteTreeNode{
			{
				ULID: "01A", Handle: "alice",
				Invited: []*adminclient.InviteTreeNode{
					{
						ULID: "01B", Handle: "bea",
						Invited: []*adminclient.InviteTreeNode{{ULID: "01D", Handle: "dana"}},
					},
					{ULID: "01C", Handle: "cal"},
				},
			},
		},
	})
	want := "invited accounts: 3\n@alice\n  @bea\n    @dana\n  @cal\n"
	if got := buf.String(); got != want {
		t.Errorf("tree output = %q; want %q", got, want)
	}
}

func TestRenderInvitesTreeEmptyForest(t *testing.T) {
	var buf bytes.Buffer
	renderInvitesTree(&buf, &adminclient.InvitesTreeResponse{})
	out := buf.String()
	if !strings.Contains(out, "invited accounts: 0") || !strings.Contains(out, "no invite-admitted accounts") {
		t.Errorf("empty forest output = %q", out)
	}
}
