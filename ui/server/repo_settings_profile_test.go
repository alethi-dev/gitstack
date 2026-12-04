package server_test

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

func testIconPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 0x80
	}
	img.Set(0, 0, color.NRGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// uploadIcon posts body as the icon form's file, as handle, and returns
// the HX-Redirect target.
func (f *repoSettingsFixture) uploadIcon(t *testing.T, handle string, body []byte) (int, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("icon", "icon.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(body)
	_ = mw.Close()
	req, _ := http.NewRequest(http.MethodPost, f.base+"/rowan/widgets/settings/icon", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: f.sids[handle]})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST icon: %v", err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("HX-Redirect")
}

func (f *repoSettingsFixture) repo(t *testing.T) *registry.Repo {
	t.Helper()
	rec, ok := f.opts.Repos.Get(context.Background(), "rowan", "widgets")
	if !ok {
		t.Fatal("rowan/widgets vanished")
	}
	return rec
}

func TestRepoProfile_TaglineSavesAndShows(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)

	target := f.post(t, "rowan", "/rowan/widgets/settings/tagline", url.Values{"tagline": {"  Stacked <reviews>\nfor agents  "}})
	if !strings.Contains(target, "saved=tagline") || !strings.HasSuffix(target, "#profile") {
		t.Fatalf("redirect = %q", target)
	}
	if got := f.repo(t).Tagline; got != "Stacked <reviews> for agents" {
		t.Fatalf("stored tagline = %q", got)
	}
	resp := f.get(t, "rowan", "/rowan/widgets")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	page := string(body)
	// Escaped like any text, on the page and in its description.
	if !strings.Contains(page, `data-repo-tagline>Stacked &lt;reviews&gt; for agents</p>`) {
		t.Error("repo home does not show the tagline")
	}
	if !strings.Contains(page, `<meta name="description" content="Stacked &lt;reviews&gt; for agents">`) {
		t.Error("repo home's description is not the tagline")
	}

	target = f.post(t, "rowan", "/rowan/widgets/settings/tagline", url.Values{"tagline": {strings.Repeat("x", registry.MaxTaglineLen+1)}})
	if !strings.Contains(target, "err=tagline_too_long") {
		t.Fatalf("too long redirect = %q", target)
	}
	if got := f.repo(t).Tagline; got != "Stacked <reviews> for agents" {
		t.Fatalf("a refused tagline changed the stored one to %q", got)
	}
}

func TestRepoProfile_OnlyAccessManagersChangeIt(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)
	for _, handle := range []string{"remy", "drew"} {
		req, _ := http.NewRequest(http.MethodPost, f.base+"/rowan/widgets/settings/tagline", strings.NewReader("tagline=hijacked"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: f.sids[handle]})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s POST tagline = %d; want 404", handle, resp.StatusCode)
		}
		if status, _ := f.uploadIcon(t, handle, testIconPNG(t, 8, 8)); status != http.StatusNotFound {
			t.Errorf("%s POST icon = %d; want 404", handle, status)
		}
	}
	if rec := f.repo(t); rec.Tagline != "" || rec.IconVersion != "" {
		t.Fatalf("a refused change stuck: %+v", rec)
	}
}

func TestRepoProfile_IconUploadServeRemove(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)

	status, target := f.uploadIcon(t, "casey", testIconPNG(t, 300, 200))
	if status != http.StatusNoContent || !strings.Contains(target, "saved=icon") {
		t.Fatalf("upload = %d %q", status, target)
	}
	rec := f.repo(t)
	if rec.IconVersion == "" {
		t.Fatal("no icon version recorded")
	}
	iconURL := views.RepoIconURL("rowan", "widgets", rec.IconVersion)

	// A reader gets the re-encoded square PNG with the safe headers.
	resp := f.get(t, "remy", iconURL)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reader GET icon = %d", resp.StatusCode)
	}
	for k, want := range map[string]string{
		"Content-Type":            "image/png",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "default-src 'none'; sandbox",
		"Cache-Control":           "private, max-age=2592000, immutable",
		"ETag":                    `"` + rec.IconVersion + `"`,
	} {
		if got := resp.Header.Get(k); got != want {
			t.Errorf("%s = %q; want %q", k, got, want)
		}
	}
	img, err := png.Decode(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("served icon is not a PNG: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 200 || b.Dy() != 200 {
		t.Errorf("served icon is %v; want 200x200", b)
	}

	// A stale ?v= still gets the icon, but no long-lived copy.
	resp = f.get(t, "remy", "/rowan/widgets/icon?v=old")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "private, no-cache" {
		t.Errorf("stale version = %d %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}

	// The private repo's icon is a 404 to anyone who can't read the repo.
	for _, handle := range []string{"", "drew"} {
		resp := f.get(t, handle, iconURL)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%q GET private icon = %d; want 404", handle, resp.StatusCode)
		}
	}

	// The settings page and the top bar show it.
	resp = f.get(t, "rowan", "/rowan/widgets/settings")
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Count(string(page), `src="`+strings.ReplaceAll(iconURL, "&", "&amp;")+`"`) < 3 {
		t.Errorf("settings page shows the icon fewer than 3 times (bar, rail, section)")
	}

	target = f.post(t, "rowan", "/rowan/widgets/settings/icon/remove", url.Values{})
	if !strings.Contains(target, "saved=icon_removed") {
		t.Fatalf("remove redirect = %q", target)
	}
	if f.repo(t).IconVersion != "" {
		t.Fatal("icon version survived removal")
	}
	resp = f.get(t, "rowan", iconURL)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("removed icon = %d; want 404", resp.StatusCode)
	}
}

func TestRepoProfile_IconRefusals(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"><rect width="9" height="9"/></svg>`)
	for name, tc := range map[string]struct {
		body []byte
		code string
	}{
		"svg":       {svg, "icon_unsupported"},
		"html":      {[]byte("<!doctype html><script>alert(1)</script>"), "icon_unsupported"},
		"empty":     {nil, "icon_missing"},
		"too large": {append(testIconPNG(t, 8, 8), make([]byte, 1<<20)...), "icon_too_large"},
	} {
		status, target := f.uploadIcon(t, "rowan", tc.body)
		if status != http.StatusNoContent || !strings.Contains(target, "err="+tc.code) {
			t.Errorf("%s: upload = %d %q; want err=%s", name, status, target, tc.code)
		}
	}
	if f.repo(t).IconVersion != "" {
		t.Fatal("a refused upload stored an icon")
	}
	resp := f.get(t, "rowan", "/rowan/widgets/settings?section=profile&err=icon_unsupported")
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(page), "data-profile-icon-error") || !strings.Contains(string(page), "PNG, JPEG, GIF or WebP") {
		t.Error("the settings page does not say why the icon was refused")
	}
}

// A public repo's share card and description carry its tagline; its pages
// other than the home take the tagline as their description.
func TestRepoProfile_PublicShareCard(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)
	ctx := context.Background()
	if err := f.opts.Repos.SetVisibility(ctx, "rowan", "widgets", registry.VisibilityPublic); err != nil {
		t.Fatal(err)
	}
	f.post(t, "rowan", "/rowan/widgets/settings/tagline", url.Values{"tagline": {"Widgets for everyone"}})
	resp := f.get(t, "", "/rowan/widgets/stacks")
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(page), `<meta property="og:description" content="Widgets for everyone">`) {
		t.Error("stacks page's og:description is not the tagline")
	}
	before := f.repo(t)
	if _, target := f.uploadIcon(t, "rowan", testIconPNG(t, 64, 64)); !strings.Contains(target, "saved=icon") {
		t.Fatalf("upload redirect = %q", target)
	}
	after := f.repo(t)
	if before.IconVersion == after.IconVersion {
		t.Fatal("the icon did not change the record")
	}
	// The card URL moves with the icon, so link previews refetch it.
	resp = f.get(t, "", "/rowan/widgets")
	page, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	i := strings.Index(string(page), `<meta property="og:image" content="`)
	if i < 0 {
		t.Fatal("no og:image")
	}
	cardURL := string(page[i+len(`<meta property="og:image" content="`):])
	cardURL = cardURL[:strings.Index(cardURL, `"`)]
	u, err := url.Parse(strings.ReplaceAll(cardURL, "&amp;", "&"))
	if err != nil {
		t.Fatal(err)
	}
	resp = f.get(t, "", u.RequestURI())
	card, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("card = %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if _, err := png.Decode(bytes.NewReader(card)); err != nil {
		t.Fatalf("card is not a PNG: %v", err)
	}
}
