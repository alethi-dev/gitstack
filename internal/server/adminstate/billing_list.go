package adminstate

import "time"

// BillingList is the admin billing page's read: the namespaces that pay
// through Stripe, the ones among them whose payment failed, and the ones
// an admin comped. The httpapi server assembles it from the plan and
// billing stores (Server.AdminBillingList).
type BillingList struct {
	// Paying is every namespace a Stripe subscription keeps on a paid
	// tier, by namespace: the namespaces the overview's Paying count
	// counts.
	Paying []PayingNamespace
	// PastDue is the paying namespaces inside a payment-failure grace
	// window, soonest grace end first. Each is in Paying too.
	PastDue []PayingNamespace
	// Comped is every namespace an admin set to a paid tier by hand
	// (`gsadmin plan set`), by namespace. A namespace set to free by
	// hand (a freeze) is not comped and is in no list.
	Comped []CompedNamespace
}

// PayingNamespace is one namespace on a Stripe-managed paid plan.
type PayingNamespace struct {
	Namespace string
	// Org is true for an org namespace, false for a personal one.
	Org bool
	// Tier is the stored plan tier, such as "pro".
	Tier string
	// Status is the current subscription's Stripe status as Stripe names
	// it ("active", "past_due", "trialing"); "" when it could not be read.
	Status string
	// SeatsUsed is the org's members, 1 for a personal namespace; 0 when
	// it could not be read.
	SeatsUsed int
	// Seats is the seats the subscription pays for, its quantity.
	Seats int
	// PeriodEnd is when the current billing period ends; zero when
	// unknown.
	PeriodEnd time.Time
	// GraceEnds is when a past-due namespace drops to free; zero for one
	// that is not past due.
	GraceEnds time.Time
	// StripeURL is the namespace's customer page in the Stripe dashboard
	// (the test-mode dashboard under a test key); "" with no customer row.
	StripeURL string
}

// CompedNamespace is one namespace on a paid tier an admin set by hand.
type CompedNamespace struct {
	Namespace string
	Org       bool
	Tier      string
}
