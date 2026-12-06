// Package webhook is the connector for any builder GitStack has no named
// connector for (docs/design/2026-10-03-connectors.md, CI without GitHub
// Actions, item 2). It has a fixed contract and one setting, an HTTPS
// URL: there are no request templates, so CI services stay code, not
// config.
//
//   - Out: a check request is a POST of JSON (ChecksDelivery, event
//     "checks", and "cancel" to stop it) to the URL, signed
//     X-GitStack-Signature: t=<unix>,v1=<hex HMAC-SHA256 of "<t>.<body>">
//     with the integration's signing secret
//     (docs/design/2026-12-05-policy-star-checks.md). Any 2xx is
//     delivered; anything else is tried again by the request queue, with
//     the same delivery id, so the builder can dedupe. A re-run is a
//     Delivery (event "rerun"), signed the same way.
//   - In: the builder reports results to the checks API with the
//     integration's token (httpapi's POST .../commits/{sha}/checks).
//   - No poll: a check requested but never reported reads as missing.
//
// The client refuses to reach loopback, private, link-local and cloud
// metadata addresses, checked after DNS resolves so a rebinding name
// cannot either, unless the operator allows private addresses
// (GITSTACK_CI_WEBHOOK_ALLOW_PRIVATE, for a self-host whose builder is on
// its own network). It follows no redirect, gives up after 10 seconds and
// never reads the response body.
package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
)

// SettingURL is the Settings key of the builder's URL.
const SettingURL = "url"

// Timeout bounds one delivery.
const Timeout = 10 * time.Second

// Delivery is the JSON body of a re-run (event "rerun").
type Delivery struct {
	// Delivery is the re-run's id, the same on every attempt.
	Delivery    string `json:"delivery"`
	Event       string `json:"event"`
	Repo        string `json:"repo"`
	Ref         string `json:"ref"`
	SHA         string `json:"sha"`
	Integration string `json:"integration"`
	CloneURL    string `json:"clone_url"`
	// Rerun is the check a re-run asks about, with only its failed parts
	// when FailedOnly.
	Rerun      string `json:"rerun,omitempty"`
	FailedOnly bool   `json:"failed_only,omitempty"`
}

// ChecksDelivery is the JSON body of a check request, and of its cancel
// (event "cancel"): docs/design/2026-12-05-policy-star-checks.md, Request
// and result. The builder reports each listed check to the checks API with
// the integration's token, naming request.
type ChecksDelivery struct {
	// Delivery is this send's id, the same on every attempt; Request is
	// the request's, the same on its cancel.
	Delivery string              `json:"delivery"`
	Request  string              `json:"request"`
	Event    string              `json:"event"`
	Repo     string              `json:"repo"`
	Target   connect.Target      `json:"target"`
	Checks   []connect.CheckSpec `json:"checks"`
	CloneURL string              `json:"clone_url"`
	Deadline string              `json:"deadline"`
}

// CI is the webhook connector.
type CI struct {
	// PublicURL is the server's own URL, for the clone URL a delivery
	// carries.
	PublicURL string
	// AllowPrivate lets deliveries reach private addresses (a self-host's
	// own network). Loopback stays refused unless AllowLoopback is set too
	// (tests and the dev sandbox only, beside dev login), which also allows
	// a plain http URL, for a receiver on the same machine. Metadata
	// addresses are always refused.
	AllowPrivate, AllowLoopback bool
	// TLS, when set, is the client's TLS config (tests trust their own
	// certificate with it).
	TLS *tls.Config
	// Now is the clock signatures are stamped with; nil is time.Now.
	Now func() time.Time
}

var _ connect.CI = CI{}

func (CI) Kind() string  { return "webhook" }
func (CI) Label() string { return "Webhook" }

func (CI) Setup() []connect.Field {
	return []connect.Field{{Key: SettingURL, Label: "Builder URL", Placeholder: "https://ci.example.com/gitstack",
		Help: "GitStack posts each check request here, signed with the integration's secret."}}
}

// Validate checks the URL: HTTPS, a host, no credentials, no fragment.
// It does not call it: a builder need not answer anything but a delivery.
func (c CI) Validate(_ context.Context, settings, _ map[string]string) (connect.Validated, error) {
	u, err := c.sender().CheckURL(settings[SettingURL], "the builder's URL, like https://ci.example.com/gitstack")
	if err != nil {
		return connect.Validated{}, err
	}
	return connect.Validated{Settings: map[string]string{SettingURL: u}, RemoteID: u}, nil
}

// RemoteName is the builder URL's host (with its port, if any): a reader
// sees which builder it is, never the URL's path or query, which may carry
// a secret. "" when remoteID is not a URL with a host.
func (CI) RemoteName(remoteID string) string {
	u, err := url.Parse(remoteID)
	if err != nil {
		return ""
	}
	return u.Host
}

var _ connect.RemoteNamer = CI{}

// CheckNames is nil: the builder decides what it reports.
func (CI) CheckNames(connect.Integration) []string { return nil }

// EventRerun is the event of a re-run's delivery: it asks about one check
// (Delivery.Rerun) of a commit the builder was asked about before, whatever
// first started it.
const EventRerun = "rerun"

// Rerun sends a new delivery asking about run's check again.
func (c CI) Rerun(ctx context.Context, in connect.Integration, run connect.Run, failedOnly bool) (connect.Run, error) {
	d := Delivery{Delivery: run.ExternalID + "-rerun-" + strconv.FormatInt(c.now().Unix(), 10), Event: EventRerun,
		Repo: in.Repo.QualifiedName(), Ref: run.Ref, SHA: run.CommitSHA, Integration: in.ID, CloneURL: c.cloneURL(in),
		Rerun: run.CheckName, FailedOnly: failedOnly}
	if err := c.post(ctx, in, d.Event, d.Delivery, d); err != nil {
		return connect.Run{}, err
	}
	return connect.Run{CommitSHA: run.CommitSHA, ExternalID: d.Delivery, CheckName: run.CheckName, Outcome: checks.OutcomeRunning}, nil
}

// RequestChecks sends req as one signed ChecksDelivery. The delivery id is
// the same on every attempt, so a builder that got it before can tell.
func (c CI) RequestChecks(ctx context.Context, in connect.Integration, req connect.CheckRequest) (connect.Run, error) {
	d := c.checksDelivery(in, req, connect.EventChecks)
	if err := c.post(ctx, in, d.Event, d.Delivery, d); err != nil {
		return connect.Run{}, err
	}
	return connect.Run{CommitSHA: req.Target.SHA, ExternalID: req.ID, Ref: req.Target.Ref}, nil
}

// CancelChecks sends req's envelope again with the event "cancel" and the
// cancel's own delivery id. GitStack cannot see whether the builder was
// still going: it reports what happened through the checks API.
func (c CI) CancelChecks(ctx context.Context, in connect.Integration, req connect.CheckRequest, _ connect.Run) error {
	d := c.checksDelivery(in, req, connect.EventCancel)
	return c.post(ctx, in, d.Event, d.Delivery, d)
}

// EventTest is a test delivery's event: an owner checking the builder's
// URL and secret. It asks the builder to run nothing.
const EventTest = "test"

// TestDelivery is a test delivery's body.
type TestDelivery struct {
	Delivery string `json:"delivery"`
	Event    string `json:"event"`
	Repo     string `json:"repo"`
	CloneURL string `json:"clone_url"`
}

// Test sends in's builder a signed test delivery (event "test") and
// answers the HTTP status it answered; an error when it could not be
// reached (or the URL is refused by the SSRF rules), whatever the status.
func (c CI) Test(ctx context.Context, in connect.Integration, delivery string) (int, error) {
	raw, err := json.Marshal(TestDelivery{Delivery: delivery, Event: EventTest, Repo: in.Repo.QualifiedName(),
		CloneURL: c.cloneURL(in)})
	if err != nil {
		return 0, err
	}
	res, err := c.sender().Post(ctx, Post{URL: in.Settings[SettingURL], Secret: in.Secrets[connect.WebhookSecret],
		Event: EventTest, Delivery: delivery, Body: raw, Timeout: Timeout})
	if err != nil {
		return 0, err
	}
	return res.Status, nil
}

func (c CI) checksDelivery(in connect.Integration, req connect.CheckRequest, event string) ChecksDelivery {
	cs := make([]connect.CheckSpec, 0, len(req.Checks))
	for _, ch := range req.Checks {
		if ch.Labels == nil {
			ch.Labels = []string{}
		}
		cs = append(cs, ch)
	}
	d := ChecksDelivery{Delivery: req.Delivery, Request: req.ID, Event: event, Repo: in.Repo.QualifiedName(),
		Target: req.Target, Checks: cs, CloneURL: c.cloneURL(in)}
	if !req.Deadline.IsZero() {
		d.Deadline = req.Deadline.UTC().Format(time.RFC3339)
	}
	return d
}

// cloneURL is in's repo's clone URL on this server.
func (c CI) cloneURL(in connect.Integration) string {
	return strings.TrimRight(c.PublicURL, "/") + "/" + in.Repo.QualifiedName() + ".git"
}

// Webhook is unsupported: a builder reports through the checks API.
func (CI) Webhook(context.Context, connect.Integration, *http.Request) ([]connect.CheckUpdate, error) {
	return nil, connect.ErrUnsupported
}

// Poll is unsupported: a webhook builder has no API GitStack knows.
func (CI) Poll(context.Context, connect.Integration, connect.Run) ([]connect.CheckUpdate, error) {
	return nil, connect.ErrUnsupported
}

func (c CI) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Sign is the X-GitStack-Signature header of body under secret at ts.
func Sign(body []byte, secret string, ts time.Time) string {
	stamp := strconv.FormatInt(ts.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(stamp + "."))
	mac.Write(body)
	return "t=" + stamp + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}

// sender is the CI kind's signed POST.
func (c CI) sender() Sender {
	return Sender{AllowPrivate: c.AllowPrivate, AllowLoopback: c.AllowLoopback, TLS: c.TLS, Now: c.Now, UserAgent: "GitStack-Webhook"}
}

// post sends body, as JSON, signed.
func (c CI) post(ctx context.Context, in connect.Integration, event, delivery string, body any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	// The body is never read: what a builder answers says nothing GitStack
	// uses, and an endless body must not hold the delivery.
	res, err := c.sender().Post(ctx, Post{URL: in.Settings[SettingURL], Secret: in.Secrets[connect.WebhookSecret],
		Event: event, Delivery: delivery, Body: raw, Timeout: Timeout})
	if err != nil {
		return err
	}
	if res.Status < 200 || res.Status > 299 {
		return fmt.Errorf("webhook: the builder answered %d", res.Status)
	}
	return nil
}

// refused names the kind of address ip is when deliveries never reach it,
// "" when they may.
func (c CI) refused(ip netip.Addr) string { return c.sender().refused(ip) }
