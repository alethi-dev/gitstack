package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The buy page (#181): a signed-in user picks a namespace and billing
// interval, we create a Stripe Checkout Session, they pay on Stripe, and
// land back on /buy/success. The plan itself flips only when the webhook (a
// sibling issue) processes checkout.session.completed -- nothing here ever
// writes a plan tier.

// handleBuy renders GET /buy.
func (s *Server) handleBuy(w http.ResponseWriter, r *http.Request) {
	user, csrf, ok := s.currentUser(r)
	if !ok {
		// RequestURI, not a bare "/buy", so ?ns= and ?reason= survive the login
		// round trip -- a signed-out user bounced here by a limit refusal
		// otherwise lands on a generic purchase form after logging in. Same
		// shape as handleBuySuccess; safeNext keeps it same-origin.
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
		return
	}
	d := views.BuyPageData{
		CSRF:     csrf,
		Canceled: r.URL.Query().Get("canceled") == "1",
	}
	switch r.URL.Query().Get("err") {
	case "checkout":
		d.Error = "Could not start checkout. Try again or contact support."
	case "already_paid":
		d.Error = "This namespace already has a paid plan."
	case "staff_managed":
		d.Error = "This namespace's plan is managed by GitStack staff, so it cannot be bought here. Email dev@alethi.dev to change it."
	}
	if s.opts.StartCheckout == nil {
		d.Disabled = true
		s.renderBuy(w, r, d)
		return
	}
	d.Namespaces = s.buyNamespaceOptions(r.Context(), user)
	d.SelectedInterval = "monthly"
	if r.URL.Query().Get("interval") == "annual" {
		d.SelectedInterval = "annual"
	}
	requestedNS := r.URL.Query().Get("ns")
	d.SelectedNamespace = requestedNS
	if !buyNamespaceSelectable(d.Namespaces, d.SelectedNamespace) {
		d.SelectedNamespace = buyDefaultNamespace(d.Namespaces)
	}
	// ?reason= is an untrusted query param: it is validated against the known
	// gate vocabulary here and DROPPED if it is anything else, so only a fixed
	// sentence chosen in ui/views can ever reach the page (#224).
	d.LimitReason, _ = plans.ParseFeature(r.URL.Query().Get("reason"))
	if d.LimitReason == plans.FeaturePrivateTrial && !s.opts.ServerSettings.PrivateTrialOn() {
		// The trial is switched off: nothing is held to it.
		d.LimitReason = ""
	}
	d.EnterpriseLead, d.EnterpriseNamespace = buyEnterpriseLead(d.Namespaces, requestedNS)
	s.renderBuy(w, r, d)
}

// buyEnterpriseLead decides whether /buy should lead with the Enterprise
// contact path instead of the Pro purchase form, and which namespace that lead
// can name. The rule, in order:
//
//  1. ?ns= names a namespace the viewer may actually buy for and it is already
//     on a paid tier. That is the refusal hand-off case: a limit gate sent
//     them here about a specific namespace, and Pro is not the answer for it.
//     An eligible-but-free ?ns= settles the question the other way and stops
//     here, since rule 2 could not fire with a free namespace in the list.
//  2. Otherwise, every eligible namespace is already paid. Nothing on this
//     page is buyable, so the purchase form is not the answer for anyone.
//
// A viewer with no eligible namespaces at all gets today's page: there is
// nothing to say "already paid" about.
//
// ns is matched against the viewer's OWN option list rather than trusted, so a
// crafted ?ns= cannot make the page speak about a namespace the picker never
// offered -- the same posture buyNamespaceSelectable takes for preselection.
//
// "Paid" here is Disabled minus StaffManaged: a staff-managed free namespace is
// disabled too, but it is not paid, and the lead's copy would say it is. Such
// a namespace never triggers the lead; its row carries its own reason instead.
func buyEnterpriseLead(opts []views.BuyNamespaceOption, ns string) (lead bool, named string) {
	paid := func(o views.BuyNamespaceOption) bool { return o.Disabled && !o.StaffManaged }
	for _, o := range opts {
		if o.Handle == ns {
			if paid(o) {
				return true, o.Handle
			}
			return false, ""
		}
	}
	if len(opts) == 0 {
		return false, ""
	}
	for _, o := range opts {
		if !paid(o) {
			return false, ""
		}
	}
	// Only name a namespace when the page is speaking about the viewer's OWN
	// set, which is the ns == "" case: rule 2 fired because everything they
	// manage is paid, so naming their single option is naming the subject.
	// A ?ns= that matched nothing is about a namespace this page never
	// listed, and naming the viewer's own handle there would attribute the
	// refusal to the wrong namespace ("alice is already on a paid plan, so
	// buying Pro will not raise its limits" on a page reached by a refusal
	// about acme). Plural copy stands in that case, and whenever there is
	// more than one namespace to name.
	if ns == "" && len(opts) == 1 {
		return true, opts[0].Handle
	}
	return true, ""
}

func (s *Server) renderBuy(w http.ResponseWriter, r *http.Request, d views.BuyPageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.Buy(d).Render(r.Context(), w)
}

// buyNamespaceOptions lists the namespaces user may buy Pro for: their
// personal handle (1 seat) plus every org where they are owner or admin --
// the same set orgSettingsAccess treats as managers of that org.
func (s *Server) buyNamespaceOptions(ctx context.Context, user *users.User) []views.BuyNamespaceOption {
	opts := []views.BuyNamespaceOption{
		s.buyNamespaceOption(ctx, user.Handle, "personal", 1),
	}
	orgs := make([]string, 0, len(user.OrgMemberships))
	for org, role := range user.OrgMemberships {
		if role == registry.OrgRoleOwner || role == registry.OrgRoleAdmin {
			orgs = append(orgs, org)
		}
	}
	sort.Strings(orgs)
	for _, org := range orgs {
		seats := 1
		if s.opts.OrgMembers != nil {
			if n, err := s.opts.OrgMembers.CountByOrg(ctx, org); err != nil {
				log.ErrorContext(ctx, "ui buy namespace options seat count", "org", org, "err", err)
			} else if n > 0 {
				seats = n
			}
		}
		opts = append(opts, s.buyNamespaceOption(ctx, org, "org", seats))
	}
	return opts
}

// buyNamespaceOption reads ns's plan row and marks the option disabled when
// the namespace is already on a paid tier, so buying Pro can never look like
// (or silently cause) a downgrade from Max, or when staff manage its plan (a
// manual row at free: a revoked comp or a freeze). The Stripe webhook never
// writes over a manual row, so a checkout there would take the customer's
// money and leave the namespace free; StaffManaged gives the row a reason
// instead of "Current plan". A read error degrades to a buyable free row:
// handleBuyCheckout re-reads the row and refuses on error, so the picker
// cannot be the thing that lets a staff-managed namespace through.
func (s *Server) buyNamespaceOption(ctx context.Context, ns, kind string, seats int) views.BuyNamespaceOption {
	opt := views.BuyNamespaceOption{Handle: ns, Kind: kind, Seats: seats}
	if s.opts.Plans == nil {
		return opt
	}
	tier, managedBy, exists, err := s.opts.Plans.Info(ctx, ns)
	if err != nil {
		log.ErrorContext(ctx, "ui buy plan tier", "ns", ns, "err", err)
		return opt
	}
	staff := exists && managedBy == plans.ManagedManual
	opt.Disabled = tier != plans.TierFree || staff
	opt.StaffManaged = staff && tier == plans.TierFree
	return opt
}

// buyNamespaceSelectable reports whether ns is one of the viewer's eligible
// choices AND is actually pickable, so a stale or tampered ?ns= cannot
// preselect a namespace the picker never offered, and a legitimate ?ns=
// naming an already-paid one cannot check a DISABLED radio. That second half
// matters because a disabled control is not a successful control: checking it
// means the form submits no ns at all, POST /buy/checkout 404s, and htmx does
// not swap a 4xx, so "Continue to payment" just looks dead. Falling through
// to buyDefaultNamespace instead lands on a row the viewer can actually buy.
func buyNamespaceSelectable(opts []views.BuyNamespaceOption, ns string) bool {
	if ns == "" {
		return false
	}
	for _, o := range opts {
		if o.Handle == ns {
			return !o.Disabled
		}
	}
	return false
}

// buyDefaultNamespace picks the first namespace not already on a paid plan,
// falling back to the first option (or "" if there are none) so the form
// still has something selected.
func buyDefaultNamespace(opts []views.BuyNamespaceOption) string {
	for _, o := range opts {
		if !o.Disabled {
			return o.Handle
		}
	}
	if len(opts) > 0 {
		return opts[0].Handle
	}
	return ""
}

// handleBuyCheckout serves POST /buy/checkout: form-encoded ns + interval.
func (s *Server) handleBuyCheckout(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.currentUser(r)
	if !ok {
		s.redirectBuyLogin(w, r)
		return
	}
	if s.opts.StartCheckout == nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.redirectBuyError(w, r)
		return
	}
	ns := strings.ToLower(strings.TrimSpace(r.FormValue("ns")))
	// Reject anyone who isn't the namespace's own user, an org owner/admin,
	// or a site admin with a 404 -- same "hide existence" posture as
	// orgSettingsAccess, so a prober learns nothing about which namespaces
	// exist or who manages them.
	if ns == "" || !s.buyAuthorized(user, ns) {
		http.NotFound(w, r)
		return
	}
	// Re-check ns's plan row server-side: the GET picker disables an
	// already-paid or staff-managed namespace's radio (see
	// buyNamespaceOption), but that is a rendering-only guard. Without this,
	// a crafted POST for a namespace already on Pro or Max could still start
	// a real Checkout Session, and the webhook's unconditional
	// plans.Set(ns, pro, managed_by=stripe) on checkout.session.completed
	// would downgrade a Max namespace to Pro. A staff-managed (manual) row is
	// refused at any tier: the webhook skips manual rows, so a payment there
	// would never flip the plan and the customer would pay for nothing.
	//
	// A read error refuses too (the generic "could not start checkout"
	// banner): letting checkout through on an unreadable row is exactly the
	// pay-and-stay-free outcome this guard exists to prevent.
	if s.opts.Plans != nil {
		tier, managedBy, exists, err := s.opts.Plans.Info(r.Context(), ns)
		switch {
		case err != nil:
			log.ErrorContext(r.Context(), "ui buy checkout plan tier", "ns", ns, "err", err)
			s.redirectBuyError(w, r)
			return
		case tier != plans.TierFree:
			s.redirectBuyAlreadyPaid(w, r)
			return
		case exists && managedBy == plans.ManagedManual:
			redirectTo(w, r, "/buy?err=staff_managed")
			return
		}
	}
	interval := strings.TrimSpace(r.FormValue("interval"))
	if interval != "monthly" && interval != "annual" {
		s.redirectBuyError(w, r)
		return
	}
	seats := s.buySeats(r.Context(), user, ns)
	checkoutURL, err := s.opts.StartCheckout(r.Context(), ns, user.ULID, user.Email, interval, seats)
	if errors.Is(err, billing.ErrCheckoutSessionCompleted) {
		// An earlier checkout for ns was paid moments ago and the webhook
		// has not flipped the plan yet (httpapi.ErrCheckoutAlreadyPaid).
		s.redirectBuyAlreadyPaid(w, r)
		return
	}
	if err != nil {
		log.ErrorContext(r.Context(), "ui buy checkout start", "ns", ns, "err", err)
		s.redirectBuyError(w, r)
		return
	}
	redirectTo(w, r, checkoutURL)
}

// buyAuthorized reports whether user may start checkout for ns: their own
// personal handle, an org where they are owner or admin, or a site admin
// acting on any namespace.
func (s *Server) buyAuthorized(user *users.User, ns string) bool {
	if user.IsAdmin {
		return true
	}
	if ns == user.Handle {
		return true
	}
	role := user.OrgMemberships[ns]
	return role == registry.OrgRoleOwner || role == registry.OrgRoleAdmin
}

// buySeats is 1 for a personal namespace, the org's member count otherwise
// (minimum 1) -- a seat is a distinct org member, so this holds even for a
// site admin starting checkout on behalf of an org they don't belong to. A
// CountByOrg read failure degrades to the floor of 1 (logged): this seeds a
// brand-new Stripe subscription's initial quantity, not an ongoing
// reconciliation, so an undercount here self-corrects on the next seat-sync
// tick rather than compounding like billing_seats.go's drift check.
func (s *Server) buySeats(ctx context.Context, user *users.User, ns string) int64 {
	if ns == user.Handle {
		return 1
	}
	seats := int64(1)
	if s.opts.OrgMembers != nil {
		if n, err := s.opts.OrgMembers.CountByOrg(ctx, ns); err != nil {
			log.ErrorContext(ctx, "ui buy seats count", "ns", ns, "err", err)
		} else if n > 0 {
			seats = int64(n)
		}
	}
	return seats
}

// redirectBuyLogin bounces an unauthenticated (or expired-session) caller to
// the login page; htmx posts get an HX-Redirect so the login page is not
// swapped into the form (same split as org settings / invites).
func (s *Server) redirectBuyLogin(w http.ResponseWriter, r *http.Request) {
	target := "/login?next=" + url.QueryEscape("/buy")
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusFound)
}

// redirectBuyError sends the caller back to /buy with the generic checkout
// failure banner.
func (s *Server) redirectBuyError(w http.ResponseWriter, r *http.Request) {
	redirectTo(w, r, "/buy?err=checkout")
}

// redirectBuyAlreadyPaid sends the caller back to /buy with a banner
// explaining the namespace already has a paid plan -- the server-side
// enforcement backing the picker's disabled radio, so a tampered POST
// cannot start checkout for a namespace already on Pro or Max (which
// would let the webhook downgrade Max to Pro).
func (s *Server) redirectBuyAlreadyPaid(w http.ResponseWriter, r *http.Request) {
	redirectTo(w, r, "/buy?err=already_paid")
}

// handleBuySuccess renders GET /buy/success?ns=<namespace>: a static
// confirmation. The plan has not flipped yet at this point -- only the
// webhook (a sibling issue) flips it, on checkout.session.completed.
func (s *Server) handleBuySuccess(w http.ResponseWriter, r *http.Request) {
	_, csrf, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
		return
	}
	ns := r.URL.Query().Get("ns")
	d := views.BuySuccessData{
		CSRF:               csrf,
		Namespace:          ns,
		NamespaceURL:       "/" + url.PathEscape(ns),
		BillingSettingsURL: s.buyBillingSettingsURL(r.Context(), ns),
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.BuySuccess(d).Render(r.Context(), w)
}

// buyBillingSettingsURL points the success page's "Billing settings" link at
// the namespace-appropriate settings page: the org settings page (which
// already shows plan tier + seats) for an org, or the personal billing
// section of /settings for a user namespace.
func (s *Server) buyBillingSettingsURL(ctx context.Context, ns string) string {
	if s.opts.OrgNamespaces != nil {
		if _, found := s.opts.OrgNamespaces.ByHandle(ctx, ns); found {
			return "/" + url.PathEscape(ns) + "/-/settings"
		}
	}
	return "/settings#billing"
}
