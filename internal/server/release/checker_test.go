package release

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/releasetrust"
	"github.com/alethi-dev/gitstack/internal/releasetrust/releasetest"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
)

// roundTripFunc lets a test stand in for an *http.Client transport.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// keys is a throwaway root key, a signing key on its list, and a key that
// is on no list.
type keys struct {
	root, signer, other releasetest.Key
	trust               releasetrust.Trust
}

func newKeys(t *testing.T) keys {
	k := keys{root: releasetest.NewKey(t), signer: releasetest.NewKey(t), other: releasetest.NewKey(t)}
	k.trust = releasetest.Trust(t, k.root, releasetest.List(t, k.root, 1, k.signer))
	return k
}

func compat(v, minServer string) *releasetrust.Compat {
	return &releasetrust.Compat{Version: v, MinServer: minServer, MinClient: minServer}
}

// checker reads repo as a server at serverVersion would.
func (k keys) checker(repo *releasetest.Repo, serverVersion string) *Checker {
	src := repo.Source()
	return New(Options{API: src.API, Download: src.Download, Client: src.Client, Trust: &k.trust, ServerVersion: serverVersion})
}

func TestRefreshOnce(t *testing.T) {
	k := newKeys(t)
	missingSig := releasetest.SignedRelease(t, "0.13.1", k.signer, compat("0.13.1", "0.12.0"), nil)
	delete(missingSig.Assets, releasetrust.ChecksumsAsset("0.13.1")+".minisig")
	repo := releasetest.NewRepo(t,
		// Before compat.json: supports any server.
		releasetest.SignedRelease(t, "0.10.2", k.signer, nil, nil),
		releasetest.SignedRelease(t, "0.11.0", k.signer, compat("0.11.0", "0.10.0"), nil),
		releasetest.SignedRelease(t, "0.12.0", k.signer, compat("0.12.0", "0.11.0"), nil),
		// Listed out of order by the API: sorted by semver.
		releasetest.SignedRelease(t, "0.13.0", k.signer, compat("0.13.0", "0.12.0"), nil),
		// Skipped, not fatal: a forged release, a missing signature, a
		// draft and a prerelease.
		releasetest.SignedRelease(t, "0.14.0", k.other, compat("0.14.0", "0.10.0"), nil),
		missingSig,
		&releasetest.Release{Tag: "v0.15.0", Draft: true},
		&releasetest.Release{Tag: "v0.15.0-rc.1", Prerelease: true},
	)
	for _, c := range []struct{ server, latest string }{
		{"0.13.0", "0.13.0"},
		{"0.12.0+2026.11.01.a1b2c3d", "0.13.0"},
		{"0.11.4", "0.12.0"},             // too new: 0.13.0 needs 0.12.0
		{"0.10.1", "0.11.0"},             // 0.12.0 and 0.13.0 need newer
		{"0.9.0", "0.10.2"},              // only the release from before compat.json
		{"dev", "0.13.0"},                // a dev server takes the newest
		{"2026.10.18-05db118", "0.13.0"}, // an old build ID reads as very new
	} {
		ch := k.checker(repo, c.server)
		if err := ch.refreshOnce(context.Background()); err != nil {
			t.Fatalf("server %s: %v", c.server, err)
		}
		if ch.Latest() != c.latest || ch.Newest() != "0.13.0" {
			t.Errorf("server %s: Latest, Newest = %q, %q; want %q, 0.13.0", c.server, ch.Latest(), ch.Newest(), c.latest)
		}
	}
}

// The committed placeholders trust nothing, so a checker built with them
// learns nothing and nudges no gs.
func TestRefreshOncePlaceholderTrustsNothing(t *testing.T) {
	if releasetrust.Compiled().Err() == nil {
		t.Skip("release/ holds a real root key")
	}
	k := newKeys(t)
	repo := releasetest.NewRepo(t, releasetest.SignedRelease(t, "0.12.0", k.signer, nil, nil))
	src := repo.Source()
	ch := New(Options{API: src.API, Download: src.Download, Client: src.Client, ServerVersion: "0.12.0"})
	if err := ch.refreshOnce(context.Background()); err == nil || ch.Latest() != "" || ch.Newest() != "" {
		t.Fatalf("refreshOnce = %v, Latest %q, Newest %q; want a refusal and nothing learned", err, ch.Latest(), ch.Newest())
	}
}

func TestRefreshOnceKeepsLastGood(t *testing.T) {
	k := newKeys(t)
	repo := releasetest.NewRepo(t, releasetest.SignedRelease(t, "0.12.0", k.signer, nil, nil))
	ch := k.checker(repo, "0.12.0")
	if err := ch.refreshOnce(context.Background()); err != nil || ch.Latest() != "0.12.0" {
		t.Fatalf("refreshOnce = %v, Latest %q", err, ch.Latest())
	}
	// A newer release that does not verify, with nothing else: no change.
	bad := releasetest.NewRepo(t, releasetest.SignedRelease(t, "0.13.0", k.other, nil, nil))
	ch.source = bad.Source()
	if err := ch.refreshOnce(context.Background()); err == nil {
		t.Fatal("refreshOnce with nothing verified = nil error")
	}
	// An API failure: no change.
	ch.source.Client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("offline")
	})}
	if err := ch.refreshOnce(context.Background()); err == nil {
		t.Fatal("refreshOnce offline = nil error")
	}
	if ch.Latest() != "0.12.0" || ch.Newest() != "0.12.0" {
		t.Fatalf("Latest, Newest = %q, %q; want 0.12.0 kept", ch.Latest(), ch.Newest())
	}
}

// A newer key list attached to a release replaces the compiled-in one, and
// an older one is refused once the newer has been seen.
func TestRefreshOnceKeyList(t *testing.T) {
	k := newKeys(t)
	rotated := releasetest.NewKey(t)
	v2 := releasetest.List(t, k.root, 2, rotated)
	repo := releasetest.NewRepo(t,
		releasetest.SignedRelease(t, "0.12.0", k.signer, nil, nil),
		releasetest.SignedRelease(t, "0.12.1", rotated, nil, nil).AttachList(v2),
	)
	ch := k.checker(repo, "0.12.0")
	if err := ch.refreshOnce(context.Background()); err != nil || ch.Latest() != "0.12.1" {
		t.Fatalf("refreshOnce = %v, Latest %q; want 0.12.1 signed by the rotated key", err, ch.Latest())
	}
	// List 2 dropped the old key, and someone hid the release carrying it.
	ch.source = releasetest.NewRepo(t, releasetest.SignedRelease(t, "0.12.2", k.signer, nil, nil)).Source()
	if err := ch.refreshOnce(context.Background()); err == nil {
		t.Fatal("refreshOnce after list 2 was hidden = nil error; want the older list refused")
	}
	if ch.Latest() != "0.12.1" {
		t.Fatalf("Latest = %q; want 0.12.1 kept", ch.Latest())
	}
}

// TestDisabledCheckerMakesNoRequest proves a disabled checker performs zero
// outbound GitHub calls. The injected transport fails the test if it is
// ever invoked, so deleting the disabled guard in StartRefresh (which would
// spawn the refresh goroutine) would be caught. It uses t.Errorf rather
// than t.Fatalf because a regressed guard fires the transport from a
// spawned goroutine, where Fatal is illegal.
func TestDisabledCheckerMakesNoRequest(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Errorf("disabled checker made an outbound request to %s", r.URL)
		return nil, fmt.Errorf("unexpected request")
	})}
	c := New(Options{Disabled: true, Client: client})
	c.StartRefresh(context.Background(), jobs.NewLocal())
	if got := c.Latest(); got != "" {
		t.Errorf("Latest() = %q, want empty", got)
	}
}

// TestStartRefreshFetchesAtStart proves the refresh job runs once at start
// rather than waiting a full interval (a day by default) for its first
// read.
func TestStartRefreshFetchesAtStart(t *testing.T) {
	k := newKeys(t)
	c := k.checker(releasetest.NewRepo(t, releasetest.SignedRelease(t, "0.4.0", k.signer, nil, nil)), "0.4.0")
	c.StartRefresh(t.Context(), jobs.NewLocal())
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if c.Latest() == "0.4.0" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Errorf("Latest() = %q after 2s, want 0.4.0 from the start-up read", c.Latest())
}
