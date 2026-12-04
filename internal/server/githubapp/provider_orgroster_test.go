package githubapp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
)

// rosterServer is a fake GitHub serving one installation (9) on the org
// "acme" and its three member lists, each split into pages of one member
// linked by rel="next". endless makes the role=all list link a next page
// forever.
func rosterServer(t *testing.T, endless bool) *httptest.Server {
	t.Helper()
	lists := map[string][]int64{
		"admin":  {1},
		"all":    {1, 2, 3},
		"public": {1},
	}
	return rosterServerChanging(t, lists, lists, endless)
}

// rosterServerChanging is rosterServer with lists that change mid-read: it
// serves each list from before until the last page of the role=all list
// has been served, and from after from then on.
func rosterServerChanging(t *testing.T, before, after map[string][]int64, endless bool) *httptest.Server {
	t.Helper()
	var allDone atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("POST /app/installations/9/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"token":"itok","expires_at":"2999-01-01T00:00:00Z"}`))
	})
	page := func(w http.ResponseWriter, r *http.Request, list string) {
		if got := r.Header.Get("Authorization"); got != "Bearer itok" {
			t.Errorf("%s: Authorization = %q; want the installation token", r.URL, got)
		}
		if r.URL.Query().Get("per_page") != "100" {
			t.Errorf("%s: want per_page=100", r.URL)
		}
		lists := before
		if allDone.Load() {
			lists = after
		}
		ids := lists[list]
		n, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if n == 0 {
			n = 1
		}
		if list == "all" && n >= len(ids) {
			defer allDone.Store(true)
		}
		if endless && list == "all" {
			w.Header().Set("Link", fmt.Sprintf(`<http://x%s?role=all&per_page=100&page=%d>; rel="next"`, r.URL.Path, n+1))
			_, _ = fmt.Fprintf(w, `[{"login":"u%d","id":%d}]`, n, 1000+n)
			return
		}
		if n < len(ids) {
			q := r.URL.Query()
			q.Set("page", strconv.Itoa(n+1))
			w.Header().Set("Link", fmt.Sprintf(`<http://x%s?%s>; rel="next", <http://x%s?page=1>; rel="first"`, r.URL.Path, q.Encode(), r.URL.Path))
		}
		_, _ = fmt.Fprintf(w, `[{"login":"u%d","id":%d}]`, ids[n-1], ids[n-1])
	}
	mux.HandleFunc("GET /orgs/acme/members", func(w http.ResponseWriter, r *http.Request) {
		page(w, r, r.URL.Query().Get("role"))
	})
	mux.HandleFunc("GET /orgs/acme/public_members", func(w http.ResponseWriter, r *http.Request) {
		page(w, r, "public")
	})
	return httptest.NewServer(mux)
}

// OrgRoster reads every page of the admin, all-members and public lists,
// by GitHub id.
func TestOrgRoster_FollowsLinkPages(t *testing.T) {
	ts := rosterServer(t, false)
	defer ts.Close()
	p := newTestGHProvider(t, ts.URL)

	r, err := p.OrgRoster(context.Background(), 9, "acme")
	if err != nil {
		t.Fatal(err)
	}
	want := OrgRoster{
		Admins:  map[int64]bool{1: true},
		Members: map[int64]bool{1: true, 2: true, 3: true},
		Public:  map[int64]bool{1: true},
	}
	if fmt.Sprint(r) != fmt.Sprint(want) {
		t.Fatalf("roster = %v; want %v", r, want)
	}
}

// A membership change while the roster is read can only keep someone: the
// admin and public lists are each read before and after the role=all list
// and their union is taken, so an id either read saw counts.
func TestOrgRoster_ChangeDuringReadKeeps(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after map[string][]int64
		in            func(OrgRoster) map[int64]bool
	}{
		{
			name:   "a public member hides mid-read, so the concealed proof is not faked",
			before: map[string][]int64{"admin": {1}, "all": {1, 2, 3}, "public": {1, 2}},
			after:  map[string][]int64{"admin": {1}, "all": {1, 2, 3}, "public": {1}},
			in:     func(r OrgRoster) map[int64]bool { return r.Public },
		},
		{
			name:   "a promotion mid-read keeps the admin",
			before: map[string][]int64{"admin": {1}, "all": {1, 2, 3}, "public": {1}},
			after:  map[string][]int64{"admin": {1, 2}, "all": {1, 2, 3}, "public": {1}},
			in:     func(r OrgRoster) map[int64]bool { return r.Admins },
		},
		{
			name:   "an admin one admin walk skips is kept",
			before: map[string][]int64{"admin": {1, 2}, "all": {1, 2, 3}, "public": {1}},
			after:  map[string][]int64{"admin": {1}, "all": {1, 2, 3}, "public": {1}},
			in:     func(r OrgRoster) map[int64]bool { return r.Admins },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := rosterServerChanging(t, tc.before, tc.after, false)
			defer ts.Close()
			p := newTestGHProvider(t, ts.URL)

			r, err := p.OrgRoster(context.Background(), 9, "acme")
			if err != nil {
				t.Fatal(err)
			}
			if !tc.in(r)[2] {
				t.Fatalf("roster = %v; want id 2 in the list that keeps it", r)
			}
		})
	}
}

// A list that still has a next page when the walk stops is not a complete
// roster, so OrgRoster fails rather than answer with part of it.
func TestOrgRoster_TruncatedIsError(t *testing.T) {
	ts := rosterServer(t, true)
	defer ts.Close()
	p := newTestGHProvider(t, ts.URL)

	if r, err := p.OrgRoster(context.Background(), 9, "acme"); err == nil {
		t.Fatalf("roster = %d members, nil error; want an error for a truncated list", len(r.Members))
	}
}

// An installation the app no longer has answers ErrInstallationRequired.
func TestOrgInstallation_NotFound(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/app/installations/9" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		http.NotFound(w, r)
	}))
	defer ts.Close()
	p := newTestGHProvider(t, ts.URL)

	if _, err := p.OrgInstallation(context.Background(), 9); !errors.Is(err, ErrInstallationRequired) {
		t.Fatalf("err = %v; want ErrInstallationRequired", err)
	}
}

// The app's own view of an installation gives the account's id and current
// login, and whether it is suspended.
func TestOrgInstallation_Suspended(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations/9":
			_, _ = w.Write([]byte(`{"id":9,"account":{"login":"acme-inc","id":100,"type":"Organization"},
				"suspended_at":"2026-11-30T00:00:00Z","suspended_by":{"login":"maya"}}`))
		case "/app/installations/10":
			_, _ = w.Write([]byte(`{"id":10,"account":{"login":"acme","id":100,"type":"Organization"},"suspended_at":null}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	p := newTestGHProvider(t, ts.URL)

	got, err := p.OrgInstallation(context.Background(), 9)
	if err != nil {
		t.Fatal(err)
	}
	if want := (OrgInstallation{AccountID: 100, Login: "acme-inc", Suspended: true}); got != want {
		t.Fatalf("installation 9 = %+v; want %+v", got, want)
	}
	got, err = p.OrgInstallation(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if want := (OrgInstallation{AccountID: 100, Login: "acme"}); got != want {
		t.Fatalf("installation 10 = %+v; want %+v", got, want)
	}
}
