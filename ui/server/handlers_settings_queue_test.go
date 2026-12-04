package server_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// queueChecked reports which mode's radio the page or fragment checks.
func queueChecked(html string) string {
	for _, m := range users.PRQueueModes {
		if strings.Contains(html, `value="`+string(m)+`" checked`) {
			return string(m)
		}
	}
	return ""
}

// TestSettings_QueueSection pins the Queue section end to end: a new account
// shows the default, a change saves through the htmx POST (the session's
// CSRF token in X-CSRF-Token, as shell.js sends it) and answers with the
// section and its rail line, and a reload reads the saved choice back. An
// unknown mode is refused and leaves the stored choice alone.
func TestSettings_QueueSection(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, sid := settingsViewer(t, opts, users.User{Handle: "joel"})

	_, _, html := settingsGet(t, hs, sid, "/settings")
	for _, want := range []string{
		`id="queue"`, `GitHub PRs stay in my queue`, `hx-post="/settings/queue"`,
		`Until I approve`, `When the author responds`, `Only while requested`,
		`data-settings-rail-text>Until you approve<`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("settings page missing %q", want)
		}
	}
	if got := queueChecked(html); got != string(users.PRQueueUntilApproved) {
		t.Fatalf("checked = %q; want the default %q", got, users.PRQueueUntilApproved)
	}

	status, frag := settingsPost(t, hs, sid, "/settings/queue", url.Values{"mode": {string(users.PRQueueAuthorResponds)}})
	if status != http.StatusOK {
		t.Fatalf("POST status = %d; body=%s", status, frag)
	}
	if got := queueChecked(frag); got != string(users.PRQueueAuthorResponds) {
		t.Errorf("fragment checks %q; want %q", got, users.PRQueueAuthorResponds)
	}
	for _, want := range []string{`id="queue"`, `data-settings-queue-saved`, `id="settings-rail-queue"`, `hx-swap-oob="true"`, `data-settings-rail-text>When the author responds<`} {
		if !strings.Contains(frag, want) {
			t.Errorf("fragment missing %q", want)
		}
	}
	if u, _ := opts.Users.ByULID(context.Background(), uid); u.PRQueue() != users.PRQueueAuthorResponds {
		t.Fatalf("stored = %q; want %q", u.PRQueue(), users.PRQueueAuthorResponds)
	}
	_, _, html = settingsGet(t, hs, sid, "/settings")
	if got := queueChecked(html); got != string(users.PRQueueAuthorResponds) {
		t.Fatalf("after reload checked = %q; want %q", got, users.PRQueueAuthorResponds)
	}

	status, frag = settingsPost(t, hs, sid, "/settings/queue", url.Values{"mode": {"forever"}})
	if status != http.StatusOK || !strings.Contains(frag, `data-settings-queue-error`) {
		t.Fatalf("unknown mode = %d, want the inline error; body=%s", status, frag)
	}
	if strings.Contains(frag, `data-settings-queue-saved`) {
		t.Error("refused change still says Saved")
	}
	if got := queueChecked(frag); got != string(users.PRQueueAuthorResponds) {
		t.Errorf("after a refused change checked = %q; want the stored %q", got, users.PRQueueAuthorResponds)
	}
	if u, _ := opts.Users.ByULID(context.Background(), uid); u.PRQueue() != users.PRQueueAuthorResponds {
		t.Fatalf("refused change overwrote the stored choice: %q", u.PRQueue())
	}
}

// TestSettings_QueueAnonymous pins that a signed-out htmx POST is sent to
// login and saves nothing.
func TestSettings_QueueAnonymous(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/settings/queue", strings.NewReader("mode=while_requested"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent || !strings.HasPrefix(res.Header.Get("HX-Redirect"), "/login") {
		t.Fatalf("anon POST = %d %q; want 204 HX-Redirect to /login", res.StatusCode, res.Header.Get("HX-Redirect"))
	}
}
