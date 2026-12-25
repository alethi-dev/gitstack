package server_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// TestRegisterRoutesRequiresDevicesStore pins the Phase H requirement
// that Options.Devices is mandatory. Mirrors the existing nil-checks for
// Users / Repos / Sessions / Bus.
func TestRegisterRoutesRequiresDevicesStore(t *testing.T) {
	t.Parallel()
	sqlDB := dbtest.Open(t)
	sess := sessions.NewStore(sqlDB)
	opts := server.Options{
		Users:    users.NewPostgresStore(sqlDB),
		Repos:    registry.NewPostgresStore(sqlDB),
		RepoRoot: repocachetest.Root(t),
		Sessions: sess,
		Bus:      events.New(),
		// Devices: intentionally nil
	}
	if err := server.RegisterRoutes(chi.NewRouter(), opts); err == nil {
		t.Fatal("RegisterRoutes accepted nil Options.Devices; want error")
	}
}

// settingsDevice adds a device for uid.
func settingsDevice(t *testing.T, opts server.Options, uid, name, created, lastSeen string) string {
	t.Helper()
	id, _ := ulid.New()
	if err := opts.Devices.Create(context.Background(), devices.Device{
		ULID: id, UserULID: uid, Name: name, TokenHash: "sha256:" + id,
		CreatedAt: created, LastSeenAt: lastSeen, LastSeenIP: "203.0.113.7",
	}); err != nil {
		t.Fatalf("Devices.Create: %v", err)
	}
	return id
}

// settingsPost POSTs form to path as an htmx request from session sid.
func settingsPost(t *testing.T, hs *httptest.Server, sid, path string, form url.Values) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, hs.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-settings")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func ago(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339) }

// TestSettingsDevices_RendersCallerDevicesOnly pins the section's rows: the
// caller's devices with humanized times, never another user's.
func TestSettingsDevices_RendersCallerDevicesOnly(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	joel, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
	alice, _ := settingsViewer(t, opts, users.User{Handle: "alice"})
	mine := settingsDevice(t, opts, joel, "joel-mbp", "2026-05-22T00:00:00Z", ago(4*time.Minute))
	theirs := settingsDevice(t, opts, alice, "alice-laptop", "2026-05-22T00:00:00Z", "")

	status, _, html := settingsGet(t, hs, sid, "/settings")
	if status != http.StatusOK {
		t.Fatalf("status = %d; body=%s", status, html)
	}
	for _, want := range []string{
		`data-device-row="` + mine + `"`,
		"joel-mbp",
		"Last seen 4 minutes ago",
		"added May 22",
		`title="2026-05-22 00:00 UTC"`,
		`data-tone="green"`,
		"1 signed in",
		`aria-label="Revoke joel-mbp"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("body missing %q", want)
		}
	}
	if strings.Contains(html, "alice-laptop") || strings.Contains(html, theirs) {
		t.Error("another user's device leaked into the page")
	}
}

// An agent's token (gs login --agent) carries the Agent chip; a person's
// token does not.
func TestSettingsDevices_AgentChip(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	joel, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
	person := settingsDevice(t, opts, joel, "joel-mbp", "2026-05-22T00:00:00Z", ago(4*time.Minute))
	agentID, _ := ulid.New()
	if err := opts.Devices.Create(context.Background(), devices.Device{
		ULID: agentID, UserULID: joel, Name: "joel-agent", TokenHash: "sha256:" + agentID,
		CreatedAt: "2026-05-22T00:00:00Z", LastSeenAt: ago(time.Minute), Agent: true,
	}); err != nil {
		t.Fatal(err)
	}
	_, _, html := settingsGet(t, hs, sid, "/settings")
	rowOf := func(id string) string {
		i := strings.Index(html, `data-device-row="`+id+`"`)
		if i < 0 {
			t.Fatalf("no row for %s", id)
		}
		row := html[i:]
		if j := strings.Index(row[1:], "data-device-row="); j >= 0 {
			row = row[:j+1]
		}
		return row
	}
	if row := rowOf(agentID); !strings.Contains(row, "data-device-agent") || !strings.Contains(row, ">Agent</span>") {
		t.Errorf("the agent token's row has no Agent chip:\n%s", row)
	}
	if strings.Count(html, "data-device-agent") != 1 || strings.Contains(rowOf(person), "data-device-agent") {
		t.Error("a person's token shows the Agent chip")
	}
}

func TestSettingsDevices_EmptyState(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
	_, _, html := settingsGet(t, hs, sid, "/settings")
	for _, want := range []string{"data-devices-empty", "No devices yet"} {
		if !strings.Contains(html, want) {
			t.Errorf("body missing %q", want)
		}
	}
}

func TestSettingsDevices_IdleNotice(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	joel, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
	settingsDevice(t, opts, joel, "joel-mbp", ago(200*24*time.Hour), ago(time.Hour/2))
	settingsDevice(t, opts, joel, "old-thinkpad", ago(300*24*time.Hour), ago(94*24*time.Hour+time.Hour))
	_, _, html := settingsGet(t, hs, sid, "/settings")
	for _, want := range []string{
		"data-devices-idle",
		"has not been seen in 94 days.",
		"Revoke it",
		"2 signed in, 1 idle",
		`data-tone="amber"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("body missing %q", want)
		}
	}
}

// TestSettingsDevices_Revoke pins the single-device revoke: the caller's own
// device goes, the fragment re-renders without it plus an oob rail entry,
// and someone else's device id is ignored.
func TestSettingsDevices_Revoke(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	joel, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
	alice, _ := settingsViewer(t, opts, users.User{Handle: "alice"})
	mine := settingsDevice(t, opts, joel, "joel-mbp", ago(time.Hour), ago(time.Minute))
	theirs := settingsDevice(t, opts, alice, "alice-laptop", ago(time.Hour), "")

	status, body := settingsPost(t, hs, sid, "/settings/devices/"+mine+"/revoke", nil)
	if status != http.StatusOK {
		t.Fatalf("status = %d; body=%s", status, body)
	}
	if _, ok := opts.Devices.ByULID(context.Background(), mine); ok {
		t.Error("own device survived the revoke")
	}
	for _, want := range []string{`id="devices"`, "No devices yet", `hx-swap-oob="true"`, `id="settings-rail-devices"`} {
		if !strings.Contains(body, want) {
			t.Errorf("fragment missing %q; body=%s", want, body)
		}
	}

	settingsPost(t, hs, sid, "/settings/devices/"+theirs+"/revoke", nil)
	if _, ok := opts.Devices.ByULID(context.Background(), theirs); !ok {
		t.Error("revoke deleted another user's device")
	}
}

// failingDevices is a devices.Store whose Delete always fails.
type failingDevices struct{ devices.Store }

func (failingDevices) Delete(context.Context, string) error { return errors.New("disk on fire") }

func TestSettingsDevices_RevokeFailureShowsInlineError(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.Devices = failingDevices{o.Devices}
	})
	joel, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
	id := settingsDevice(t, opts, joel, "joel-mbp", ago(time.Hour), ago(time.Minute))
	_, body := settingsPost(t, hs, sid, "/settings/devices/"+id+"/revoke", nil)
	i := strings.Index(body, "data-settings-confirm-error")
	if i < 0 {
		t.Fatalf("error line missing; body=%s", body)
	}
	if tag := body[strings.LastIndex(body[:i], "<"):i]; strings.Contains(tag, "hidden") {
		t.Errorf("error line rendered hidden: %s", tag)
	}
	if !strings.Contains(body, "Couldn't revoke this device. Try again.") {
		t.Errorf("error copy missing; body=%s", body)
	}
}

// TestSettingsDevices_RevokeIdle pins the bulk revoke's server-side
// re-check: only listed devices that are the caller's AND still idle go.
func TestSettingsDevices_RevokeIdle(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	joel, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
	alice, _ := settingsViewer(t, opts, users.User{Handle: "alice"})
	idle := settingsDevice(t, opts, joel, "old-thinkpad", ago(300*24*time.Hour), ago(94*24*time.Hour+time.Hour))
	neverSeen := settingsDevice(t, opts, joel, "build-box", ago(120*24*time.Hour), "")
	active := settingsDevice(t, opts, joel, "joel-mbp", ago(300*24*time.Hour), ago(time.Minute))
	unlisted := settingsDevice(t, opts, joel, "spare", ago(300*24*time.Hour), ago(100*24*time.Hour))
	theirs := settingsDevice(t, opts, alice, "alice-old", ago(300*24*time.Hour), ago(200*24*time.Hour))

	form := url.Values{"ulid": {idle, neverSeen, active, theirs}}
	status, body := settingsPost(t, hs, sid, "/settings/devices/revoke-idle", form)
	if status != http.StatusOK {
		t.Fatalf("status = %d; body=%s", status, body)
	}
	for id, wantGone := range map[string]bool{idle: true, neverSeen: true, active: false, unlisted: false, theirs: false} {
		if _, ok := opts.Devices.ByULID(context.Background(), id); ok == wantGone {
			t.Errorf("device %s present=%v; want gone=%v", id, ok, wantGone)
		}
	}
	if !strings.Contains(body, "2 signed in, 1 idle") {
		t.Errorf("fragment rail line not updated; body=%s", body)
	}
}
