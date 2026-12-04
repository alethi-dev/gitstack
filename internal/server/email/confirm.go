package email

import (
	"fmt"
	"strings"
	"time"
)

// Confirm is the email that confirms a new address: a link the account's
// owner opens, signed in, to add the address to the account. The link
// carries the confirm token, so this email is the one place it appears.
type Confirm struct {
	// Handle is the account that asked; Host names the server.
	Handle string
	Host   string
	// URL is the full confirm link.
	URL string
	// ExpiresAt is when the link stops working.
	ExpiresAt time.Time
}

// RenderConfirm renders c as an email to to.
func RenderConfirm(to string, c Confirm) (Message, error) {
	if strings.TrimSpace(c.Handle) == "" || strings.TrimSpace(c.Host) == "" || c.URL == "" || c.ExpiresAt.IsZero() {
		return Message{}, fmt.Errorf("email: confirm needs a handle, a host, a link and an expiry")
	}
	who := "@" + plain(c.Handle)
	return RenderNotice(Notice{
		To:      to,
		Subject: "Confirm your email for GitStack",
		Heading: "Confirm your email",
		Paragraphs: []string{
			fmt.Sprintf("%s on %s asked to use this address as their contact email. Open the link while signed in as %s to confirm it.", who, plain(c.Host), who),
			"The link works once and expires at " + c.ExpiresAt.UTC().Format("15:04 UTC") + ".",
		},
		ButtonLabel: "Confirm email",
		ButtonURL:   c.URL,
		Footer:      "Didn't ask for this? Ignore this email and nothing changes.",
	})
}
