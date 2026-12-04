package server_test

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/email"
	"github.com/alethi-dev/gitstack/internal/server/identity/invites"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// fakeSender implements server.InviteSender. Sends are captured; done
// callbacks are held so tests can complete them deterministically (the real
// client runs them on a detached goroutine).
type fakeSender struct {
	mu      sync.Mutex
	enabled bool
	sent    []email.Invite
	dones   []func(error)
}

func (f *fakeSender) Enabled() bool { return f.enabled }

func (f *fakeSender) SendInviteAsync(inv email.Invite, done func(error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, inv)
	f.dones = append(f.dones, done)
}

// take returns the nth captured send and its done callback.
func (f *fakeSender) take(t *testing.T, n int) (email.Invite, func(error)) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) <= n {
		t.Fatalf("fake sender has %d sends; want at least %d", len(f.sent), n+1)
	}
	return f.sent[n], f.dones[n]
}

func (f *fakeSender) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

func newEmailTestServer(t *testing.T, enabled bool) (*fakeSender, string, server.Options) {
	t.Helper()
	fake := &fakeSender{enabled: enabled}
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.InviteEmail = fake
	})
	return fake, hs.URL, opts
}

// deliveryOf reads one invite's persisted delivery state through the service.
func deliveryOf(t *testing.T, opts server.Options, inviterULID, ulid string) (string, string) {
	t.Helper()
	list, err := opts.Invites.ListByInviter(context.Background(), inviterULID)
	if err != nil {
		t.Fatalf("ListByInviter: %v", err)
	}
	for _, inv := range list {
		if inv.ULID == ulid {
			return inv.DeliveryStatus, inv.DeliveryError
		}
	}
	t.Fatalf("invite %s not found", ulid)
	return "", ""
}

// createInvite posts the create form and returns the created invite's ULID.
func createInvite(t *testing.T, base, sid, csrf string, opts server.Options, inviterULID, addr string) string {
	t.Helper()
	resp, body := postForm(t, base, "/settings/invites", sid, csrf,
		url.Values{"email": {addr}}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("create status = %d; body=%s", resp.StatusCode, body)
	}
	list, err := opts.Invites.ListByInviter(context.Background(), inviterULID)
	if err != nil {
		t.Fatalf("ListByInviter: %v", err)
	}
	for _, inv := range list {
		if inv.Email == addr {
			return inv.ULID
		}
	}
	t.Fatalf("created invite for %s not found", addr)
	return ""
}

func TestInviteCreate_EnabledSendFiresPendingThenSent(t *testing.T) {
	t.Parallel()
	fake, base, opts := newEmailTestServer(t, true)
	alice, sid := seedInviteUser(t, opts, "alice", false)

	ulid := createInvite(t, base, sid, "csrf-alice", opts, alice.ULID, "friend@example.com")

	// Fired: status is pending before the background send reports back.
	if status, _ := deliveryOf(t, opts, alice.ULID, ulid); status != invites.DeliveryPending {
		t.Errorf("delivery after fire = %q; want pending", status)
	}
	msg, done := fake.take(t, 0)
	if msg.RecipientEmail != "friend@example.com" {
		t.Errorf("recipient = %q", msg.RecipientEmail)
	}
	if !strings.Contains(msg.InviteURL, "/invite/") {
		t.Errorf("invite URL = %q; want a full /invite/<token> link", msg.InviteURL)
	}
	if msg.InviterHandle != "alice" {
		t.Errorf("inviter handle = %q", msg.InviterHandle)
	}
	if msg.ExpiresAt.IsZero() {
		t.Error("expiry not set on the email")
	}

	// done(nil) with a real (enabled) client -> sent.
	done(nil)
	if status, errText := deliveryOf(t, opts, alice.ULID, ulid); status != invites.DeliverySent || errText != "" {
		t.Errorf("delivery after done(nil) = %q/%q; want sent/empty", status, errText)
	}
}

func TestInviteCreate_SendFailureRecordsFailedWithReason(t *testing.T) {
	t.Parallel()
	fake, base, opts := newEmailTestServer(t, true)
	alice, sid := seedInviteUser(t, opts, "alice", false)

	ulid := createInvite(t, base, sid, "csrf-alice", opts, alice.ULID, "friend@example.com")
	_, done := fake.take(t, 0)
	done(errors.New("email: resend returned status 500"))

	status, errText := deliveryOf(t, opts, alice.ULID, ulid)
	if status != invites.DeliveryFailed {
		t.Errorf("delivery = %q; want failed", status)
	}
	if errText != "email: resend returned status 500" {
		t.Errorf("delivery_error = %q", errText)
	}
}

func TestInviteCreate_LogOnlyModeStaysNone(t *testing.T) {
	t.Parallel()
	fake, base, opts := newEmailTestServer(t, false)
	alice, sid := seedInviteUser(t, opts, "alice", false)

	ulid := createInvite(t, base, sid, "csrf-alice", opts, alice.ULID, "friend@example.com")

	// The log-only client still gets the fire (so the rendered email lands
	// in the dev log)...
	if got := fake.count(); got != 1 {
		t.Errorf("sends = %d; want 1", got)
	}
	// ...but persisted state must never claim 'sent' (or even 'pending'):
	// nothing was, or will be, delivered.
	if status, _ := deliveryOf(t, opts, alice.ULID, ulid); status != invites.DeliveryNone {
		t.Errorf("delivery in log-only mode = %q; want none", status)
	}
}

// TestInviteCreate_LinkOnlyNeverSends covers link-first invites (#176): a
// create with no email produces a normal one-time link but fires NO send —
// even with a fully enabled email client — and the row stays 'none' ("link
// only" badge) with no re-send button.
func TestInviteCreate_LinkOnlyNeverSends(t *testing.T) {
	t.Parallel()
	fake, base, opts := newEmailTestServer(t, true)
	alice, sid := seedInviteUser(t, opts, "alice", false)

	resp, html := postForm(t, base, "/settings/invites", sid, "csrf-alice", url.Values{}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("create status = %d; body=%s", resp.StatusCode, html)
	}
	if !strings.Contains(html, "Invite link created") || !strings.Contains(html, "/invite/") {
		t.Errorf("response missing the one-time link banner; body=%s", html)
	}
	if !strings.Contains(html, `data-invite-delivery="none"`) || !strings.Contains(html, "link only") {
		t.Errorf("pending row missing the link-only badge; body=%s", html)
	}
	if strings.Contains(html, "data-resend-invite") {
		t.Errorf("link-only invite rendered a re-send button; body=%s", html)
	}
	if got := fake.count(); got != 0 {
		t.Errorf("sends = %d; want 0 for a link-only invite", got)
	}
	list, err := opts.Invites.ListByInviter(context.Background(), alice.ULID)
	if err != nil || len(list) != 1 {
		t.Fatalf("stored invites = %+v, %v", list, err)
	}
	if list[0].Email != "" || list[0].DeliveryStatus != invites.DeliveryNone {
		t.Errorf("row = email %q, delivery %q; want empty/none", list[0].Email, list[0].DeliveryStatus)
	}
}

// TestInviteCreate_LabelNeverSends covers the free-form label form of the
// field: any non-email string is accepted, shown in the one-time banner and
// the pending table, and behaves like a link-only invite for delivery — no
// send fires even with a fully enabled email client.
func TestInviteCreate_LabelNeverSends(t *testing.T) {
	t.Parallel()
	fake, base, opts := newEmailTestServer(t, true)
	alice, sid := seedInviteUser(t, opts, "alice", false)

	resp, html := postForm(t, base, "/settings/invites", sid, "csrf-alice",
		url.Values{"email": {"met at the conf"}}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("create status = %d; body=%s", resp.StatusCode, html)
	}
	if !strings.Contains(html, "Invite for") || !strings.Contains(html, "met at the conf") {
		t.Errorf("response missing the labeled one-time link banner; body=%s", html)
	}
	if !strings.Contains(html, `data-invite-delivery="none"`) || !strings.Contains(html, "link only") {
		t.Errorf("pending row missing the link-only badge; body=%s", html)
	}
	if strings.Contains(html, "data-resend-invite") {
		t.Errorf("label invite rendered a re-send button; body=%s", html)
	}
	if got := fake.count(); got != 0 {
		t.Errorf("sends = %d; want 0 for a label invite", got)
	}
	list, err := opts.Invites.ListByInviter(context.Background(), alice.ULID)
	if err != nil || len(list) != 1 {
		t.Fatalf("stored invites = %+v, %v", list, err)
	}
	if list[0].Email != "met at the conf" || list[0].DeliveryStatus != invites.DeliveryNone {
		t.Errorf("row = email %q, delivery %q; want label/none", list[0].Email, list[0].DeliveryStatus)
	}
}

// tokenFromLink extracts the raw invite token from a full invite URL.
func tokenFromLink(t *testing.T, link string) string {
	t.Helper()
	i := strings.LastIndex(link, "/invite/")
	if i < 0 {
		t.Fatalf("link %q has no /invite/ segment", link)
	}
	raw, err := url.PathUnescape(link[i+len("/invite/"):])
	if err != nil {
		t.Fatalf("unescape token: %v", err)
	}
	return raw
}

func TestInviteResend_RotatesTokenAndShowsFreshLink(t *testing.T) {
	t.Parallel()
	fake, base, opts := newEmailTestServer(t, true)
	alice, sid := seedInviteUser(t, opts, "alice", false)

	ulid := createInvite(t, base, sid, "csrf-alice", opts, alice.ULID, "friend@example.com")
	first, done := fake.take(t, 0)
	done(errors.New("email: resend returned status 500"))
	oldToken := tokenFromLink(t, first.InviteURL)

	// The failed state renders a delivery badge and the re-send button.
	resp, page := getWithSession(t, base, "/settings", sid)
	if resp.StatusCode != 200 {
		t.Fatalf("GET status = %d", resp.StatusCode)
	}
	if !strings.Contains(page, `data-invite-delivery="failed"`) || !strings.Contains(page, "email failed") {
		t.Errorf("page missing failed delivery badge; body=%s", page)
	}
	if !strings.Contains(page, `data-resend-invite="`+ulid+`"`) {
		t.Errorf("page missing re-send button; body=%s", page)
	}

	resp, body := postForm(t, base, "/settings/invites/"+ulid+"/resend", sid, "csrf-alice", url.Values{}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("resend status = %d; body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "data-invite-resent") {
		t.Errorf("resend response missing fresh-link banner; body=%s", body)
	}
	// A second send was fired with a rotated link and the state is pending
	// again.
	second, done2 := fake.take(t, 1)
	newToken := tokenFromLink(t, second.InviteURL)
	if newToken == oldToken {
		t.Fatal("resend reused the old token; want rotation")
	}
	if status, _ := deliveryOf(t, opts, alice.ULID, ulid); status != invites.DeliveryPending {
		t.Errorf("delivery after resend = %q; want pending", status)
	}
	done2(nil)
	if status, _ := deliveryOf(t, opts, alice.ULID, ulid); status != invites.DeliverySent {
		t.Errorf("delivery after resend done(nil) = %q; want sent", status)
	}

	// Single-use property across rotation: the old link is dead, the new
	// one claims.
	if _, err := opts.Invites.Peek(context.Background(), oldToken); !errors.Is(err, invites.ErrNotFound) {
		t.Errorf("Peek(old token) = %v; want ErrNotFound", err)
	}
	if _, err := opts.Invites.Claim(context.Background(), newToken); err != nil {
		t.Errorf("Claim(new token) = %v; want success", err)
	}
}

func TestInviteResend_OwnInvitesOnly(t *testing.T) {
	t.Parallel()
	fake, base, opts := newEmailTestServer(t, true)
	alice, sidAlice := seedInviteUser(t, opts, "alice", false)
	_, sidBob := seedInviteUser(t, opts, "bob", false)

	ulid := createInvite(t, base, sidAlice, "csrf-alice", opts, alice.ULID, "friend@example.com")
	first, done := fake.take(t, 0)
	done(errors.New("boom"))
	oldToken := tokenFromLink(t, first.InviteURL)

	resp, body := postForm(t, base, "/settings/invites/"+ulid+"/resend", sidBob, "csrf-bob", url.Values{}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("resend status = %d", resp.StatusCode)
	}
	if !strings.Contains(body, "No such invite.") {
		t.Errorf("cross-user resend did not refuse; body=%s", body)
	}
	// Refused: no rotation, no extra send.
	if _, err := opts.Invites.Peek(context.Background(), oldToken); err != nil {
		t.Errorf("Peek(old token) after refused resend = %v; want still claimable", err)
	}
	if got := fake.count(); got != 1 {
		t.Errorf("sends = %d; want 1 (no resend fired)", got)
	}
}

func TestInviteResend_RejectsUntrustedHostBeforeRotatingOrSending(t *testing.T) {
	t.Parallel()
	fake, base, opts := newEmailTestServer(t, true)
	alice, sid := seedInviteUser(t, opts, "alice", false)

	ulid := createInvite(t, base, sid, "csrf-alice", opts, alice.ULID, "friend@example.com")
	first, done := fake.take(t, 0)
	done(errors.New("initial delivery failed"))
	oldToken := tokenFromLink(t, first.InviteURL)

	resp, body := postFormWithHost(t, base, "/settings/invites/"+ulid+"/resend", sid, "csrf-alice", url.Values{}, true, "attacker.example")
	if resp.StatusCode != 200 {
		t.Fatalf("resend status = %d; body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "Invite links are unavailable. Contact the server administrator.") {
		t.Errorf("body missing trusted URL error; body=%s", body)
	}
	if _, err := opts.Invites.Peek(context.Background(), oldToken); err != nil {
		t.Errorf("Peek(old token) after rejected resend = %v; want still claimable", err)
	}
	if got := fake.count(); got != 1 {
		t.Errorf("sends = %d; want 1 (no resend fired)", got)
	}
	if status, errText := deliveryOf(t, opts, alice.ULID, ulid); status != invites.DeliveryFailed || errText != "initial delivery failed" {
		t.Errorf("delivery after rejected resend = (%q, %q); want original failed state", status, errText)
	}
}

func TestInviteResend_RefusesNonPending(t *testing.T) {
	t.Parallel()
	fake, base, opts := newEmailTestServer(t, true)
	alice, sid := seedInviteUser(t, opts, "alice", false)

	ulid := createInvite(t, base, sid, "csrf-alice", opts, alice.ULID, "friend@example.com")
	first, done := fake.take(t, 0)
	done(nil)
	if _, err := opts.Invites.Claim(context.Background(), tokenFromLink(t, first.InviteURL)); err != nil {
		t.Fatalf("Claim: %v", err)
	}

	resp, body := postForm(t, base, "/settings/invites/"+ulid+"/resend", sid, "csrf-alice", url.Values{}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("resend status = %d", resp.StatusCode)
	}
	if !strings.Contains(body, "That invite can no longer be re-sent.") {
		t.Errorf("accepted-invite resend did not refuse; body=%s", body)
	}
	if got := fake.count(); got != 1 {
		t.Errorf("sends = %d; want 1", got)
	}
}

func TestInviteResend_404WithoutEmailSeam(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t) // no InviteEmail wired
	alice, sid := seedInviteUser(t, opts, "alice", false)

	ulid := createInvite(t, hs.URL, sid, "csrf-alice", opts, alice.ULID, "friend@example.com")
	resp, _ := postForm(t, hs.URL, "/settings/invites/"+ulid+"/resend", sid, "csrf-alice", url.Values{}, true)
	if resp.StatusCode != 404 {
		t.Errorf("resend without email seam = %d; want 404", resp.StatusCode)
	}
}

func TestInviteCreate_NoEmailSeamStillCreates(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t) // no InviteEmail wired
	alice, sid := seedInviteUser(t, opts, "alice", false)

	ulid := createInvite(t, hs.URL, sid, "csrf-alice", opts, alice.ULID, "friend@example.com")
	if status, _ := deliveryOf(t, opts, alice.ULID, ulid); status != invites.DeliveryNone {
		t.Errorf("delivery with no seam = %q; want none", status)
	}
}

// TestInviteCreate_BannerClaimsEmailOnlyWhenSending pins that the one-time
// link banner says the invite is being emailed only when this server really
// sends email and the field held an address; otherwise it keeps the
// copy-the-link wording.
func TestInviteCreate_BannerClaimsEmailOnlyWhenSending(t *testing.T) {
	t.Parallel()
	const emailing = "We&#39;re emailing it to them; you can also copy the link now. It is shown only once."
	for _, tc := range []struct {
		name    string
		enabled bool
		addr    string
		want    bool
	}{
		{"sending, address", true, "friend@example.com", true},
		{"log-only, address", false, "friend@example.com", false},
		{"sending, label", true, "met at the conf", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, base, opts := newEmailTestServer(t, tc.enabled)
			_, sid := seedInviteUser(t, opts, "alice", false)
			_, body := postForm(t, base, "/settings/invites", sid, "csrf-alice", url.Values{"email": {tc.addr}}, true)
			if got := strings.Contains(body, emailing) || strings.Contains(body, strings.ReplaceAll(emailing, "&#39;", "'")); got != tc.want {
				t.Errorf("banner claims emailing = %v; want %v; body=%s", got, tc.want, body)
			}
			if !strings.Contains(body, "data-invite-created") {
				t.Errorf("one-time link banner missing; body=%s", body)
			}
		})
	}
}
