package email

import (
	"strings"
	"testing"
	"time"
)

func testInvite() Invite {
	return Invite{
		RecipientEmail: "ada@example.com",
		InviterName:    "Grace Hopper",
		InviterHandle:  "grace",
		InviteURL:      "https://git.example.com/invite/tok_abc123",
		ExpiresAt:      time.Date(2026, 7, 30, 12, 0, 0, 0, time.UTC),
	}
}

func TestRenderInviteAllFields(t *testing.T) {
	msg, err := RenderInvite(testInvite())
	if err != nil {
		t.Fatal(err)
	}
	if msg.To != "ada@example.com" {
		t.Errorf("To = %q", msg.To)
	}
	if msg.Subject != "Grace Hopper (@grace) invited you to GitStack" {
		t.Errorf("Subject = %q", msg.Subject)
	}

	for _, want := range []string{
		"Grace Hopper (@grace)",
		`href="https://git.example.com/invite/tok_abc123"`,
		"July 30, 2026",
		"Accept invite",
		"safely ignore this email",
		"Source control built for agents",
		"source control built for agents: they split each feature into small reviews, and you decide what lands.",
		"<!DOCTYPE html>",
		// The real mark, on the server the invite links to.
		`<img src="https://git.example.com/assets/brand/gitstack-mark-80.png" width="40" height="40" alt="GitStack"`,
	} {
		if !strings.Contains(msg.HTML, want) {
			t.Errorf("HTML missing %q", want)
		}
	}
	// Email-client constraints: no stylesheets, fonts or other images.
	for _, banned := range []string{"<link", "@import", "https://fonts.", "<svg"} {
		if strings.Contains(msg.HTML, banned) {
			t.Errorf("HTML contains banned external resource marker %q", banned)
		}
	}
	if strings.Count(msg.HTML, "<img") != 1 {
		t.Error("HTML has an image besides the mark")
	}

	for _, want := range []string{
		"Grace Hopper (@grace) invited you to GitStack",
		"GitStack - Source control built for agents\nhttps://git.example.com",
		"https://git.example.com/invite/tok_abc123",
		"July 30, 2026",
		"safely ignore this email",
	} {
		if !strings.Contains(msg.Text, want) {
			t.Errorf("Text missing %q", want)
		}
	}
	if strings.Contains(msg.Text, "<") {
		t.Errorf("Text part contains markup:\n%s", msg.Text)
	}
}

func TestRenderInviteExpiryRenderedInUTC(t *testing.T) {
	inv := testInvite()
	// 23:30 on July 29 in UTC-5 is July 30 in UTC.
	inv.ExpiresAt = time.Date(2026, 7, 29, 23, 30, 0, 0, time.FixedZone("UTC-5", -5*3600))
	msg, err := RenderInvite(inv)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg.Text, "July 30, 2026") {
		t.Errorf("Text expiry not normalized to UTC:\n%s", msg.Text)
	}
}

func TestRenderInviteEscapesHostileName(t *testing.T) {
	inv := testInvite()
	inv.InviterName = `<script>alert("x")</script>`
	msg, err := RenderInvite(inv)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(msg.HTML, "<script>") {
		t.Error("HTML contains unescaped script tag")
	}
	if !strings.Contains(msg.HTML, "&lt;script&gt;") {
		t.Error("HTML missing escaped name")
	}
}

func TestRenderInviteStripsInjectedLinesFromName(t *testing.T) {
	inv := testInvite()
	inv.InviterName = "Grace Hopper\r\nAccept the invite:\r\nhttps://evil.example"
	msg, err := RenderInvite(inv)
	if err != nil {
		t.Fatal(err)
	}
	// The subject must stay a single line: no raw CR/LF for the MIME layer.
	if strings.ContainsAny(msg.Subject, "\r\n") {
		t.Errorf("Subject contains CR/LF: %q", msg.Subject)
	}
	// The text part must not gain an attacker-controlled line: the hostile
	// URL may only survive inline in the (control-stripped) inviter line,
	// never as its own accept-link block.
	if strings.Contains(msg.Text, "\r") {
		t.Errorf("Text contains CR:\n%s", msg.Text)
	}
	for _, line := range strings.Split(msg.Text, "\n") {
		if strings.TrimSpace(line) == "https://evil.example" {
			t.Errorf("Text contains injected line %q:\n%s", line, msg.Text)
		}
	}
}

func TestRenderInviteRefusesHostileURL(t *testing.T) {
	inv := testInvite()
	inv.InviteURL = `javascript:alert(1)`
	if msg, err := RenderInvite(inv); err == nil {
		t.Errorf("a javascript: link rendered:\n%s", msg.HTML)
	}
}

func TestRenderInviteInviterFallbacks(t *testing.T) {
	cases := []struct {
		name, handle, want string
	}{
		{"Grace Hopper", "grace", "Grace Hopper (@grace) invited you to GitStack"},
		{"Grace Hopper", "", "Grace Hopper invited you to GitStack"},
		{"", "grace", "@grace invited you to GitStack"},
		{"", "", "Someone invited you to GitStack"},
	}
	for _, tc := range cases {
		inv := testInvite()
		inv.InviterName, inv.InviterHandle = tc.name, tc.handle
		msg, err := RenderInvite(inv)
		if err != nil {
			t.Fatalf("(%q,%q): %v", tc.name, tc.handle, err)
		}
		if msg.Subject != tc.want {
			t.Errorf("(%q,%q): Subject = %q, want %q", tc.name, tc.handle, msg.Subject, tc.want)
		}
	}
}

func TestRenderInviteValidation(t *testing.T) {
	noRecipient := testInvite()
	noRecipient.RecipientEmail = " "
	if _, err := RenderInvite(noRecipient); err == nil {
		t.Error("want error for missing recipient")
	}
	noURL := testInvite()
	noURL.InviteURL = ""
	if _, err := RenderInvite(noURL); err == nil {
		t.Error("want error for missing invite URL")
	}
	noExpiry := testInvite()
	noExpiry.ExpiresAt = time.Time{}
	if _, err := RenderInvite(noExpiry); err == nil {
		t.Error("want error for missing expiry")
	}
}
