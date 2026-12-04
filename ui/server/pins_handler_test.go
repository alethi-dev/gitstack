package server_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// repoID is the registered id of ns/name.
func repoID(t *testing.T, opts uiserver.Options, ns, name string) string {
	t.Helper()
	rec, ok := opts.Repos.Get(context.Background(), ns, name)
	if !ok {
		t.Fatalf("no repo %s/%s", ns, name)
	}
	return rec.ID
}

// postPins posts ids to ns's pins as session sid ("" for none), as htmx
// does, and returns the status and body.
func postPins(t *testing.T, base, ns, sid string, ids ...string) (int, string) {
	t.Helper()
	form := url.Values{}
	for _, id := range ids {
		form.Add("repo", id)
	}
	req, _ := http.NewRequest(http.MethodPost, base+"/"+ns+"/-/pins", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	if sid != "" {
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST pins: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// pinnedNames lists the tiles in html in page order.
func pinnedNames(html string) []string {
	var out []string
	for _, part := range strings.Split(html, `data-pinned-repo="`)[1:] {
		out = append(out, part[:strings.Index(part, `"`)])
	}
	return out
}

func TestDashboardPinsEmptyStateThenSave(t *testing.T) {
	t.Parallel()
	base, sid, opts := dashboardFixture(t, 3, 1)
	_, html := dashboardGet(t, base+"/alice", sid, nil)
	for _, want := range []string{
		`id="dashboard-pins"`,
		`data-pinned-empty`,
		`Choose repositories`,
		`data-pin-picker`,
		`action="/alice/-/pins"`,
		`hx-target="#dashboard-pins"`,
		`data-pin-max="6"`,
		`>0 of 6</span>`,
		`/static/pinned.js`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("dashboard missing %q", want)
		}
	}
	if strings.Contains(html, `data-pinned-repo=`) {
		t.Errorf("dashboard with no pins rendered a tile")
	}

	// Save pins an org repo and two personal ones; the response is the
	// section, tiles in pin order, a repo outside alice's namespace named
	// in full, the popover listing pins first.
	ids := []string{repoID(t, opts, "alice", "repo02"), repoID(t, opts, "acme", "org00"), repoID(t, opts, "alice", "repo00")}
	status, frag := postPins(t, base, "alice", sid, ids[0], ids[1], ids[0], ids[2])
	if status != http.StatusOK {
		t.Fatalf("POST pins = %d\n%s", status, frag)
	}
	if !strings.HasPrefix(strings.TrimSpace(frag), `<section id="dashboard-pins"`) {
		t.Errorf("save response is not the section:\n%.200s", frag)
	}
	want := []string{"repo02", "acme/org00", "repo00"}
	if got := pinnedNames(frag); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("saved tiles = %v; want %v (the duplicate counted once)", got, want)
	}
	for _, want := range []string{`Customize`, `>3 of 6</span>`, `Nothing landed yet`, `0 open reviews`, `data-pinned-private`} {
		if !strings.Contains(frag, want) {
			t.Errorf("saved section missing %q", want)
		}
	}
	if strings.Contains(frag, "<script") {
		t.Errorf("swapped section carries a script")
	}
	_, html = dashboardGet(t, base+"/alice", sid, nil)
	if got := pinnedNames(html); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("dashboard tiles = %v; want %v", got, want)
	}

	// Clearing every pin brings the empty state back.
	if status, frag := postPins(t, base, "alice", sid); status != http.StatusOK || !strings.Contains(frag, `data-pinned-empty`) {
		t.Errorf("clear pins = %d, empty state %v", status, strings.Contains(frag, `data-pinned-empty`))
	}
}

func TestDashboardPinsRefusesBadWrites(t *testing.T) {
	t.Parallel()
	base, sid, opts := dashboardFixture(t, 8, 1)
	var seven []string
	for _, name := range []string{"repo00", "repo01", "repo02", "repo03", "repo04", "repo05", "repo06"} {
		seven = append(seven, repoID(t, opts, "alice", name))
	}

	// bob, another user, owns a repo alice cannot read.
	bob, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: bob, Handle: "bob", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	testutil.MustRegisterRepo(t, opts, "bob", "secret", bob)
	bobSID := randID(t)
	opts.Sessions.Put(context.Background(), bobSID, sessions.Session{UserULID: bob, CSRFToken: "csrf-bob", ExpiresAt: time.Now().Add(time.Hour)})

	for _, tt := range []struct {
		name string
		ns   string
		sid  string
		ids  []string
		want int
	}{
		{"signed out", "alice", "", seven[:1], http.StatusUnauthorized},
		{"another user's namespace", "alice", bobSID, seven[:1], http.StatusForbidden},
		{"an org namespace", "acme", sid, seven[:1], http.StatusForbidden},
		{"more than six", "alice", sid, seven, http.StatusBadRequest},
		{"a repo the owner cannot read", "alice", sid, []string{seven[0], repoID(t, opts, "bob", "secret")}, http.StatusBadRequest},
		{"an unknown id", "alice", sid, []string{"01NOSUCHREPO000000000000000"}, http.StatusBadRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if status, body := postPins(t, base, tt.ns, tt.sid, tt.ids...); status != tt.want {
				t.Errorf("POST = %d; want %d\n%s", status, tt.want, body)
			}
		})
	}
	// Six is fine, and nothing above changed alice's pins.
	if status, frag := postPins(t, base, "alice", sid, seven[:6]...); status != http.StatusOK || len(pinnedNames(frag)) != 6 {
		t.Fatalf("POST six = %d, %d tiles", status, len(pinnedNames(frag)))
	}
	// At the cap, the unpinned rows render disabled.
	_, html := dashboardGet(t, base+"/alice", sid, nil)
	if !strings.Contains(html, `value="`+seven[6]+`" disabled`) {
		t.Errorf("an unpinned row is not disabled at the cap")
	}
}

func TestNamespaceHomePinsShowOnlyWhatTheVisitorCanRead(t *testing.T) {
	t.Parallel()
	base, sid, opts := dashboardFixture(t, 3, 1)
	if err := opts.Repos.SetVisibility(context.Background(), "alice", "repo00", registry.VisibilityPublic); err != nil {
		t.Fatal(err)
	}
	public, private, org := repoID(t, opts, "alice", "repo00"), repoID(t, opts, "alice", "repo01"), repoID(t, opts, "acme", "org00")

	// No pins at all: no section for visitors.
	_, html := dashboardGet(t, base+"/alice", "", nil)
	if strings.Contains(html, `data-pinned-section`) {
		t.Fatalf("visitor page shows a pinned section with nothing pinned")
	}

	if status, body := postPins(t, base, "alice", sid, private, public, org); status != http.StatusOK {
		t.Fatalf("POST pins = %d\n%s", status, body)
	}
	// The owner sees every pin on their dashboard.
	_, html = dashboardGet(t, base+"/alice", sid, nil)
	if got, want := strings.Join(pinnedNames(html), ","), "repo01,repo00,acme/org00"; got != want {
		t.Errorf("owner tiles = %s; want %s", got, want)
	}
	// A signed-out visitor sees only the public one, read-only.
	_, html = dashboardGet(t, base+"/alice", "", nil)
	if got := strings.Join(pinnedNames(html), ","); got != "repo00" {
		t.Errorf("visitor tiles = %s; want repo00", got)
	}
	for _, unwanted := range []string{`data-pin-picker`, `Customize`, `pinned.js`} {
		if strings.Contains(html, unwanted) {
			t.Errorf("visitor page carries %q", unwanted)
		}
	}
	if !strings.Contains(html, `data-pinned-section="visitor"`) || !strings.Contains(html, `Nothing landed yet`) {
		t.Errorf("visitor section missing")
	}

	// Only private pins left: visitors get no section at all.
	if status, _ := postPins(t, base, "alice", sid, private, org); status != http.StatusOK {
		t.Fatalf("POST private pins = %d", status)
	}
	_, html = dashboardGet(t, base+"/alice", "", nil)
	if strings.Contains(html, `data-pinned-section`) {
		t.Errorf("visitor page shows a pinned section with no visible pins")
	}
}
