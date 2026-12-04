package server

import (
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/usageping"
	"github.com/alethi-dev/gitstack/ui/views"
)

// adminAuditText is a row's sentence as it reads.
func adminAuditText(r views.AdminAuditRow) string {
	var b strings.Builder
	b.WriteString(r.Actor.Text + " ")
	for _, p := range r.Says {
		b.WriteString(p.Text)
	}
	return b.String()
}

// Each action the admin web and gsadmin write reads as one sentence.
func TestAdminAuditSentences(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		e    adminstate.AuditEntry
		want string
	}{
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "user.patch", TargetType: "user", TargetID: "ops", Args: `{"is_admin":true}`}, "@grindlemire made @ops an admin"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "user.patch", TargetType: "user", TargetID: "ops", Args: `{"is_admin":false}`}, "@grindlemire removed @ops as an admin"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "user.patch", TargetType: "user", TargetID: "ops", Args: `{"disabled":true,"is_admin":false}`}, "@grindlemire removed @ops as an admin and disabled @ops"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "user.patch", TargetType: "user", TargetID: "ops", Args: `{"invite_quota":5}`}, "@grindlemire set the invite quota of @ops to 5"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "user.logout", TargetType: "user", TargetID: "robin-acme"}, "@grindlemire signed @robin-acme out everywhere"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "user.logout", TargetType: "user", TargetID: "grindlemire", Args: `{"kept_session":true}`}, "@grindlemire signed @grindlemire out everywhere else"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "user.delete", TargetType: "user", TargetID: "spam"}, "@grindlemire deleted @spam"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "user.create", TargetType: "user", TargetID: "ops", Args: `{"is_admin":false}`}, "@grindlemire created @ops"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "user.create", TargetType: "user", TargetID: "ops", Args: `{"is_admin":true}`}, "@grindlemire created @ops as a site admin"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "feedback.resolve", TargetType: "feedback", TargetID: "F14"}, "@grindlemire resolved feedback F14"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "feedback.respond", TargetType: "feedback", TargetID: "F14"}, "@grindlemire responded to feedback F14"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "org.member.add", TargetType: "org", TargetID: "acme", Args: `{"handle":"maya","role":"owner"}`}, "@grindlemire added @maya to acme as an owner"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "org.member.set_role", TargetType: "org", TargetID: "acme", Args: `{"handle":"maya","role":"member"}`}, "@grindlemire made @maya a member of acme"},
		{adminstate.AuditEntry{Actor: "github-org-sync", Action: "org.member.github_remove", TargetType: "org", TargetID: "acme", Args: `{"handle":"maya","reason":"not_member","via":"webhook"}`}, "The GitHub org sync removed @maya from acme, who left the GitHub org"},
		{adminstate.AuditEntry{Actor: "github-org-sync", Action: "org.member.github_remove", TargetType: "org", TargetID: "acme", Args: `{"handle":"maya","reason":"not_admin","via":"sweep"}`}, "The GitHub org sync removed @maya from acme, who is no longer an admin of the GitHub org"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "repo.grant", TargetType: "repo", TargetID: "acme/api", Args: `{"user":"maya","role":"write"}`}, "@grindlemire gave @maya write access to acme/api"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "repo.github_link.set", TargetType: "repo", TargetID: "acme/api", Args: `{"owner":"acme","repo":"api"}`}, "@grindlemire linked acme/api to GitHub"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "repo.restore_main", TargetType: "repo", TargetID: "acme/api", Args: `{"sha":"0123456789abcdef"}`}, "@grindlemire restored the default branch of acme/api to 0123456"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "review.checks_override", TargetType: "review", TargetID: "R12", Args: `{"repo":"acme/api"}`}, "@grindlemire landed R12 in acme/api past its checks"},
		{adminstate.AuditEntry{Actor: "0000000000000000000AREVERT", Action: "autorevert.land", TargetType: "review", TargetID: "R12", Args: `{"repo":"acme/api"}`}, "Auto-revert reverted R12 in acme/api"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "plan.set", TargetType: "namespace", TargetID: "acme", Args: `{"tier":"max"}`}, "@grindlemire put acme on Enterprise"},
		{adminstate.AuditEntry{Actor: "stripe-sweeper", Action: "plan.grace_expired", TargetType: "namespace", TargetID: "acme"}, "The billing sweep ended the grace period of acme"},
		{adminstate.AuditEntry{Actor: "seat-sync", Action: "billing.seats_synced", TargetType: "namespace", TargetID: "acme", Args: `{"from":3,"to":4}`}, "The seat sync synced the seats of acme from 3 to 4"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "storage.pause_deletes", TargetType: "storage", TargetID: "deletes"}, "@grindlemire paused storage deletes"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "server_settings_set", TargetType: "server", TargetID: "settings", Args: `{"settings":["signup_mode"]}`}, "@grindlemire changed who can sign up"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "server_settings_set", TargetType: "server", TargetID: "settings", Args: `{"settings":["gh_app_id","gh_app_slug"]}`}, "@grindlemire changed the GitHub App"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "integration.connect", TargetType: "repo", TargetID: "01JREPO", Args: `{"repo":"acme/api","kind":"buildkite"}`}, "@grindlemire connected Buildkite to acme/api"},
		{adminstate.AuditEntry{Action: "integration.creator_not_admin", TargetType: "repo", TargetID: "01JREPO", Args: `{"repo":"acme/api","credential":"token"}`}, "GitStack refused a CI token for acme/api: its creator no longer administers it"},
		{adminstate.AuditEntry{Action: "integration.creator_not_admin", TargetType: "repo", TargetID: "01JREPO", Args: `{"repo":"acme/api","credential":"signing_secret"}`}, "GitStack refused a CI signing secret for acme/api: its creator no longer administers it"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "demo.reseed", TargetType: "repo", TargetID: "demo/acme-pay"}, "@grindlemire reseeded the demo"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "cli_login.approve", TargetType: "device", TargetID: "01JDEV"}, "@grindlemire signed in to gs"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "auth.method_add", TargetType: "user", TargetID: "01JUSER", Args: `{"method":"passkey"}`}, "@grindlemire added a passkey sign-in"},
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "auth.login_link", TargetType: "user", TargetID: "01JUSER", Args: `{"handle":"ops"}`}, "@grindlemire made a sign-in link for @ops"},
		// An action this file does not know reads as its raw name.
		{adminstate.AuditEntry{Actor: "grindlemire", Action: "widget.frob", TargetType: "widget", TargetID: "w1"}, "@grindlemire widget.frob on widget w1"},
		{adminstate.AuditEntry{Action: "widget.frob"}, "GitStack widget.frob"},
	} {
		rows := adminAuditRows([]adminstate.AuditEntry{tc.e}, time.Now())
		if got := adminAuditText(rows[0]); got != tc.want {
			t.Errorf("%s = %q; want %q", tc.e.Action, got, tc.want)
		}
		if strings.ContainsAny(adminAuditText(rows[0]), "—–") {
			t.Errorf("%s has a dash", tc.e.Action)
		}
	}
}

// The sentence marks handles and repos for the bright ink and ids for
// mono; the row carries its age, time and raw target.
func TestAdminAuditRowParts(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	rows := adminAuditRows([]adminstate.AuditEntry{
		{ID: "a1", Actor: "grindlemire", Action: "feedback.archive", TargetType: "feedback", TargetID: "F14", CreatedAt: "2026-11-27T12:00:00Z"},
		{ID: "a2", Actor: "dev", Action: "auth.reauth", TargetType: "user", TargetID: "01JUSER"},
	}, now)
	r := rows[0]
	if !r.Actor.Em || r.When != "2d ago" || r.At != "2026-11-27 12:00 UTC" || r.Target != "feedback F14" || r.SignIn {
		t.Errorf("row = %+v", r)
	}
	if last := r.Says[len(r.Says)-1]; last.Text != "F14" || !last.Mono {
		t.Errorf("feedback id part = %+v; want mono", last)
	}
	if !rows[1].SignIn || rows[1].When != "" {
		t.Errorf("auth row = %+v; want a sign-in with no time", rows[1])
	}
}

func TestAdminLast24h(t *testing.T) {
	t.Parallel()
	if adminLast24h(nil) != nil {
		t.Error("errors not read: want the section hidden")
	}
	cells := adminLast24h(&usageping.Errors{
		HTTP5xx: 3,
		JobErrors: map[string]int64{
			"mirror.push": 1, "storage.audit": 2, "reconcile": 2,
		},
	})
	want := []views.AdminStatCell{
		{Label: "Server errors", Value: "3", Note: "HTTP 5xx", Tone: "warn"},
		{Label: "Panics", Value: "0", Note: "recovered"},
		{Label: "Job errors", Value: "5", Note: "reconcile", Tone: "warn"},
		{Label: "Mirror pushes failed", Value: "0", Note: "GitHub"},
		{Label: "Emails failed", Value: "0", Note: "Resend"},
	}
	for i, c := range cells {
		if c != want[i] {
			t.Errorf("cell %d = %+v; want %+v", i, c, want[i])
		}
	}
	if got := adminLast24h(&usageping.Errors{})[2].Note; got != "background" {
		t.Errorf("no job errors: note = %q; want background", got)
	}
}

// Admin actions leave out sign-ins and the CI connectors' own rows.
func TestAdminAuditAdminAction(t *testing.T) {
	t.Parallel()
	for action, want := range map[string]bool{
		"user.patch": true, "feedback.resolve": true, "repo.grant": true,
		"auth.reauth": false, "cli_login.approve": false,
		"integration.push": false, "integration.connect": false,
	} {
		if got := adminAuditAdminAction(action); got != want {
			t.Errorf("%s = %v; want %v", action, got, want)
		}
	}
}
