package demoseed

// acmePay is the demo's main repo, the one both product tours walk: a Go
// payments service (sources in acme_pay_src.go). Twelve landed stacks,
// R1-R21, built main over two months; five stacks are open, one in each
// state a stack can be in, and add-auth (R22-R24, the tours' stack) is the
// demo user's own. The mirrored GitHub PR is R30.
var acmePay = repoSpec{
	Name:         Name,
	RootAt:       "2026-08-10T15:00:00Z",
	Root:         acmePayRoot,
	Writers:      []person{robin, maya, jun, priya, theo},
	GitHubRepo:   "acme-pay",
	GitHubRepoID: 424242,
	PR:           true,
	Stacks: []stackSpec{
		{
			Branch: "ci-setup",
			Author: jun,
			At:     "2026-08-11T10:00:00Z",
			Landed: &landSpec{At: "2026-08-12T15:20:00Z", By: jun, ID: landID(1)},
			Reviews: []reviewSpec{
				{Title: "ci: test and lint on every push", Files: files(".github/workflows/ci.yml", ciWorkflow), LGTMs: lgtm(robin, "2026-08-12T09:40:00Z")},
			},
		},
		{
			Branch: "money",
			Author: maya,
			At:     "2026-08-13T14:00:00Z",
			Landed: &landSpec{At: "2026-08-15T17:00:00Z", By: maya, ID: landID(2)},
			Reviews: []reviewSpec{
				{Title: "money: Amount with a currency", Files: files("money/money.go", moneyAmount), LGTMs: lgtm(demoUser, "2026-08-14T11:00:00Z")},
				{Title: "money: format amounts for logs and receipts", Files: files("money/format.go", moneyFormat, "money/money_test.go", moneyTest), LGTMs: lgtm(jun, "2026-08-15T10:30:00Z")},
			},
		},
		{
			Branch: "ledger-core",
			Author: demoUser,
			At:     "2026-08-18T16:20:00Z",
			Landed: &landSpec{At: "2026-08-21T17:10:00Z", By: demoUser, ID: landID(3)},
			Reviews: []reviewSpec{
				{Title: "ledger: double-entry journal", Files: files("ledger/journal.go", ledgerJournal), LGTMs: lgtm(robin, "2026-08-19T10:30:00Z")},
				{Title: "ledger: balances per currency", Files: files("ledger/balance.go", ledgerBalance, "ledger/balance_test.go", ledgerBalanceTest), LGTMs: lgtm(robin, "2026-08-20T09:15:00Z")},
				{
					Title: "ledger: persist the journal in Postgres",
					Files: files("ledger/store.go", ledgerStore),
					Threads: []threadSpec{{
						By: maya, At: "2026-08-20T15:02:00Z",
						Body:     "Should the txn and its entries go in one database transaction? A crash between the inserts would leave a txn with no entries.",
						Replies:  []replySpec{{By: demoUser, At: "2026-08-21T09:40:00Z", Body: "Yes. Both now run inside `pgx.BeginFunc`."}},
						Resolved: &eventSpec{demoUser, "2026-08-21T09:41:00Z"},
					}},
					LGTMs: lgtm(maya, "2026-08-21T14:00:00Z"),
				},
			},
		},
		{
			Branch: "customers",
			Author: priya,
			At:     "2026-08-24T13:00:00Z",
			Landed: &landSpec{At: "2026-08-26T16:00:00Z", By: priya, ID: landID(4)},
			Reviews: []reviewSpec{
				{Title: "customers: customer model and store", Files: files("customers/customer.go", customersCustomer), LGTMs: lgtm(maya, "2026-08-25T15:00:00Z")},
			},
		},
		{
			Branch: "api-router",
			Author: jun,
			At:     "2026-08-27T10:00:00Z",
			Landed: &landSpec{At: "2026-08-29T18:00:00Z", By: jun, ID: landID(5)},
			Reviews: []reviewSpec{
				{Title: "api: router and JSON helpers", Files: files("api/router.go", apiRouterV0, "api/json.go", apiJSON), LGTMs: lgtm(demoUser, "2026-08-28T11:00:00Z")},
				{Title: "api: GET /customers/{id}", Files: files("api/router.go", apiRouterV1, "api/customers.go", apiCustomers), LGTMs: lgtm(demoUser, "2026-08-28T11:05:00Z")},
				{Title: "cmd/server: serve the API", Files: files("cmd/server/main.go", serverMainV2), LGTMs: lgtm(priya, "2026-08-29T09:30:00Z")},
			},
		},
		{
			Branch: "request-logging",
			Author: jun,
			At:     "2026-09-02T11:40:00Z",
			Landed: &landSpec{At: "2026-09-03T16:45:00Z", By: jun, ID: landID(6)},
			Reviews: []reviewSpec{
				{Title: "middleware: structured request logs", Files: files("middleware/logging.go", middlewareLogging), LGTMs: lgtm(priya, "2026-09-03T10:20:00Z")},
			},
		},
		{
			Branch: "billing-invoices",
			Author: maya,
			At:     "2026-09-04T14:05:00Z",
			Landed: &landSpec{At: "2026-09-09T20:30:00Z", By: maya, ID: landID(7)},
			Reviews: []reviewSpec{
				{Title: "billing: invoice model", Files: files("billing/invoice.go", billingInvoice), LGTMs: lgtm(demoUser, "2026-09-05T11:00:00Z")},
				{
					Title: "billing: charge a saved card and record it",
					Files: files("billing/charge.go", billingCharge, "billing/charge_test.go", billingChargeTest),
					Threads: []threadSpec{{
						By: robin, At: "2026-09-08T10:12:00Z",
						Body:     "If the ledger write fails after the charge succeeds we have money and no record of it. Can `PayInvoice` return the charge id with the error so the caller can retry the record?",
						Replies:  []replySpec{{By: maya, At: "2026-09-08T14:30:00Z", Body: "It does now: the id comes back alongside the `Record` error."}},
						Resolved: &eventSpec{maya, "2026-09-08T14:31:00Z"},
					}},
					LGTMs: lgtm(demoUser, "2026-09-08T15:40:00Z"),
				},
				{Title: "api: POST /invoices/{id}/pay", Files: files("api/invoices.go", apiInvoices, "api/router.go", apiRouterV2, "cmd/server/main.go", serverMainV3), LGTMs: lgtm(robin, "2026-09-09T13:00:00Z")},
			},
		},
		{
			Branch: "config",
			Author: theo,
			At:     "2026-09-10T09:00:00Z",
			Landed: &landSpec{At: "2026-09-11T15:00:00Z", By: theo, ID: landID(8)},
			Reviews: []reviewSpec{
				{Title: "config: settings from the environment", Files: files("config/config.go", configConfig, "cmd/server/main.go", serverMainV4), LGTMs: lgtm(jun, "2026-09-11T10:00:00Z")},
			},
		},
		{
			Branch: "webhooks",
			Author: maya,
			At:     "2026-09-14T16:00:00Z",
			Landed: &landSpec{At: "2026-09-17T18:30:00Z", By: maya, ID: landID(9)},
			Reviews: []reviewSpec{
				{Title: "webhooks: sign payloads with HMAC", Files: files("webhooks/sign.go", webhooksSign), LGTMs: lgtm(demoUser, "2026-09-15T10:00:00Z")},
				{Title: "webhooks: deliver events to merchants", Files: files("webhooks/deliver.go", webhooksDeliver), LGTMs: lgtm(robin, "2026-09-17T11:00:00Z")},
			},
		},
		{
			Branch: "ledger-rates",
			Author: robin,
			At:     "2026-09-18T09:00:00Z",
			Landed: &landSpec{At: "2026-09-19T17:00:00Z", By: robin, ID: landID(10)},
			Reviews: []reviewSpec{
				{Title: "ledger: daily currency rates", Files: files("ledger/rates.go", ledgerRates), LGTMs: lgtm(jun, "2026-09-19T11:30:00Z")},
			},
		},
		{
			Branch: "idempotency",
			Author: demoUser,
			At:     "2026-09-21T15:00:00Z",
			Landed: &landSpec{At: "2026-09-23T12:00:00Z", By: demoUser, ID: landID(11)},
			Reviews: []reviewSpec{
				{Title: "middleware: idempotency keys", Files: files("middleware/idempotency.go", middlewareIdempotency), LGTMs: lgtm(robin, "2026-09-22T16:00:00Z")},
			},
		},
		{
			Branch: "metrics",
			Author: theo,
			At:     "2026-09-24T10:00:00Z",
			Landed: &landSpec{At: "2026-09-26T16:00:00Z", By: theo, ID: landID(12)},
			Reviews: []reviewSpec{
				{Title: "middleware: request metrics", Files: files("middleware/metrics.go", middlewareMetrics), LGTMs: lgtm(jun, "2026-09-25T14:00:00Z")},
				{Title: "cmd/server: metrics and idempotency on every route", Files: files("cmd/server/main.go", serverMainV5), LGTMs: lgtm(demoUser, "2026-09-26T10:00:00Z")},
			},
		},
		{
			// The tours' stack: R22 is approved, R23 has the resolved thread on
			// line 23 and is approved, R24 has an open thread. R22+R23 can land.
			Branch:      Branch,
			Author:      demoUser,
			At:          "2026-09-29T15:00:00Z",
			Description: "Log in with a username and password\n\nacme-pay has no sign-in yet, so every endpoint trusts the caller. This stack adds the user model and password hashing (R22), a POST /login endpoint that checks them (R23), and the login form (R24). R22 and R23 can land on their own; R24 waits on the CSRF fix.",
			Reviews: []reviewSpec{
				{
					Title:     "auth: user model + password hashing",
					Files:     files("auth/user.go", authUser, "auth/hash.go", authHash),
					Reviewers: []person{robin},
					Checks:    passing("2026-09-29T15:06:00Z"),
					LGTMs:     lgtm(robin, "2026-09-30T10:05:00Z"),
				},
				{
					Title:     "auth: login endpoint",
					Files:     files("auth/login.go", authLogin),
					Reviewers: []person{robin},
					Checks:    passing("2026-09-29T15:07:00Z"),
					Threads: []threadSpec{{
						By:   robin,
						At:   "2026-09-30T10:20:00Z",
						Body: "Comparing hashes with `==` returns early on the first byte that differs, so response time leaks how much of the hash matched. Use `crypto/subtle`.",
						File: "auth/login.go",
						Line: 23,
						Replies: []replySpec{{
							By:   demoUser,
							At:   "2026-09-30T13:05:00Z",
							Body: "Good catch. `CheckPassword` in R22 now uses `subtle.ConstantTimeCompare`, so this call is safe as written.",
						}},
						Resolved: &eventSpec{demoUser, "2026-09-30T13:06:00Z"},
					}},
					LGTMs: lgtm(robin, "2026-09-30T14:40:00Z"),
				},
				{
					Title:     "auth: login UI",
					Files:     files("ui/login.go", uiLogin),
					Reviewers: []person{robin},
					Checks:    running("2026-09-29T15:08:00Z"),
					Threads: []threadSpec{{
						By:   robin,
						At:   "2026-09-30T10:31:00Z",
						Body: "The form posts without a CSRF token, so any site can submit it for a signed-in user. Can we add one before this lands?",
					}},
				},
			},
		},
		{
			Branch:      "webhook-retries",
			Author:      demoUser,
			At:          "2026-10-01T18:00:00Z",
			Description: "Retry failed webhooks instead of dropping them\n\nA merchant whose endpoint is down for a minute misses every event in that minute. R25 retries with exponential backoff; R26 parks events that still fail in a dead-letter queue we can replay. Fixes #6.",
			Reviews: []reviewSpec{
				{
					Title:     "webhooks: retry with exponential backoff",
					Files:     files("webhooks/retry.go", webhooksRetry),
					Reviewers: []person{jun},
					Checks:    passing("2026-10-01T18:07:00Z"),
					Threads: []threadSpec{{
						By:   jun,
						At:   "2026-10-02T09:12:00Z",
						Body: "Can we cap the delay? By attempt 12 this waits over an hour between tries.",
						File: "webhooks/retry.go",
						Line: 16,
					}},
				},
				{
					Title:     "webhooks: dead-letter queue",
					Files:     files("webhooks/deadletter.go", webhooksDeadLetter, "webhooks/deadletter_test.go", webhooksDeadLetterTest),
					Reviewers: []person{jun},
					Checks: []checkSpec{
						{Name: "test", State: "failure", At: "2026-10-01T18:09:00Z"},
						{Name: "lint", State: "success", At: "2026-10-01T18:04:00Z"},
					},
				},
			},
		},
		{
			Branch:      "refund-api",
			Author:      maya,
			At:          "2026-10-02T21:00:00Z",
			Description: "Refund a charge, in full or in part\n\nSupport issues refunds by hand in the processor's dashboard today, and the ledger never hears about them. R27 adds the refund model and its ledger entries; R28 adds POST /refunds. Fixes #3.",
			Reviews: []reviewSpec{
				{
					Title:     "billing: refund model",
					Files:     files("billing/refund.go", billingRefund),
					Reviewers: []person{demoUser, robin},
					Checks:    passing("2026-10-02T21:06:00Z"),
					LGTMs:     lgtm(robin, "2026-10-03T09:30:00Z"),
				},
				{
					Title:     "api: POST /refunds",
					Files:     files("api/refunds.go", apiRefunds, "api/router.go", apiRouterV3),
					Reviewers: []person{demoUser},
					Checks:    passing("2026-10-02T21:08:00Z"),
				},
			},
		},
		{
			Branch:      "ledger-rounding",
			Author:      jun,
			At:          "2026-10-03T14:00:00Z",
			Description: "Round currency conversions half to even\n\nRounding half up drifts by a cent every few thousand JPY conversions. Fixes #4.",
			Reviews: []reviewSpec{
				{
					Title:     "ledger: banker's rounding for conversions",
					Files:     files("ledger/round.go", ledgerRound, "ledger/round_test.go", ledgerRoundTest),
					Reviewers: []person{priya},
					Checks:    running("2026-10-03T14:05:00Z"),
					LGTMs:     lgtm(priya, "2026-10-03T16:20:00Z"),
				},
			},
		},
	},
	Issues: []issueSpec{
		{Number: 1, Title: "Run tests on every push", Author: jun, Labels: []string{"ci"}, At: "2026-08-11T09:00:00Z", ClosedAt: "2026-08-12T15:30:00Z", Comments: 1,
			Body: "We only run the tests by hand before a release. Add a workflow that runs `go test` and `golangci-lint` on every push."},
		{Number: 2, Title: "Ledger balances for multi-currency accounts", Author: maya, Labels: []string{"ledger"}, At: "2026-08-14T13:20:00Z", ClosedAt: "2026-08-21T17:12:00Z", Comments: 2,
			Body: "An account can hold USD and EUR, but `Balance` sums every entry as if they were one currency."},
		{Number: 3, Title: "Refund a charge in full or in part", Author: priya, Labels: []string{"feature", "billing"}, At: "2026-09-15T10:00:00Z", Comments: 3,
			Body: "Support issues refunds by hand in the processor's dashboard, and the ledger never hears about them. We need an API for full and partial refunds that writes the ledger entries too."},
		{Number: 4, Title: "Conversions drift by a cent on JPY", Author: robin, Labels: []string{"bug", "ledger"}, At: "2026-09-22T08:45:00Z", Comments: 2,
			Body: "Reconciling September, the ledger is off by 0.01 USD for every few thousand JPY conversions. We round half up; the processor rounds half to even."},
		{Number: 5, Title: "Rate limit the login endpoint", Author: robin, Labels: []string{"security"}, At: "2026-09-24T16:10:00Z", Comments: 1,
			Body: "Once login ships, nothing stops someone from trying a thousand passwords a second. Add a per-IP limit in front of it."},
		{Number: 6, Title: "Retry webhooks when the merchant's endpoint is down", Author: maya, Labels: []string{"feature", "webhooks"}, At: "2026-09-26T11:30:00Z", Comments: 4,
			Body: "We send each webhook once. If the merchant's server is restarting, they never hear about the payment."},
		{Number: 8, Title: "Document the webhook payload", Author: priya, Labels: []string{"docs"}, At: "2026-09-28T14:00:00Z", Comments: 0,
			Body: "Merchants keep asking which fields an `invoice.paid` event carries. A page with one example per event type would cover it."},
		{Number: 9, Title: "Log every request with its status and latency", Author: theo, Labels: []string{"observability"}, At: "2026-09-01T10:00:00Z", ClosedAt: "2026-09-03T16:50:00Z", Comments: 1,
			Body: "When a merchant reports a failed payment we have nothing to look at. One structured line per request would do."},
		{Number: 10, Title: "Sign webhook payloads", Author: robin, Labels: []string{"security", "webhooks"}, At: "2026-09-12T09:30:00Z", ClosedAt: "2026-09-17T18:35:00Z", Comments: 2,
			Body: "Anyone who learns a merchant's endpoint can post fake `invoice.paid` events to it. Sign each payload so merchants can check it came from us."},
		{Number: 11, Title: "A client retry charged a card twice", Author: maya, Labels: []string{"bug", "billing"}, At: "2026-09-20T18:05:00Z", ClosedAt: "2026-09-23T12:05:00Z", Comments: 5,
			Body: "The checkout timed out after the charge went through, retried, and charged again. Requests that move money need idempotency keys."},
		{Number: 13, Title: "Expose request metrics for the dashboard", Author: theo, Labels: []string{"observability"}, At: "2026-09-22T13:00:00Z", ClosedAt: "2026-09-26T16:05:00Z", Comments: 1,
			Body: "Grafana needs request counts and latency by status. A Prometheus endpoint on the server is enough."},
		{Number: 14, Title: "Customer emails are not unique", Author: priya, Labels: []string{"bug", "customers"}, At: "2026-10-02T15:20:00Z", Comments: 0,
			Body: "`Create` happily stores two customers with the same email, and support cannot tell which one paid."},
	},
}

// files is a review's changes, as path and contents pairs.
func files(pathsAndContents ...string) map[string]string {
	out := map[string]string{}
	for i := 0; i+1 < len(pathsAndContents); i += 2 {
		out[pathsAndContents[i]] = pathsAndContents[i+1]
	}
	return out
}

// lgtm is one approval by who, at.
func lgtm(who person, at string) []eventSpec {
	return []eventSpec{{who, at}}
}

// passing is the green test and lint checks, finished at.
func passing(at string) []checkSpec {
	return []checkSpec{{Name: "test", State: "success", At: at}, {Name: "lint", State: "success", At: at}}
}

// running is the test check still running and lint green, at.
func running(at string) []checkSpec {
	return []checkSpec{{Name: "test", State: "running", At: at}, {Name: "lint", State: "success", At: at}}
}
