package email

import (
	"fmt"
	"strings"
	"time"
	"unicode"
)

// Invite carries everything the invite email renders. It deliberately takes
// plain values instead of the invites data model: the invite system (#170)
// builds the row and the full URL ({GITSTACK_PUBLIC_URL}/invite/<token>) and
// hands them over here.
type Invite struct {
	// RecipientEmail is the invitee's address (the message's To).
	RecipientEmail string
	// InviterName is the inviter's display name; may be empty.
	InviterName string
	// InviterHandle is the inviter's handle without the @; may be empty.
	InviterHandle string
	// InviteURL is the full accept link. The template never constructs
	// URLs or tokens itself.
	InviteURL string
	// ExpiresAt is when the invite stops working; rendered as a UTC date.
	ExpiresAt time.Time
}

func (inv Invite) validate() error {
	if strings.TrimSpace(inv.RecipientEmail) == "" {
		return fmt.Errorf("email: invite has no recipient")
	}
	if strings.TrimSpace(inv.InviteURL) == "" {
		return fmt.Errorf("email: invite has no invite URL")
	}
	if inv.ExpiresAt.IsZero() {
		return fmt.Errorf("email: invite has no expiry")
	}
	return nil
}

// maxInviterPartRunes caps each inviter part (name, handle) in the label; a
// GitHub-profile-sized value that keeps subjects readable.
const maxInviterPartRunes = 120

// sanitizeInviterPart neutralizes hostile inviter values before they reach
// the subject (plain concatenation) and the text part (no escaping): it
// strips all Unicode control characters — CR/LF would otherwise inject
// arbitrary lines — and truncates to maxInviterPartRunes runes.
func sanitizeInviterPart(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	if runes := []rune(s); len(runes) > maxInviterPartRunes {
		s = string(runes[:maxInviterPartRunes])
	}
	return s
}

// inviterLabel is how the email names the inviter: "Ada Lovelace (@ada)",
// falling back to whichever part exists, then to "Someone". Both parts are
// user-controlled (GitHub profile data), so they are sanitized here — the
// single choke point before the subject and text-part sinks.
func inviterLabel(name, handle string) string {
	name = sanitizeInviterPart(strings.TrimSpace(name))
	handle = sanitizeInviterPart(strings.TrimSpace(handle))
	switch {
	case name != "" && handle != "":
		return fmt.Sprintf("%s (@%s)", name, handle)
	case name != "":
		return name
	case handle != "":
		return "@" + handle
	default:
		return "Someone"
	}
}

// inviteDescription says what GitStack is, after the site's description
// (views.HomeDescription), in one sentence.
const inviteDescription = "GitStack is source control built for agents: they split each feature into small reviews, and you decide what lands."

// RenderInvite renders the invite email: subject, HTML part, and
// plain-text alternative, in the frame every email shares (notice.go).
// HTML values are escaped by html/template, and the invite URL must be an
// absolute http(s) URL, so hostile display names cannot inject markup and
// a hostile link is refused.
func RenderInvite(inv Invite) (Message, error) {
	if err := inv.validate(); err != nil {
		return Message{}, err
	}
	inviter := inviterLabel(inv.InviterName, inv.InviterHandle)
	expiry := inv.ExpiresAt.UTC().Format("January 2, 2006")
	return RenderNotice(Notice{
		To:           inv.RecipientEmail,
		Subject:      inviter + " invited you to GitStack",
		Heading:      inviter + " invited you to GitStack",
		Paragraphs:   []string{inviteDescription},
		ButtonLabel:  "Accept invite",
		ButtonURL:    inv.InviteURL,
		LinkFallback: true,
		Footer:       "This invite expires on " + expiry + ". Didn't expect this? You can safely ignore this email; nothing happens unless you use the link.",
		Preheader:    inviter + " invited you to GitStack. The invite expires on " + expiry + ".",
	})
}
