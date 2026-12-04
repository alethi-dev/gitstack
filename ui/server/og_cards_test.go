package server_test

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/ogcard"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// cardFixture serves alice (a user) with alice/site (public) and
// alice/secret (private), the org acme, and mallory, a disabled user.
// aliceSID is a signed-in session for alice.
type cardFixture struct {
	base     string
	aliceSID string
}

func newCardFixture(t *testing.T) cardFixture {
	t.Helper()
	_, hs, opts := testutil.NewTestServer(t)
	alice := mustULID(t)
	for _, u := range []users.User{
		{ULID: alice, Handle: "alice", CreatedAt: "2026-10-01T00:00:00Z"},
		{ULID: mustULID(t), Handle: "mallory", CreatedAt: "2026-10-01T00:00:00Z", Disabled: true},
	} {
		if err := opts.Users.Add(context.Background(), u); err != nil {
			t.Fatalf("Users.Add: %v", err)
		}
	}
	for name, vis := range map[string]registry.Visibility{"site": registry.VisibilityPublic, "secret": registry.VisibilityPrivate} {
		if err := opts.Repos.Create(context.Background(), registry.Repo{
			ID: repotest.ID("alice", name), Namespace: "alice", Name: name, OwnerULID: alice,
			CreatedAt: "2026-10-01T00:00:00Z", Visibility: vis,
		}); err != nil {
			t.Fatalf("Repos.Create: %v", err)
		}
	}
	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{Handle: "acme", GitHubOwner: "acme", CreatedByULID: alice, CreatedAt: "2026-10-01T00:00:00Z"}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}
	sid := sessionID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: alice, CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour)})
	return cardFixture{base: hs.URL, aliceSID: sid}
}

func mustULID(t *testing.T) string {
	t.Helper()
	id, err := ulid.New()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// cardResponse is everything a prober could compare between two answers.
type cardResponse struct {
	status       int
	body         string
	contentType  string
	cacheControl string
	etag         string
}

func getCard(t *testing.T, f cardFixture, method, path, sid string, header http.Header) cardResponse {
	t.Helper()
	req, err := http.NewRequest(method, f.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	client := http.DefaultClient
	if sid != "" {
		client = &http.Client{Transport: &cookieClient{sid: sid}}
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return cardResponse{
		status:       res.StatusCode,
		body:         string(b),
		contentType:  res.Header.Get("Content-Type"),
		cacheControl: res.Header.Get("Cache-Control"),
		etag:         res.Header.Get("ETag"),
	}
}

// TestRepoCardServesPublicRepo: a public repo's card is a 1200x630 PNG,
// cacheable by anyone, with the card version as its ETag.
func TestRepoCardServesPublicRepo(t *testing.T) {
	t.Parallel()
	f := newCardFixture(t)
	res := getCard(t, f, "GET", "/og/repo/alice/site.png?v=anything", "", nil)
	if res.status != http.StatusOK {
		t.Fatalf("status %d (body %q)", res.status, res.body)
	}
	if res.contentType != "image/png" {
		t.Errorf("Content-Type = %q", res.contentType)
	}
	if res.cacheControl != "public, max-age=3600" {
		t.Errorf("Cache-Control = %q", res.cacheControl)
	}
	if want := `"` + ogcard.RepoVersion(ogcard.Repo{NS: "alice", Name: "site"}) + `"`; res.etag != want {
		t.Errorf("ETag = %q; want %q", res.etag, want)
	}
	img, err := png.Decode(bytes.NewReader([]byte(res.body)))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if img.Bounds() != image.Rect(0, 0, 1200, 630) {
		t.Errorf("bounds %v", img.Bounds())
	}

	head := getCard(t, f, "HEAD", "/og/repo/alice/site.png", "", nil)
	if head.status != http.StatusOK || head.contentType != "image/png" || head.body != "" {
		t.Errorf("HEAD = %+v; want 200 image/png with no body", head)
	}
}

// TestRepoCardNotModified: a client holding the current card gets a 304
// with no body.
func TestRepoCardNotModified(t *testing.T) {
	t.Parallel()
	f := newCardFixture(t)
	etag := `"` + ogcard.RepoVersion(ogcard.Repo{NS: "alice", Name: "site"}) + `"`
	res := getCard(t, f, "GET", "/og/repo/alice/site.png", "", http.Header{"If-None-Match": {etag}})
	if res.status != http.StatusNotModified || res.body != "" {
		t.Errorf("status %d body %d bytes; want 304, empty", res.status, len(res.body))
	}
	if res.etag != etag {
		t.Errorf("ETag = %q; want %q", res.etag, etag)
	}
	stale := getCard(t, f, "GET", "/og/repo/alice/site.png", "", http.Header{"If-None-Match": {`"stale"`}})
	if stale.status != http.StatusOK {
		t.Errorf("stale ETag status %d; want 200", stale.status)
	}
}

// TestRepoCardPrivateLooksMissing: the card of a private repo answers
// byte for byte as the card of a repo that does not exist, for anonymous
// callers and for the repo's own owner (a card is cached publicly, so
// whoever asks, private never gets one).
func TestRepoCardPrivateLooksMissing(t *testing.T) {
	t.Parallel()
	f := newCardFixture(t)
	for _, who := range []struct{ name, sid string }{{"anonymous", ""}, {"owner", f.aliceSID}} {
		t.Run(who.name, func(t *testing.T) {
			private := getCard(t, f, "GET", "/og/repo/alice/secret.png", who.sid, nil)
			missing := getCard(t, f, "GET", "/og/repo/alice/ghost.png", who.sid, nil)
			if private != missing {
				t.Errorf("private and missing repo cards differ:\n private: %+v\n missing: %+v", private, missing)
			}
			if private.status != http.StatusNotFound || private.cacheControl != "no-store" || private.etag != "" {
				t.Errorf("private repo card = %+v; want an uncached 404", private)
			}
		})
	}
	malformed := getCard(t, f, "GET", "/og/repo/alice/site", "", nil)
	if malformed.status != http.StatusNotFound {
		t.Errorf("card path without .png: status %d; want 404", malformed.status)
	}
}

// TestNamespaceCard: users and orgs get a card; an unknown or disabled
// account answers the same 404.
func TestNamespaceCard(t *testing.T) {
	t.Parallel()
	f := newCardFixture(t)
	for _, handle := range []string{"alice", "acme"} {
		res := getCard(t, f, "GET", "/og/ns/"+handle+".png", "", nil)
		if res.status != http.StatusOK || res.contentType != "image/png" {
			t.Errorf("%s card: status %d, type %q", handle, res.status, res.contentType)
		}
		if want := `"` + ogcard.NamespaceVersion(handle) + `"`; res.etag != want {
			t.Errorf("%s card ETag = %q; want %q", handle, res.etag, want)
		}
	}
	disabled := getCard(t, f, "GET", "/og/ns/mallory.png", "", nil)
	missing := getCard(t, f, "GET", "/og/ns/nobody.png", "", nil)
	if disabled != missing || missing.status != http.StatusNotFound {
		t.Errorf("disabled and missing account cards:\n disabled: %+v\n missing: %+v", disabled, missing)
	}
}

// TestConsoleCard: the console card is a public, cacheable 1200x630 PNG
// with its version as the ETag.
func TestConsoleCard(t *testing.T) {
	t.Parallel()
	f := newCardFixture(t)
	res := getCard(t, f, "GET", "/og/console.png?v=anything", "", nil)
	if res.status != http.StatusOK || res.contentType != "image/png" || res.cacheControl != "public, max-age=3600" {
		t.Fatalf("console card = status %d, type %q, cache %q", res.status, res.contentType, res.cacheControl)
	}
	if want := `"` + ogcard.ConsoleVersion() + `"`; res.etag != want {
		t.Errorf("ETag = %q; want %q", res.etag, want)
	}
	img, err := png.Decode(bytes.NewReader([]byte(res.body)))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if img.Bounds() != image.Rect(0, 0, 1200, 630) {
		t.Errorf("bounds %v", img.Bounds())
	}
}
