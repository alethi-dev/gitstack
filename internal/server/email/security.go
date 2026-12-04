package email

import (
	"fmt"
	"strings"
	"time"
)

// SecurityKind is what changed on an account.
type SecurityKind int

const (
	// PasskeyAdded and PasskeyRemoved: Detail is the passkey's name.
	PasskeyAdded SecurityKind = iota + 1
	PasskeyRemoved
	// SignInAdded and SignInRemoved: a GitHub or single sign-on sign-in
	// was connected or removed. Detail names it ("GitHub (@octo)").
	SignInAdded
	SignInRemoved
	// RecoveryCodeUsed: a recovery code signed in. Left is how many codes
	// are left, -1 when unknown.
	RecoveryCodeUsed
	// RecoveryCodesMade: a new set replaced the old one.
	RecoveryCodesMade
	// ContactEmailMoved goes to the old contact email: notices now go
	// elsewhere. Detail is the new address, masked (MaskEmail).
	ContactEmailMoved
	// ContactEmailSet goes to the new contact email.
	ContactEmailSet
	// AccountDeleted: the account is gone. It is the last notice.
	AccountDeleted
)

// Security is one security notice: what happened to which account, and
// when. It carries no secret, and its only link is SettingsURL, a page that
// needs a sign-in and changes nothing by itself.
type Security struct {
	Kind   SecurityKind
	Handle string
	At     time.Time
	// Location is the reader's time zone, which At is written in; nil is
	// UTC.
	Location *time.Location
	Detail   string
	Left     int
	// Host names the server ("gitstack.sh").
	Host string
	// Support is the address to ask for help (GITSTACK_SUPPORT_EMAIL), ""
	// for none: the notice then sends the reader to the server's people.
	Support string
	// SettingsURL is the absolute URL of the Settings section to check.
	SettingsURL string
	// BaseURL is the server's public URL, for the logo and the line under
	// the card; "" takes SettingsURL's origin.
	BaseURL string
}

func (s Security) validate() error {
	if s.Kind < PasskeyAdded || s.Kind > AccountDeleted {
		return fmt.Errorf("email: unknown security notice %d", s.Kind)
	}
	if strings.TrimSpace(s.Handle) == "" || strings.TrimSpace(s.Host) == "" || s.At.IsZero() {
		return fmt.Errorf("email: security notice needs a handle, a host and a time")
	}
	if s.Kind != AccountDeleted && s.SettingsURL == "" {
		return fmt.Errorf("email: security notice needs a settings URL")
	}
	return nil
}

// checkSignIn is the advice for a change someone else may have made.
const checkSignIn = "If this wasn't you, sign in to GitStack now and check your sign-in methods and devices in Settings."

// helpLine is where an unexpected change sends the reader: the support
// address when the server names one, else the people who run it.
func helpLine(support, host string) string {
	if support = plain(support); support != "" {
		return "If you didn't expect this, email " + support + "."
	}
	return "If you didn't expect this, contact the people who run " + plain(host) + "."
}

// RenderSecurity renders s as a notice to to.
func RenderSecurity(to string, s Security) (Message, error) {
	if err := s.validate(); err != nil {
		return Message{}, err
	}
	who := "@" + plain(s.Handle)
	when := noticeTime(s.At, s.Location)
	detail := plain(s.Detail)
	n := Notice{
		To:          to,
		ButtonLabel: "Open settings",
		ButtonURL:   s.SettingsURL,
		BaseURL:     s.BaseURL,
		Footer:      "You get this email because it is the contact email for " + who + " on " + plain(s.Host) + ".",
	}
	switch s.Kind {
	case PasskeyAdded:
		n.Subject = "A passkey was added to your GitStack account"
		n.Heading = "A passkey was added"
		n.Paragraphs = []string{
			fmt.Sprintf("A passkey named \"%s\" was added to %s on %s.", detail, who, when),
			"If this wasn't you, sign in to GitStack now, remove the passkey under Settings, Sign-in methods, and check your devices.",
		}
	case PasskeyRemoved:
		n.Subject = "A passkey was removed from your GitStack account"
		n.Heading = "A passkey was removed"
		n.Paragraphs = []string{
			fmt.Sprintf("The passkey \"%s\" was removed from %s on %s. It can no longer sign in.", detail, who, when),
			checkSignIn,
		}
	case SignInAdded:
		n.Subject = "A sign-in method was added to your GitStack account"
		n.Heading = "A sign-in method was added"
		n.Paragraphs = []string{
			fmt.Sprintf("%s can now sign in to %s. It was added on %s.", detail, who, when),
			"If this wasn't you, sign in to GitStack now, remove it under Settings, Sign-in methods, and check your devices.",
		}
	case SignInRemoved:
		n.Subject = "A sign-in method was removed from your GitStack account"
		n.Heading = "A sign-in method was removed"
		n.Paragraphs = []string{
			fmt.Sprintf("%s can no longer sign in to %s. It was removed on %s.", detail, who, when),
			checkSignIn,
		}
	case RecoveryCodeUsed:
		n.Subject = "A recovery code was used on your GitStack account"
		n.Heading = "A recovery code was used"
		used := fmt.Sprintf("A recovery code was used to sign in to %s on %s.", who, when)
		switch {
		case s.Left == 1:
			used += " 1 code is left."
		case s.Left >= 0:
			used += fmt.Sprintf(" %d codes are left.", s.Left)
		}
		n.Paragraphs = []string{
			used,
			"If this wasn't you, someone has your recovery codes. Sign in to GitStack now, make new codes under Settings, Sign-in methods, and check your sign-in methods and devices.",
		}
	case RecoveryCodesMade:
		n.Subject = "New recovery codes for your GitStack account"
		n.Heading = "New recovery codes were made"
		n.Paragraphs = []string{
			fmt.Sprintf("New recovery codes were made for %s on %s. The old codes no longer work.", who, when),
			checkSignIn,
		}
	case ContactEmailMoved:
		n.Subject = "Your GitStack contact email changed"
		n.Heading = "Your contact email changed"
		n.Paragraphs = []string{
			fmt.Sprintf("On %s, the contact email for %s changed to %s. This address won't get GitStack's account emails anymore.", when, who, detail),
			"If this wasn't you, sign in to GitStack now, change it back under Settings, Account, and check your sign-in methods and devices.",
		}
	case ContactEmailSet:
		n.Subject = "This is now your GitStack contact email"
		n.Heading = "This is your new contact email"
		n.Paragraphs = []string{
			fmt.Sprintf("On %s, this address became the contact email for %s. GitStack sends security and billing emails here.", when, who),
			checkSignIn,
		}
	case AccountDeleted:
		n.Subject = "Your GitStack account was deleted"
		n.Heading = "Your account was deleted"
		n.Paragraphs = []string{
			fmt.Sprintf("The GitStack account %s on %s was deleted on %s. This is the last email about it.", who, plain(s.Host), when),
			helpLine(s.Support, s.Host),
		}
		n.ButtonLabel, n.ButtonURL = "", ""
		n.Footer = "You get this email because it was the contact email for " + who + " on " + plain(s.Host) + "."
	}
	return RenderNotice(n)
}
