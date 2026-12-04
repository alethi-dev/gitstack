package email

import (
	"fmt"
	"strings"
	"time"
)

// GraceStage is where a namespace is in its payment grace period.
type GraceStage int

const (
	// GraceStarted: a payment failed and the grace period began.
	GraceStarted GraceStage = iota + 1
	// GraceEnding: the grace period ends in a few days.
	GraceEnding
	// GraceReadOnly: the grace period ended and the namespace is on Free,
	// its private repositories read-only.
	GraceReadOnly
)

// Grace is a billing warning to one of a namespace's owners. Stripe sends
// the receipts and failed-payment emails; these say what happens to the
// namespace in GitStack.
type Grace struct {
	Stage     GraceStage
	Namespace string
	// Personal is true when Namespace is the reader's own account rather
	// than an org they own or administer.
	Personal bool
	// Until is when the grace period ends (or ended).
	Until time.Time
	Host  string
	// BillingURL is the absolute URL of the namespace's billing settings.
	BillingURL string
}

// RenderGrace renders g as an email to to.
func RenderGrace(to string, g Grace) (Message, error) {
	if strings.TrimSpace(g.Namespace) == "" || strings.TrimSpace(g.Host) == "" || g.Until.IsZero() || g.BillingURL == "" {
		return Message{}, fmt.Errorf("email: grace notice needs a namespace, a host, a deadline and a billing URL")
	}
	ns := plain(g.Namespace)
	day := noticeDate(g.Until)
	n := Notice{
		To:          to,
		ButtonLabel: "Update payment",
		ButtonURL:   g.BillingURL,
	}
	if g.Personal {
		n.Footer = "You get this email because " + ns + " is your account on " + plain(g.Host) + "."
	} else {
		n.Footer = "You get this email because you own or administer " + ns + " on " + plain(g.Host) + "."
	}
	switch g.Stage {
	case GraceStarted:
		n.Subject = "We couldn't charge the payment method for " + ns
		n.Heading = "Payment for " + ns + " didn't go through"
		n.Paragraphs = []string{
			"We couldn't charge the payment method for " + ns + ". Its paid plan stays active until " + day + ".",
			"Update payment before then to keep it. After " + day + ", private repositories in " + ns + " become read-only for pushes. Clone and fetch keep working.",
		}
	case GraceEnding:
		n.Subject = ns + " becomes read-only on " + day
		n.Heading = ns + " becomes read-only on " + day
		n.Paragraphs = []string{
			"We still couldn't charge the payment method for " + ns + ". Its paid plan ends on " + day + ", and its private repositories then become read-only for pushes.",
			"Update payment to keep the plan.",
		}
	case GraceReadOnly:
		n.Subject = ns + " is now read-only"
		n.Heading = ns + " is now read-only"
		n.Paragraphs = []string{
			"We couldn't charge the payment method for " + ns + ", so its paid plan ended on " + day + ". Its private repositories are read-only for pushes. Clone and fetch keep working.",
			"Update payment to push to them again.",
		}
	default:
		return Message{}, fmt.Errorf("email: unknown grace stage %d", g.Stage)
	}
	return RenderNotice(n)
}
