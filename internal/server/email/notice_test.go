package email

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

var noticeAt = time.Date(2026, 11, 21, 14, 3, 0, 0, time.UTC)

// noSlop fails on copy the house style rules out: em dashes and en dashes.
func noSlop(t *testing.T, what string, msg Message) {
	t.Helper()
	for _, part := range []string{msg.Subject, msg.Text, msg.HTML} {
		if strings.ContainsAny(part, "\u2014\u2013") {
			t.Errorf("%s: has an em or en dash: %q", what, part)
		}
	}
}

func TestRenderNoticeEscapesAndStrips(t *testing.T) {
	msg, err := RenderNotice(Notice{
		To:          " ada@example.com ",
		Subject:     "Hello\r\nBcc: evil@example.com",
		Heading:     "Hi <b>there</b>",
		Paragraphs:  []string{"line one", "", "two\nlines"},
		ButtonLabel: "Open",
		ButtonURL:   "https://gitstack.example/settings",
		Footer:      "footer",
	})
	if err != nil {
		t.Fatal(err)
	}
	if msg.To != "ada@example.com" || msg.Subject != "HelloBcc: evil@example.com" {
		t.Errorf("to/subject = %q / %q", msg.To, msg.Subject)
	}
	if strings.Contains(msg.HTML, "<b>there</b>") || !strings.Contains(msg.HTML, "Hi &lt;b&gt;there&lt;/b&gt;") {
		t.Error("heading not escaped in the HTML part")
	}
	for _, want := range []string{"line one", "twolines", "Open:\nhttps://gitstack.example/settings", "footer"} {
		if !strings.Contains(msg.Text, want) {
			t.Errorf("text part missing %q:\n%s", want, msg.Text)
		}
	}
	if !strings.Contains(msg.HTML, `href="https://gitstack.example/settings"`) {
		t.Error("button link missing from the HTML part")
	}
}

func TestRenderNoticeRefusesBadInput(t *testing.T) {
	for name, n := range map[string]Notice{
		"no recipient":   {Subject: "s", Heading: "h"},
		"no heading":     {To: "a@b.c", Subject: "s"},
		"half a button":  {To: "a@b.c", Subject: "s", Heading: "h", ButtonLabel: "Go"},
		"relative link":  {To: "a@b.c", Subject: "s", Heading: "h", ButtonLabel: "Go", ButtonURL: "/settings"},
		"javascript url": {To: "a@b.c", Subject: "s", Heading: "h", ButtonLabel: "Go", ButtonURL: "javascript:alert(1)"},
	} {
		if _, err := RenderNotice(n); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestMaskEmail(t *testing.T) {
	for in, want := range map[string]string{
		"jane@example.com": "j***@example.com",
		"j@example.com":    "j***@example.com",
		"élise@example.fr": "é***@example.fr",
		"nonsense":         "***",
	} {
		if got := MaskEmail(in); got != want {
			t.Errorf("MaskEmail(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestRenderSecurityEveryKind(t *testing.T) {
	const settings = "https://gitstack.example/settings#sign-in"
	for _, tc := range []struct {
		kind    SecurityKind
		detail  string
		left    int
		subject string
		says    []string
	}{
		{PasskeyAdded, "Laptop", 0, "A passkey was added to your GitStack account", []string{`A passkey named "Laptop" was added to @joel on November 21, 2026 at 2:03 PM UTC.`, "remove the passkey"}},
		{PasskeyRemoved, "Laptop", 0, "A passkey was removed from your GitStack account", []string{`The passkey "Laptop" was removed`, "If this wasn't you"}},
		{SignInAdded, "GitHub (@octo)", 0, "A sign-in method was added to your GitStack account", []string{"GitHub (@octo) can now sign in to @joel"}},
		{SignInRemoved, "GitHub (@octo)", 0, "A sign-in method was removed from your GitStack account", []string{"GitHub (@octo) can no longer sign in to @joel"}},
		{RecoveryCodeUsed, "", 9, "A recovery code was used on your GitStack account", []string{"9 codes are left.", "someone has your recovery codes"}},
		{RecoveryCodeUsed, "", 1, "A recovery code was used on your GitStack account", []string{"1 code is left."}},
		{RecoveryCodesMade, "", 0, "New recovery codes for your GitStack account", []string{"The old codes no longer work."}},
		{ContactEmailMoved, "j***@example.com", 0, "Your GitStack contact email changed", []string{"changed to j***@example.com", "change it back"}},
		{ContactEmailSet, "", 0, "This is now your GitStack contact email", []string{"this address became the contact email for @joel"}},
		{AccountDeleted, "", 0, "Your GitStack account was deleted", []string{"The GitStack account @joel on gitstack.example was deleted", "contact the people who run gitstack.example."}},
	} {
		msg, err := RenderSecurity("joel@example.com", Security{
			Kind: tc.kind, Handle: "joel", At: noticeAt, Detail: tc.detail, Left: tc.left,
			Host: "gitstack.example", SettingsURL: settings,
		})
		if err != nil {
			t.Fatalf("kind %d: %v", tc.kind, err)
		}
		if msg.Subject != tc.subject || msg.To != "joel@example.com" {
			t.Errorf("kind %d: subject %q to %q", tc.kind, msg.Subject, msg.To)
		}
		for _, want := range tc.says {
			if !strings.Contains(msg.Text, want) {
				t.Errorf("kind %d: text missing %q:\n%s", tc.kind, want, msg.Text)
			}
		}
		// The button opens the settings page (none once the account is
		// gone), and every link stays on the server: nothing acts by
		// itself.
		hasLink := strings.Contains(msg.Text, settings)
		if hasLink == (tc.kind == AccountDeleted) {
			t.Errorf("kind %d: settings link present = %v", tc.kind, hasLink)
		}
		for _, m := range regexp.MustCompile(`href="([^"]*)"`).FindAllStringSubmatch(msg.HTML, -1) {
			if m[1] != settings && m[1] != "https://gitstack.example" {
				t.Errorf("kind %d: link %q", tc.kind, m[1])
			}
		}
		noSlop(t, msg.Subject, msg)
	}
}

func TestRenderSecurityUnknownLeft(t *testing.T) {
	msg, err := RenderSecurity("joel@example.com", Security{
		Kind: RecoveryCodeUsed, Handle: "joel", At: noticeAt, Left: -1, Host: "h", SettingsURL: "https://h/settings",
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(msg.Text, "left") {
		t.Errorf("an unknown count is not printed:\n%s", msg.Text)
	}
}

func TestRenderSecurityRefusesBadInput(t *testing.T) {
	ok := Security{Kind: PasskeyAdded, Handle: "joel", At: noticeAt, Host: "h", SettingsURL: "https://h/settings"}
	if _, err := RenderSecurity("a@b.c", ok); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*Security){
		"unknown kind": func(s *Security) { s.Kind = 99 },
		"no handle":    func(s *Security) { s.Handle = "" },
		"no time":      func(s *Security) { s.At = time.Time{} },
		"no settings":  func(s *Security) { s.SettingsURL = "" },
	} {
		s := ok
		mut(&s)
		if _, err := RenderSecurity("a@b.c", s); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestRenderConfirm(t *testing.T) {
	url := "https://gitstack.example/settings/email/confirm?token=tok123"
	msg, err := RenderConfirm("new@example.com", Confirm{
		Handle: "joel", Host: "gitstack.example", URL: url, ExpiresAt: noticeAt.Add(30 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"@joel on gitstack.example asked", "signed in as @joel", "expires at 14:33 UTC", url, "Ignore this email"} {
		if !strings.Contains(msg.Text, want) {
			t.Errorf("text missing %q:\n%s", want, msg.Text)
		}
	}
	noSlop(t, "confirm", msg)
	if _, err := RenderConfirm("new@example.com", Confirm{Handle: "joel", Host: "h"}); err == nil {
		t.Error("want error with no link or expiry")
	}
}

func TestRenderGraceEveryStage(t *testing.T) {
	until := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		stage    GraceStage
		personal bool
		subject  string
		says     []string
	}{
		{GraceStarted, false, "We couldn't charge the payment method for acme", []string{"stays active until December 5, 2026", "become read-only for pushes", "you own or administer acme"}},
		{GraceEnding, false, "acme becomes read-only on December 5, 2026", []string{"still couldn't charge"}},
		{GraceReadOnly, true, "acme is now read-only", []string{"ended on December 5, 2026", "Clone and fetch keep working", "acme is your account"}},
	} {
		msg, err := RenderGrace("owner@example.com", Grace{
			Stage: tc.stage, Namespace: "acme", Personal: tc.personal, Until: until,
			Host: "gitstack.example", BillingURL: "https://gitstack.example/acme/-/settings",
		})
		if err != nil {
			t.Fatalf("stage %d: %v", tc.stage, err)
		}
		if msg.Subject != tc.subject {
			t.Errorf("stage %d: subject %q", tc.stage, msg.Subject)
		}
		for _, want := range append(tc.says, "Update payment:\nhttps://gitstack.example/acme/-/settings") {
			if !strings.Contains(msg.Text, want) {
				t.Errorf("stage %d: text missing %q:\n%s", tc.stage, want, msg.Text)
			}
		}
		noSlop(t, msg.Subject, msg)
	}
	if _, err := RenderGrace("o@example.com", Grace{Stage: 9, Namespace: "acme", Until: until, Host: "h", BillingURL: "https://h/b"}); err == nil {
		t.Error("want error for an unknown stage")
	}
}

// A security notice writes its time in the reader's zone, 12-hour, with
// the zone's abbreviation, an offset from UTC for a zone with none, and UTC
// when they have no zone.
func TestRenderSecurityTimeZone(t *testing.T) {
	zone := func(name string) *time.Location {
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Skip("no tz database:", err)
		}
		return loc
	}
	for _, tc := range []struct {
		loc  *time.Location
		want string
	}{
		{zone("America/New_York"), "on November 21, 2026 at 9:03 AM EST."},
		{zone("Europe/Istanbul"), "on November 21, 2026 at 5:03 PM UTC+3."},
		{zone("Asia/Kolkata"), "on November 21, 2026 at 7:33 PM IST."},
		{time.FixedZone("", 5*3600+30*60), "on November 21, 2026 at 7:33 PM UTC+5:30."},
		{time.FixedZone("", -3*3600), "on November 21, 2026 at 11:03 AM UTC-3."},
		{nil, "on November 21, 2026 at 2:03 PM UTC."},
		{time.UTC, "on November 21, 2026 at 2:03 PM UTC."},
	} {
		msg, err := RenderSecurity("joel@example.com", Security{
			Kind: RecoveryCodesMade, Handle: "joel", At: noticeAt, Location: tc.loc, Host: "h", SettingsURL: "https://h/settings",
		})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(msg.Text, tc.want) {
			t.Errorf("loc %v: text missing %q:\n%s", tc.loc, tc.want, msg.Text)
		}
	}
}

// The account-deleted notice names the support address when the server
// has one, else the people who run it.
func TestRenderSecuritySupportLine(t *testing.T) {
	for support, want := range map[string]string{
		"support@alethi.dev": "If you didn't expect this, email support@alethi.dev.",
		"":                   "If you didn't expect this, contact the people who run gitstack.sh.",
	} {
		msg, err := RenderSecurity("joel@example.com", Security{Kind: AccountDeleted, Handle: "joel", At: noticeAt, Host: "gitstack.sh", Support: support})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(msg.Text, want) {
			t.Errorf("support %q: text missing %q:\n%s", support, want, msg.Text)
		}
	}
}

// Every email is light by default, inline, and dark under the reader's
// dark mode; the mark is the PNG on the server's public URL.
func TestRenderNoticeFrame(t *testing.T) {
	msg, err := RenderNotice(Notice{
		To: "a@example.com", Subject: "s", Heading: "h", Paragraphs: []string{"p"},
		ButtonLabel: "Open", ButtonURL: "https://gitstack.example/settings#account", Footer: "f",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<meta name="color-scheme" content="light dark">`,
		`<meta name="supported-color-schemes" content="light dark">`,
		`@media (prefers-color-scheme: dark){` + DarkCSS + `}`,
		`class="gs-paper" style="margin:0;padding:0;background-color:#f4f5f7;"`,
		`class="gs-card" bgcolor="#ffffff"`,
		`<img src="https://gitstack.example/assets/brand/gitstack-mark-80.png" width="40" height="40" alt="GitStack"`,
		`GitStack &middot; Source control built for agents &middot; <a class="gs-link" href="https://gitstack.example"`,
	} {
		if !strings.Contains(msg.HTML, want) {
			t.Errorf("HTML missing %q", want)
		}
	}
	if !strings.HasSuffix(msg.Text, "GitStack - Source control built for agents\nhttps://gitstack.example\n") {
		t.Errorf("text tail:\n%s", msg.Text)
	}

	// No public URL to link to (an account-deleted notice with no base):
	// the wordmark alone, no image.
	bare, err := RenderNotice(Notice{To: "a@example.com", Subject: "s", Heading: "h"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(bare.HTML, "<img") || strings.Contains(bare.HTML, "href=") {
		t.Errorf("a notice with no base URL links somewhere:\n%s", bare.HTML)
	}
}
