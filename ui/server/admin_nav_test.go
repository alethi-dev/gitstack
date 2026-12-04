package server_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/adminhealth"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

func pageHTML(t *testing.T, url string, cookie *http.Cookie) string {
	t.Helper()
	var resp *http.Response
	if cookie == nil {
		var err error
		if resp, err = http.Get(url); err != nil {
			t.Fatal(err)
		}
	} else {
		resp = getWithCookie(t, url, cookie)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status = %d; body=%s", url, resp.StatusCode, body)
	}
	return string(body)
}

// adminNavMarkers is every trace the admin entry leaves in a page: the bar
// link and its wrapper, the popover, the account menu's row and the avatar's
// dot and label, and the shortcut script.
var adminNavMarkers = []string{
	"data-admin-nav",
	"data-admin-popover",
	"data-admin-menu-dot",
	`href="/admin"`,
	"/static/admin-nav.js",
	"Open admin",
	"admin: ",
}

// TestSessionNavHasNoAdminTraceForNonAdmins pins that a signed-in member and
// an anonymous visitor get no Admin link, dot, popover, or shortcut script,
// on a console page carrying the top bar and its menus.
func TestSessionNavHasNoAdminTraceForNonAdmins(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, memberCookie := seedFeedbackUser(t, opts)

	for name, cookie := range map[string]*http.Cookie{"member": memberCookie, "anonymous": nil} {
		html := pageHTML(t, hs.URL+"/_feedback/board", cookie)
		if !strings.Contains(html, "data-console-menu") {
			t.Fatalf("%s: page has no console menu, so the check proves nothing; body=%s", name, html)
		}
		for _, marker := range adminNavMarkers {
			if strings.Contains(html, marker) {
				t.Errorf("%s: page carries admin marker %q", name, marker)
			}
		}
		if cookie != nil && !strings.Contains(html, `aria-label="Account menu for feedback-user"`) {
			t.Errorf("%s: account menu label changed for a non-admin", name)
		}
	}
}

// TestSessionNavAdminEntry pins the admin view of the same page: the bar
// entry leads the viewer controls and the account menu carries an Admin row,
// both with the accessible status label; the popover and the shortcut script
// are present, and an all-OK state leaves the avatar undotted.
func TestSessionNavAdminEntry(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	html := pageHTML(t, hs.URL+"/_feedback/board", adminCookie)
	for _, want := range []string{
		`data-admin-nav-dot="ok"`,
		`aria-label="Admin, all systems normal"`,
		"data-admin-popover",
		"Open admin",
		"All systems normal, 1/1 ok",
		"/static/admin-nav.js",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("admin page missing %q; body=%s", want, html)
		}
	}
	if n := strings.Count(html, "data-admin-nav-link"); n != 2 {
		t.Errorf("admin nav links = %d; want 2 (bar entry and account menu row)", n)
	}
	if strings.Contains(html, "data-admin-menu-dot") {
		t.Error("avatar dotted while every check is OK")
	}
	// The Admin entry leads the viewer controls in the bar, just before the
	// queue.
	if strings.Index(html, "data-admin-nav") > strings.Index(html, `data-nav-menu="queue"`) {
		t.Error("admin entry does not come before the queue")
	}
	if strings.Contains(html, `aria-current="page" data-admin-nav-link`) {
		t.Error("admin link marked current off the admin pages")
	}
}

// TestSessionNavAdminEntryNeedsALook pins the warn state: the dot and the
// avatar carry it, the label and popover name the problem, and on an
// /admin page the link is current.
func TestSessionNavAdminEntryNeedsALook(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.AdminStatus = func(ctx context.Context) (*adminhealth.Status, error) {
			st := healthyAdminStatus()
			st.GitQueued = 2
			return st, nil
		}
	})
	_, adminCookie := seedFeedbackAdmin(t, opts)

	html := pageHTML(t, hs.URL+"/admin/users", adminCookie)
	for _, want := range []string{
		`data-admin-nav-dot="warn"`,
		`aria-label="Admin, 1 thing needs a look"`,
		`data-admin-menu-dot="warn"`,
		`aria-label="Account menu for feedback-admin, admin: 1 thing needs a look"`,
		"2 git processes are waiting for a free slot.",
		"50%",
		`aria-current="page"`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("admin page missing %q; body=%s", want, html)
		}
	}
}

func TestAdminNavScriptServed(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	resp, err := http.Get(hs.URL + "/static/admin-nav.js")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `window.location.assign("/admin")`) {
		t.Fatalf("admin-nav.js status = %d; body=%s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/javascript") {
		t.Errorf("content type = %q", ct)
	}
}
