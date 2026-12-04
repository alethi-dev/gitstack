package billing

// DashboardCustomerURL builds a deep link into the Stripe dashboard for a
// customer -- "where do I click in Stripe to act" (refunds, comps,
// cancellations all happen there, never through this API). Empty when
// customerID is empty. testMode selects Stripe's test-mode dashboard (the
// /test/ path segment), which is required for any customer created under a
// sk_test_ key -- see Client.TestMode.
func DashboardCustomerURL(customerID string, testMode bool) string {
	if customerID == "" {
		return ""
	}
	if testMode {
		return "https://dashboard.stripe.com/test/customers/" + customerID
	}
	return "https://dashboard.stripe.com/customers/" + customerID
}
