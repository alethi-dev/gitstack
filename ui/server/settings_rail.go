package server

import (
	"path"
	"strconv"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The /settings status rail. Every section gets one line and one dot color,
// computed here from the same data the section renders, so the rail can
// never disagree with the section beside it. The approved copy for every
// state lives in these functions and nowhere else.
//
// When a section qualifies for more than one line, the most urgent tone
// wins: red (broken, act now), then amber (needs attention soon), then blue
// (something new for you), then green (all good), then gray (nothing to do).

// accountRailItem is the Account line: whether GitHub is connected, and if so
// who GitStack posts to GitHub as.
func accountRailItem(a views.SettingsAccountData) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: "account", Label: "Account"}
	switch {
	case !a.GitHubApp:
		it.Status, it.Tone = "GitHub not set up", views.ToneGray
	case !a.Connected:
		it.Status, it.Tone = "GitHub not connected", views.ToneAmber
	case a.PostAsSelf:
		it.Status, it.Tone = "Posting to GitHub as you", views.ToneGreen
	default:
		it.Status, it.Tone = "Posting as the GitStack app", views.ToneGray
	}
	return it
}

// signInRailItem is the Sign-in methods line: how many of the viewer's
// methods work here. One is amber (losing it locks the account out), two
// or more green, none red.
func signInRailItem(d views.SettingsSignInData) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: signInSection, Label: "Sign-in methods"}
	var working []views.SettingsSignInRow
	for _, row := range d.Rows {
		if row.Works {
			working = append(working, row)
		}
	}
	switch len(working) {
	case 0:
		it.Status, it.Tone = "No working method", views.ToneRed
	case 1:
		it.Status, it.Tone = working[0].Label+" only", views.ToneAmber
	default:
		it.Status, it.Tone = strconv.Itoa(len(working))+" methods", views.ToneGreen
	}
	return it
}

// profileRailItem is the Profile line: what the profile chart opens on. A
// preference, so the dot stays gray.
func profileRailItem(d views.SettingsProfileData) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: "profile", Label: "Profile", Tone: views.ToneGray, Status: "Chart opens on Activity"}
	if d.ChartMode == "commits" {
		it.Status = "Chart opens on Commits"
	}
	return it
}

// commitRailItem is the Commit identity line: what kind of email the
// viewer's commits carry. A preference, so the dot stays gray.
func commitRailItem(d views.SettingsCommitData) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: commitSection, Label: "Commit identity", Tone: views.ToneGray, Status: "GitStack noreply"}
	for _, c := range d.Choices {
		if c.Address == d.Email {
			it.Status = c.Kind
		}
	}
	return it
}

// queueRailItem is the Queue line: how long GitHub PRs stay in the queue.
// Every choice is a preference, not a problem, so the dot stays gray.
func queueRailItem(d views.SettingsQueueData) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: "queue", Label: "Queue", Tone: views.ToneGray}
	switch users.PRQueueMode(d.Mode) {
	case users.PRQueueAuthorResponds:
		it.Status = "When the author responds"
	case users.PRQueueWhileRequested:
		it.Status = "Only while requested"
	default:
		it.Status = "Until you approve"
	}
	return it
}

// devicesRailItem is the Devices line: how many machines are signed in, and
// how many of those have sat unused for 90 days or more.
func devicesRailItem(d views.SettingsDevicesData) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: "devices", Label: "Devices"}
	n := strconv.Itoa(len(d.Rows)) + " signed in"
	switch {
	case len(d.Rows) == 0:
		it.Status, it.Tone = "No devices yet", views.ToneGray
	case len(d.Idle) > 0:
		it.Status, it.Tone = n+", "+strconv.Itoa(len(d.Idle))+" idle", views.ToneAmber
	default:
		it.Status, it.Tone = n, views.ToneGreen
	}
	return it
}

// invitesRailItem is the Invites line: invites left (or Unlimited for site
// admins, or Out of invites), plus any pending invite whose email bounced,
// which is the one thing here that needs action now.
func invitesRailItem(d views.SettingsInvitesData) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: "invites", Label: "Invites", Tone: views.ToneGray}
	switch {
	case d.Unlimited:
		it.Status = "Unlimited"
	case d.Exhausted():
		it.Status, it.Tone = "Out of invites", views.ToneAmber
	default:
		it.Status = strconv.Itoa(d.Remaining) + " left"
	}
	failed := 0
	for _, row := range d.Pending {
		if row.DeliveryStatus == "failed" {
			failed++
		}
	}
	if failed > 0 {
		it.Status += ", " + strconv.Itoa(failed) + " email failed"
		it.Tone = views.ToneRed
	}
	return it
}

// billingRailItem is the Plan and billing line. In order of urgency: a failed
// payment in its grace period, a storage freeze (or storage over its cap), the
// fullest usage meter once it reaches 90%, then the plan in good standing.
func billingRailItem(d views.SettingsBillingData) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: "billing", Label: "Plan and billing"}
	if !d.Enabled {
		it.Status, it.Tone = "Billing not enabled", views.ToneGray
		return it
	}
	if d.PlanUnavailable {
		it.Status, it.Tone = "Plan unavailable", views.ToneGray
		return it
	}
	tier := planTierLabel(d.State.Tier)
	rows := views.SettingsUsageRows(d)
	var fullest *views.SettingsUsageRow
	storageOver := false
	for i := range rows {
		r := &rows[i]
		if r.Key == "storage" && r.Over {
			storageOver = true
		}
		if r.Tone == views.ToneBlue || !r.Limited {
			continue
		}
		if fullest == nil || r.Percent > fullest.Percent {
			fullest = r
		}
	}
	switch {
	case d.State.InGrace:
		it.Status, it.Tone = "Payment failed, update by "+shortBillingDate(d.State.GraceEnds), views.ToneRed
	case d.ReadOnly:
		it.Status, it.Tone = "Over storage, repos read only", views.ToneRed
	case storageOver:
		it.Status, it.Tone = "Over storage", views.ToneRed
	case fullest != nil:
		it.Status, it.Tone = tier+", "+fullest.Short+" "+fullest.Figure, views.ToneAmber
	case d.State.IsFree():
		it.Status, it.Tone = tier, views.ToneGray
	case d.State.IsStripeManaged():
		it.Status, it.Tone = tier, views.ToneGreen
		if d.State.PeriodEnd != "" {
			it.Status += ", renews " + shortBillingDate(d.State.PeriodEnd)
		}
	default:
		it.Status, it.Tone = tier, views.ToneGray
	}
	return it
}

// shortBillingDate trims a billing date as BillingState formats it ("October
// 18, 2026") to the rail's "Oct 18". Anything it cannot parse passes through.
func shortBillingDate(s string) string {
	t, err := time.Parse("January 2, 2006", s)
	if err != nil {
		return s
	}
	return t.Format("Jan 2")
}

// feedbackRailItem is the Feedback line. "Answered" (an open item carrying a
// GitStack reply) is the something-new-for-you case, so it is the blue one.
func feedbackRailItem(d views.SettingsFeedbackData) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: "feedback", Label: "Feedback", Tone: views.ToneGray}
	open, answered := 0, 0
	for _, item := range d.Items {
		switch item.Stage {
		case views.FeedbackSent:
			open++
		case views.FeedbackAnswered:
			answered++
		}
	}
	switch {
	case len(d.Items) == 0:
		it.Status = "Nothing sent yet"
	case open == 0 && answered == 0:
		it.Status, it.Tone = "All resolved", views.ToneGreen
	case answered > 0:
		it.Status, it.Tone = strconv.Itoa(answered)+" answered", views.ToneBlue
		if open > 0 {
			it.Status = strconv.Itoa(open) + " open, " + it.Status
		}
	default:
		it.Status = strconv.Itoa(open) + " open"
	}
	return it
}

// membersRailItem is the org page's Members line: seats used against the
// plan's member ceiling. Green under 90%; amber from 90%, saying so once the
// org is at the limit; gray when the count could not be read.
func membersRailItem(seats views.CountUsage) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: "members", Label: "Members"}
	switch {
	case !seats.Known:
		it.Status, it.Tone = "Seats unavailable", views.ToneGray
	case seats.Limit == "":
		it.Status, it.Tone = seats.Used+" "+seatWord(seats.Used), views.ToneGreen
	case seats.AtLimit || seats.Percent >= 90:
		it.Status, it.Tone = seats.Used+" of "+seats.Limit+" seats", views.ToneAmber
		if seats.AtLimit {
			it.Status += ", at the limit"
		}
	default:
		it.Status, it.Tone = seats.Used+" of "+seats.Limit+" seats", views.ToneGreen
	}
	return it
}

// seatWord is "seat" for a count of one, "seats" otherwise.
func seatWord(used string) string {
	if used == "1" {
		return "seat"
	}
	return "seats"
}

// accessRailItem is the repo page's Access line: how many people hold a
// grant. A public repo says so first, since anyone can read it whatever the
// list holds.
func accessRailItem(d views.RepoSettingsData) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: "access", Label: "Access", Tone: views.ToneGreen}
	n := len(d.Collaborators)
	people := strconv.Itoa(n) + " people"
	if n == 1 {
		people = "1 person"
	}
	public := d.Visibility == "public"
	switch {
	case public && n == 0:
		it.Status, it.Tone = "Public, no collaborators", views.ToneGray
	case public:
		it.Status = "Public, " + people
	case n == 0:
		it.Status, it.Tone = "No collaborators", views.ToneGray
	default:
		it.Status = people
	}
	return it
}

// blockedRailItem is the Blocked section's rail entry: how many users are
// blocked.
func blockedRailItem(b *views.RepoSettingsBlocks) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: blockedSection, Label: "Blocked", Tone: views.ToneGray, Status: "No one blocked"}
	switch n := len(b.Users); {
	case n == 1:
		it.Status, it.Tone = "1 user", views.ToneAmber
	case n > 1:
		it.Status, it.Tone = strconv.Itoa(n)+" users", views.ToneAmber
	}
	return it
}

// dangerRailItem is the repo page's Danger zone line, shown only to viewers
// who may delete the repository.
func dangerRailItem(archived bool) views.SettingsRailItem {
	if archived {
		return views.SettingsRailItem{Key: "danger", Label: "Danger zone", Status: "Archived", Tone: views.ToneAmber}
	}
	return views.SettingsRailItem{Key: "danger", Label: "Danger zone", Status: "Rename, archive, delete", Tone: views.ToneGray}
}

// policyRailItem is the Landing policy section's rail entry: the LGTMs and
// checks every land needs, or that the policy file is broken, and whether a
// policy change is waiting to land.
func policyRailItem(p *views.RepoSettingsPolicy) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: "policy", Label: "Landing policy", Tone: views.ToneGreen}
	if p.Invalid != "" {
		file := "policy.toml"
		if p.InvalidFile != "" {
			file = path.Base(p.InvalidFile)
		}
		it.Status, it.Tone = file+" is invalid", views.ToneRed
		return it
	}
	if p.ScriptFileURL != "" {
		it.Status = "Rules in policy.star"
		if p.PendingReviewID != "" {
			it.Status += ", 1 change pending"
			it.Tone = views.ToneAmber
		}
		return it
	}
	lgtms := strconv.Itoa(p.MinLGTMs) + " LGTMs"
	if p.MinLGTMs == 1 {
		lgtms = "1 LGTM"
	}
	checks := "no checks"
	switch n := len(p.Checks); {
	case !p.ChecksEnabled:
	case n == 1:
		checks = "1 check"
	default:
		checks = strconv.Itoa(n) + " checks"
	}
	it.Status = lgtms + ", " + checks
	if p.PolicyFileURL == "" {
		it.Tone = views.ToneGray
	}
	if p.PendingReviewID != "" {
		it.Status += ", 1 change pending"
		it.Tone = views.ToneAmber
	}
	return it
}
