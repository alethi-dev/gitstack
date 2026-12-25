package server_test

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// TestSettingsQueueMute drives a mute end to end: a review waits on alice,
// she mutes its repo in Settings, and it leaves the badge, the popover and
// Needs you at once while its stack stays under All open; unmuting brings
// it back.
func TestSettingsQueueMute(t *testing.T) {
	t.Parallel()
	base, sid, opts := dashboardFixture(t, 1, 0)
	seedRequestedReview(t, opts)
	id := repoID(t, opts, "charlie", "queue")
	const reviews = "/alice?view=reviews"

	badge := func(when, want string) {
		t.Helper()
		if _, b := navGet(t, base+"/-/nav/queue/count", sid); !strings.Contains(b, `data-nav-queue-count="`+want+`"`) {
			t.Errorf("%s: badge = %s; want %s", when, b, want)
		}
	}
	post := func(verb, repo string) string {
		t.Helper()
		status, frag := queuePost(t, base, sid, "/settings/queue/"+verb, repo)
		if status != http.StatusOK || !strings.Contains(frag, `id="queue"`) {
			t.Fatalf("%s = %d\n%s", verb, status, frag)
		}
		return frag
	}

	badge("before", "1") // and caches the queue, which a mute must drop
	if _, html := dashboardGet(t, base+"/settings", sid, nil); !strings.Contains(html, `<option value="`+id+`">charlie/queue</option>`) || strings.Contains(html, `data-queue-muted=`) {
		t.Error("settings should offer charlie/queue and list nothing muted")
	}

	frag := post("mute", id)
	if !strings.Contains(frag, `data-queue-muted="charlie/queue"`) || strings.Contains(frag, `<option value="`+id+`"`) || strings.Contains(frag, `data-queue-mute-error`) {
		t.Errorf("mute response should list the repo and stop offering it:\n%s", frag)
	}
	badge("muted", "0")
	if _, pop := navGet(t, base+"/-/nav/queue", sid); strings.Contains(pop, "login edge case R9") {
		t.Error("popover still lists the muted repo's review")
	}
	if _, html := dashboardGet(t, base+reviews, sid, nil); strings.Contains(html, "data-dashboard-review=") {
		t.Error("Needs you still shows the muted repo's stack")
	}
	if _, html := dashboardGet(t, base+reviews+"&filter=open", sid, nil); !strings.Contains(html, `data-dashboard-review="charlie/queue:feature-login"`) {
		t.Error("All open lost the muted repo's stack")
	}

	if frag := post("unmute", id); strings.Contains(frag, `data-queue-muted=`) {
		t.Errorf("unmute response still lists the repo:\n%s", frag)
	}
	badge("unmuted", "1")
}

// A repo the viewer has no part in is refused without being named, and a
// signed-out POST is sent to login.
func TestSettingsQueueMuteRefuses(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
	bob, _ := settingsViewer(t, opts, users.User{Handle: "bob"})
	testutil.MustRegisterRepo(t, opts, "bob", "secret", bob)

	for _, id := range []string{repoID(t, opts, "bob", "secret"), "no-such-repo", ""} {
		status, frag := queuePost(t, hs.URL, sid, "/settings/queue/mute", id)
		if status != http.StatusOK || !strings.Contains(frag, `data-queue-mute-error`) || strings.Contains(frag, "bob/secret") {
			t.Errorf("mute %q = %d; want the inline error and no repo name\n%s", id, status, frag)
		}
	}
	if ids, err := opts.QueueMutes.List(t.Context(), uid); err != nil || len(ids) != 0 {
		t.Errorf("stored mutes = %v, %v; want none", ids, err)
	}

	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/settings/queue/mute", strings.NewReader("repo=x"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if !strings.HasPrefix(res.Header.Get("HX-Redirect"), "/login") {
		t.Errorf("signed-out POST = %d %q; want a redirect to /login", res.StatusCode, res.Header.Get("HX-Redirect"))
	}
}

// queuePost posts repo to path as an htmx request from session sid.
func queuePost(t *testing.T, base, sid, path, repo string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, base+path, strings.NewReader(url.Values{"repo": {repo}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}
