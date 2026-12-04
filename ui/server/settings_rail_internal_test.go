package server

import (
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/ui/views"
)

func TestAccountRailItem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   views.SettingsAccountData
		want string
		tone views.SettingsTone
	}{
		{"connected, posting as you", views.SettingsAccountData{GitHubApp: true, Connected: true, PostAsSelf: true}, "Posting to GitHub as you", views.ToneGreen},
		{"connected, toggle off", views.SettingsAccountData{GitHubApp: true, Connected: true}, "Posting as the GitStack app", views.ToneGray},
		{"not connected", views.SettingsAccountData{GitHubApp: true}, "GitHub not connected", views.ToneAmber},
		// A stale flag without a connection still reads as not connected.
		{"flag without connection", views.SettingsAccountData{GitHubApp: true, PostAsSelf: true}, "GitHub not connected", views.ToneAmber},
		// No GitHub App on the server: nothing to connect, not a problem.
		{"no GitHub App", views.SettingsAccountData{}, "GitHub not set up", views.ToneGray},
		{"no GitHub App, stale token", views.SettingsAccountData{Connected: true, PostAsSelf: true}, "GitHub not set up", views.ToneGray},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := accountRailItem(tc.in)
			if got.Key != "account" || got.Status != tc.want || got.Tone != tc.tone {
				t.Errorf("accountRailItem = %+v; want %q %s", got, tc.want, tc.tone)
			}
		})
	}
}

func TestQueueRailItem(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]string{
		"":                "Until you approve",
		"until_approved":  "Until you approve",
		"author_responds": "When the author responds",
		"while_requested": "Only while requested",
	} {
		got := queueRailItem(views.SettingsQueueData{Mode: mode})
		if got.Key != "queue" || got.Status != want || got.Tone != views.ToneGray {
			t.Errorf("queueRailItem(%q) = %+v; want %q gray", mode, got, want)
		}
	}
}

func TestDevicesRailItem(t *testing.T) {
	t.Parallel()
	row := views.SettingsDeviceRow{}
	for _, tc := range []struct {
		name string
		in   views.SettingsDevicesData
		want string
		tone views.SettingsTone
	}{
		{"none", views.SettingsDevicesData{}, "No devices yet", views.ToneGray},
		{"all recent", views.SettingsDevicesData{Rows: []views.SettingsDeviceRow{row, row, row, row}}, "4 signed in", views.ToneGreen},
		{"one idle", views.SettingsDevicesData{Rows: []views.SettingsDeviceRow{row, row, row, row}, Idle: []views.SettingsDeviceRow{row}}, "4 signed in, 1 idle", views.ToneAmber},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := devicesRailItem(tc.in)
			if got.Key != "devices" || got.Status != tc.want || got.Tone != tc.tone {
				t.Errorf("devicesRailItem = %+v; want %q %s", got, tc.want, tc.tone)
			}
		})
	}
}

func TestDeviceTone(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	for _, tc := range []struct {
		ago  time.Duration
		want views.SettingsTone
	}{
		{4 * time.Minute, views.ToneGreen},
		{time.Hour, views.ToneGreen},
		{2 * time.Hour, views.ToneBlue},
		{30 * day, views.ToneBlue},
		{31 * day, views.ToneGray},
		{89 * day, views.ToneGray},
		{90 * day, views.ToneAmber},
		{400 * day, views.ToneAmber},
	} {
		if got := deviceTone(now.Add(-tc.ago), now); got != tc.want {
			t.Errorf("deviceTone(%v ago) = %s; want %s", tc.ago, got, tc.want)
		}
	}
}

func TestSettingsTimeLabels(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 24, 23, 24, 0, 0, time.UTC)
	for ago, want := range map[time.Duration]string{
		10 * time.Second:     "just now",
		time.Minute:          "1 minute ago",
		4 * time.Minute:      "4 minutes ago",
		2 * time.Hour:        "2 hours ago",
		94 * 24 * time.Hour:  "94 days ago",
		800 * 24 * time.Hour: "2 years ago",
	} {
		if got := settingsAgo(now.Add(-ago), now); got.Text != want {
			t.Errorf("settingsAgo(%v) = %q; want %q", ago, got.Text, want)
		}
	}
	got := settingsAgo(now.Add(-4*time.Minute), now)
	if got.Title != "2026-09-24 23:20 UTC" {
		t.Errorf("title = %q", got.Title)
	}
	if got := settingsDate(time.Date(2026, 8, 2, 9, 0, 0, 0, time.UTC), now).Text; got != "Aug 2" {
		t.Errorf("settingsDate same year = %q", got)
	}
	if got := settingsDate(time.Date(2025, 3, 3, 9, 0, 0, 0, time.UTC), now).Text; got != "Mar 3, 2025" {
		t.Errorf("settingsDate other year = %q", got)
	}
	// settingsSince is relative for the first week, a date after that.
	if got := settingsSince(now.Add(-3*24*time.Hour), now).Text; got != "3 days ago" {
		t.Errorf("settingsSince 3 days = %q", got)
	}
	if got := settingsSince(time.Date(2026, 4, 18, 9, 0, 0, 0, time.UTC), now); got.Text != "Apr 18" || got.Title != "2026-04-18 09:00 UTC" {
		t.Errorf("settingsSince older = %+v", got)
	}
}

func TestInvitesRailItem(t *testing.T) {
	t.Parallel()
	failed := views.SettingsInviteRow{DeliveryStatus: "failed"}
	sent := views.SettingsInviteRow{DeliveryStatus: "sent"}
	for _, tc := range []struct {
		name string
		in   views.SettingsInvitesData
		want string
		tone views.SettingsTone
	}{
		{"normal", views.SettingsInvitesData{Quota: 10, Remaining: 4, Pending: []views.SettingsInviteRow{sent}}, "4 left", views.ToneGray},
		{"email failed", views.SettingsInvitesData{Quota: 10, Remaining: 4, Pending: []views.SettingsInviteRow{sent, failed}}, "4 left, 1 email failed", views.ToneRed},
		{"out", views.SettingsInvitesData{Quota: 10}, "Out of invites", views.ToneAmber},
		{"out and failed", views.SettingsInvitesData{Quota: 10, Pending: []views.SettingsInviteRow{failed}}, "Out of invites, 1 email failed", views.ToneRed},
		{"admin", views.SettingsInvitesData{Unlimited: true}, "Unlimited", views.ToneGray},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := invitesRailItem(tc.in)
			if got.Key != "invites" || got.Status != tc.want || got.Tone != tc.tone {
				t.Errorf("invitesRailItem = %+v; want %q %s", got, tc.want, tc.tone)
			}
		})
	}
}

func TestInviteExpiresIn(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	for in, want := range map[time.Duration]string{
		30 * day:              "expires in 30 days",
		27*day + 12*time.Hour: "expires in 28 days",
		20 * time.Hour:        "expires tomorrow",
		-time.Hour:            "expires today",
	} {
		if got := inviteExpiresIn(now.Add(in), now); got != want {
			t.Errorf("inviteExpiresIn(+%v) = %q; want %q", in, got, want)
		}
	}
}

func TestBillingRailItem(t *testing.T) {
	t.Parallel()
	blue := views.CountUsage{Known: true, Used: "2", Limit: "10", Percent: 20}
	for _, tc := range []struct {
		name string
		in   views.SettingsBillingData
		want string
		tone views.SettingsTone
	}{
		{"pro good standing", views.SettingsBillingData{Enabled: true, State: views.BillingState{Tier: "pro", ManagedBy: "stripe", PeriodEnd: "October 18, 2026"}, Counts: views.NamespaceCounts{Repos: blue}}, "Pro, renews Oct 18", views.ToneGreen},
		{"free", views.SettingsBillingData{Enabled: true, State: views.BillingState{Tier: "free", ManagedBy: "manual"}}, "Free", views.ToneGray},
		{"near a limit", views.SettingsBillingData{Enabled: true, State: views.BillingState{Tier: "pro", ManagedBy: "stripe"}, Counts: views.NamespaceCounts{
			Repos:   views.CountUsage{Known: true, Used: "95", Limit: "100", Percent: 95},
			Members: views.CountUsage{Known: true, Used: "9", Limit: "10", Percent: 90},
		}}, "Pro, repositories 95 of 100", views.ToneAmber},
		{"grace", views.SettingsBillingData{Enabled: true, State: views.BillingState{Tier: "pro", ManagedBy: "stripe", InGrace: true, GraceEnds: "October 30, 2026"}}, "Payment failed, update by Oct 30", views.ToneRed},
		{"frozen", views.SettingsBillingData{Enabled: true, ReadOnly: true, State: views.BillingState{Tier: "free"}, Storage: views.StorageUsage{Known: true, Used: "2 GiB", Limit: "1 GiB", Percent: 100, Over: true}}, "Over storage, repos read only", views.ToneRed},
		{"enterprise", views.SettingsBillingData{Enabled: true, State: views.BillingState{Tier: "max", ManagedBy: "manual"}, Counts: views.NamespaceCounts{Repos: views.CountUsage{Known: true, Used: "34"}}}, "Enterprise", views.ToneGray},
		{"disabled", views.SettingsBillingData{}, "Billing not enabled", views.ToneGray},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := billingRailItem(tc.in)
			if got.Key != "billing" || got.Status != tc.want || got.Tone != tc.tone {
				t.Errorf("billingRailItem = %+v; want %q %s", got, tc.want, tc.tone)
			}
		})
	}
}

func TestOwnedOrgRow(t *testing.T) {
	t.Parallel()
	seats := func(used, limit string, at bool) views.CountUsage {
		return views.CountUsage{Known: true, Used: used, Limit: limit, AtLimit: at}
	}
	for _, tc := range []struct {
		name  string
		state views.BillingState
		seats views.CountUsage
		want  views.SettingsOwnedOrg
	}{
		{"pro", views.BillingState{Tier: "pro", ManagedBy: "stripe", PeriodEnd: "November 2, 2026"}, seats("4", "10", false),
			views.SettingsOwnedOrg{Handle: "o", Tier: "Pro", Line: "4 of 10 seats, renews November 2, 2026", LineTone: views.ToneGray}},
		{"free at limit", views.BillingState{Tier: "free", ManagedBy: "manual"}, seats("3", "3", true),
			views.SettingsOwnedOrg{Handle: "o", Tier: "Free", Line: "3 of 3 members, at the limit", LineTone: views.ToneAmber, Upgrade: true}},
		{"grace", views.BillingState{Tier: "pro", ManagedBy: "stripe", InGrace: true, GraceEnds: "October 12, 2026", HasCustomer: true}, seats("4", "10", false),
			views.SettingsOwnedOrg{Handle: "o", Tier: "Pro", Line: "Payment failed, active until October 12, 2026", LineTone: views.ToneRed, UpdatePayment: true}},
		{"enterprise", views.BillingState{Tier: "max", ManagedBy: "manual"}, views.CountUsage{Known: true, Used: "40"},
			views.SettingsOwnedOrg{Handle: "o", Tier: "Enterprise", Line: "40 members, managed by GitStack", LineTone: views.ToneGray}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ownedOrgRow("o", tc.state, tc.seats); got != tc.want {
				t.Errorf("ownedOrgRow = %+v; want %+v", got, tc.want)
			}
		})
	}
}

func TestFirstOfNextMonth(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"2026-09-24T23:00:00Z": "2026-10-01",
		"2026-12-31T23:59:00Z": "2027-01-01",
	} {
		now, _ := time.Parse(time.RFC3339, in)
		if got := firstOfNextMonth(now).Format("2006-01-02"); got != want {
			t.Errorf("firstOfNextMonth(%s) = %s; want %s", in, got, want)
		}
	}
}

func TestFeedbackStage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   feedback.Item
		want string
	}{
		{"open, no reply", feedback.Item{Status: "open"}, views.FeedbackSent},
		{"open, blank reply", feedback.Item{Status: "open", Response: "  \n"}, views.FeedbackSent},
		{"open, replied", feedback.Item{Status: "open", Response: "Planned."}, views.FeedbackAnswered},
		{"resolved, replied", feedback.Item{Status: "resolved", Response: "Fixed."}, views.FeedbackResolved},
		{"resolved, no reply", feedback.Item{Status: "resolved"}, views.FeedbackResolved},
	} {
		if got := feedbackStage(tc.in); got != tc.want {
			t.Errorf("%s: feedbackStage = %q; want %q", tc.name, got, tc.want)
		}
	}
}

func TestFeedbackRailItem(t *testing.T) {
	t.Parallel()
	item := func(stage string) views.SettingsFeedbackItem { return views.SettingsFeedbackItem{Stage: stage} }
	sent, answered, resolved := item(views.FeedbackSent), item(views.FeedbackAnswered), item(views.FeedbackResolved)
	for _, tc := range []struct {
		name  string
		items []views.SettingsFeedbackItem
		want  string
		tone  views.SettingsTone
	}{
		{"nothing", nil, "Nothing sent yet", views.ToneGray},
		{"open only", []views.SettingsFeedbackItem{sent, sent, resolved}, "2 open", views.ToneGray},
		{"answered", []views.SettingsFeedbackItem{answered, sent, sent, resolved}, "2 open, 1 answered", views.ToneBlue},
		{"answered only", []views.SettingsFeedbackItem{answered, resolved}, "1 answered", views.ToneBlue},
		{"all resolved", []views.SettingsFeedbackItem{resolved, resolved}, "All resolved", views.ToneGreen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := feedbackRailItem(views.SettingsFeedbackData{Items: tc.items})
			if got.Key != "feedback" || got.Status != tc.want || got.Tone != tc.tone {
				t.Errorf("feedbackRailItem = %+v; want %q %s", got, tc.want, tc.tone)
			}
		})
	}
}

func TestMembersRailItem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		seats views.CountUsage
		want  string
		tone  views.SettingsTone
	}{
		{"under 90%", views.CountUsage{Known: true, Used: "4", Limit: "10", Percent: 40}, "4 of 10 seats", views.ToneGreen},
		{"at 90%", views.CountUsage{Known: true, Used: "9", Limit: "10", Percent: 90}, "9 of 10 seats", views.ToneAmber},
		{"at the limit", views.CountUsage{Known: true, Used: "3", Limit: "3", Percent: 100, AtLimit: true}, "3 of 3 seats, at the limit", views.ToneAmber},
		{"no ceiling", views.CountUsage{Known: true, Used: "12"}, "12 seats", views.ToneGreen},
		{"one seat, no ceiling", views.CountUsage{Known: true, Used: "1"}, "1 seat", views.ToneGreen},
		{"unknown", views.CountUsage{}, "Seats unavailable", views.ToneGray},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := membersRailItem(tc.seats)
			if got.Key != "members" || got.Status != tc.want || got.Tone != tc.tone {
				t.Errorf("membersRailItem = %+v; want %q %s", got, tc.want, tc.tone)
			}
		})
	}
}

func TestOrgMemberLock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		role            string
		canManageOwners bool
		owners          int
		want            string
	}{
		{"member", true, 1, ""},
		{"admin", false, 1, ""},
		{"owner", false, 2, views.OrgLockOwner},
		{"owner", false, 1, views.OrgLockOwner}, // the admin lock wins
		{"owner", true, 1, views.OrgLockLastOwner},
		{"owner", true, 2, ""},
	} {
		if got := orgMemberLock(tc.role, tc.canManageOwners, tc.owners); got != tc.want {
			t.Errorf("orgMemberLock(%s, %v, %d) = %q; want %q", tc.role, tc.canManageOwners, tc.owners, got, tc.want)
		}
	}
}

// TestBillingRailItem_Org pins the org page's billing line: the same rules
// as the personal line, plus the plan-unavailable state only an org has.
func TestBillingRailItem_Org(t *testing.T) {
	t.Parallel()
	d := views.SettingsBillingData{Namespace: "acme", Org: true, Enabled: true, PlanUnavailable: true}
	if got := billingRailItem(d); got.Status != "Plan unavailable" || got.Tone != views.ToneGray {
		t.Errorf("unavailable = %+v", got)
	}
	d = views.SettingsBillingData{
		Namespace: "acme", Org: true, Enabled: true,
		State:  views.BillingState{Tier: "pro", ManagedBy: "stripe"},
		Counts: views.NamespaceCounts{Members: views.CountUsage{Known: true, Used: "9", Limit: "10", Percent: 90}},
	}
	if got := billingRailItem(d); got.Status != "Pro, collaborators 9 of 10" || got.Tone != views.ToneAmber {
		t.Errorf("fullest meter = %+v", got)
	}
	d = views.SettingsBillingData{Org: true, Enabled: true, State: views.BillingState{Tier: "pro", ManagedBy: "stripe", InGrace: true, GraceEnds: "October 12, 2026"}}
	if got := billingRailItem(d); got.Status != "Payment failed, update by Oct 12" || got.Tone != views.ToneRed {
		t.Errorf("grace = %+v", got)
	}
}

func TestAccessRailItem(t *testing.T) {
	t.Parallel()
	two := []views.RepoSettingsCollaborator{{Handle: "a"}, {Handle: "b"}}
	for _, tc := range []struct {
		name string
		in   views.RepoSettingsData
		want string
		tone views.SettingsTone
	}{
		{"private, people", views.RepoSettingsData{Visibility: "private", Collaborators: two}, "2 people", views.ToneGreen},
		{"one person", views.RepoSettingsData{Visibility: "private", Collaborators: two[:1]}, "1 person", views.ToneGreen},
		{"no collaborators", views.RepoSettingsData{Visibility: "private"}, "No collaborators", views.ToneGray},
		{"public", views.RepoSettingsData{Visibility: "public", Collaborators: two}, "Public, 2 people", views.ToneGreen},
		{"public, nobody", views.RepoSettingsData{Visibility: "public"}, "Public, no collaborators", views.ToneGray},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := accessRailItem(tc.in)
			if got.Key != "access" || got.Status != tc.want || got.Tone != tc.tone {
				t.Errorf("accessRailItem = %+v; want %q %s", got, tc.want, tc.tone)
			}
		})
	}
}
