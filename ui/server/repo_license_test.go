package server_test

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// licenseFixture is a server with alice signed in; repo seeds a repo of
// hers whose main holds files.
type licenseFixture struct {
	t    *testing.T
	base string
	sid  string
	add  func(name string, files map[string]string, tagline string)
}

func newLicenseFixture(t *testing.T) *licenseFixture {
	t.Helper()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: "alice", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: uid, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour)})
	f := &licenseFixture{t: t, base: hs.URL, sid: sid}
	f.add = func(name string, files map[string]string, tagline string) {
		t.Helper()
		bare := testutil.MustRegisterRepo(t, opts, "alice", name, uid)
		work := filepath.Join(t.TempDir(), "work")
		if err := os.MkdirAll(work, 0o755); err != nil {
			t.Fatal(err)
		}
		runGit(t, work, "init", "--initial-branch=main")
		runGit(t, work, "config", "user.name", "Alice")
		runGit(t, work, "config", "user.email", "alice@example.com")
		for p, body := range files {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(work, p)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(work, p), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		runGit(t, work, "add", ".")
		runGit(t, work, "commit", "-m", "seed")
		runGit(t, work, "push", bare, "main")
		if tagline != "" {
			if err := opts.Repos.SetTagline(context.Background(), "alice", name, tagline); err != nil {
				t.Fatal(err)
			}
		}
	}
	return f
}

func (f *licenseFixture) get(path string) htmltest.Node {
	f.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, f.base+path, nil)
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: f.sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		f.t.Fatalf("GET %s = %d\n%s", path, resp.StatusCode, body)
	}
	return htmltest.Parse(f.t, string(body))
}

func readRepoFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const customLicense = "Ledger Tools License\n\nYou may read this code and run it on your own ledgers.\nYou may not sell it, and you must ask <Robin> before you share a changed copy.\n"

// One recognized license: the meta line links it after the tagline, the
// panel's switch offers README.md and the license, and selecting it shows
// the summary and the reflowed text.
func TestRepoHomeShowsOneLicense(t *testing.T) {
	t.Parallel()
	f := newLicenseFixture(t)
	f.add("pay", map[string]string{"README.md": "# pay\n\nREADME body.\n", "LICENSE": readRepoFile(t, "LICENSE-APACHE")}, "The payments API.")

	doc := f.get("/alice/pay")
	meta := doc.One(`[data-repo-tagline]`)
	meta.AssertText(`[data-repo-tagline-text]`, "The payments API.")
	link := meta.One(`a[data-repo-license="LICENSE"]`)
	if got := link.Attr("href"); got != "/alice/pay?doc=LICENSE#repo-readme" {
		t.Errorf("license link href = %q", got)
	}
	if got := strings.TrimSpace(link.Text()); got != "Apache-2.0" {
		t.Errorf("license link text = %q", got)
	}
	link.Assert(`svg`)

	docs := doc.One(`nav[data-repo-docs]`)
	readme := docs.One(`a[data-repo-doc="readme"]`)
	if readme.Attr("aria-current") != "page" || strings.TrimSpace(readme.Text()) != "README.md" {
		t.Errorf("README entry = %s", readme.HTML())
	}
	lic := docs.One(`a[data-repo-doc="LICENSE"]`)
	if _, ok := lic.LookupAttr("aria-current"); ok || strings.TrimSpace(lic.Text()) != "Apache-2.0" {
		t.Errorf("license entry = %s", lic.HTML())
	}
	panel := doc.One(`[data-testid="repo-readme"]`)
	panel.AssertNone(`[data-license-doc]`, `a[data-readme-file]`)
	if !strings.Contains(panel.Text(), "README body.") {
		t.Errorf("README not shown:\n%s", panel.HTML())
	}

	doc = f.get("/alice/pay?doc=LICENSE")
	docs = doc.One(`nav[data-repo-docs]`)
	if docs.One(`a[data-repo-doc="LICENSE"]`).Attr("aria-current") != "page" {
		t.Error("license entry not current with ?doc=LICENSE")
	}
	if _, ok := docs.One(`a[data-repo-doc="readme"]`).LookupAttr("aria-current"); ok {
		t.Error("README entry still current with ?doc=LICENSE")
	}
	if got := docs.One(`a[data-repo-doc="readme"]`).Attr("href"); got != "/alice/pay#repo-readme" {
		t.Errorf("README entry href = %q", got)
	}
	panel = doc.One(`[data-testid="repo-readme"]`)
	panel.AssertText(`[data-readme-size]`, "11.1 KB")
	sum := panel.One(`[data-license-summary]`)
	sum.AssertText(`h2`, "Apache License 2.0")
	sum.AssertText(`[data-license-spdx]`, "Apache-2.0")
	if strings.Contains(sum.Text(), "LICENSE") {
		t.Error("summary names the file with only one license")
	}
	permits := sum.One(`[data-license-rules="permits"]`).Text()
	for _, want := range []string{"Commercial use", "Patent use", "Private use"} {
		if !strings.Contains(permits, want) {
			t.Errorf("permits %q missing %q", permits, want)
		}
	}
	if got := sum.Count(`[data-license-rules="excludes"] li svg`); got != 3 {
		t.Errorf("%d excludes marks, want 3", got)
	}
	text := panel.One(`[data-license-text]`)
	text.AssertText(`p.text-center.font-semibold`, "Apache License")
	if !strings.Contains(text.Text(), "TERMS AND CONDITIONS FOR USE, REPRODUCTION, AND DISTRIBUTION") {
		t.Error("license text missing its caption")
	}
	if strings.Contains(panel.Text(), "README body.") {
		t.Error("README still shown with the license selected")
	}
}

// Two licenses and a branch: one mark, two links, each its own entry, the
// summary names the file, and the branch rides along in every doc link.
func TestRepoHomeShowsTwoLicenses(t *testing.T) {
	t.Parallel()
	f := newLicenseFixture(t)
	f.add("gs", map[string]string{
		"README.md":      "# gs\n",
		"LICENSE-APACHE": readRepoFile(t, "LICENSE-APACHE"),
		"LICENSE":        readRepoFile(t, "LICENSE"),
		"LICENSING.md":   "not a license file\n",
	}, "")

	doc := f.get("/alice/gs?branch=main")
	meta := doc.One(`[data-repo-tagline]`)
	meta.AssertNone(`[data-repo-tagline-text]`)
	if got := meta.Count(`svg`); got != 1 {
		t.Errorf("%d marks in the meta line, want 1", got)
	}
	links := meta.All(`a[data-repo-license]`)
	if len(links) != 2 || links[0].Text() != "AGPL-3.0" || links[1].Text() != "Apache-2.0" {
		t.Fatalf("meta links = %d", len(links))
	}
	if got := links[1].Attr("href"); got != "/alice/gs?branch=main&doc=LICENSE-APACHE#repo-readme" {
		t.Errorf("second link href = %q", got)
	}
	entries := doc.All(`nav[data-repo-docs] a`)
	if len(entries) != 3 {
		t.Fatalf("%d switch entries, want 3", len(entries))
	}
	doc.AssertNone(`[data-repo-doc="LICENSING.md"]`)

	doc = f.get("/alice/gs?branch=main&doc=LICENSE")
	sum := doc.One(`[data-license-summary]`)
	sum.AssertText(`[data-license-spdx]`, "AGPL-3.0")
	if !strings.Contains(sum.Text(), "Network use is distribution") {
		t.Error("AGPL summary missing Network use is distribution")
	}
	if !strings.Contains(sum.Text(), "LICENSE") {
		t.Error("summary does not name the file with two licenses")
	}
}

// An unrecognized license reads as its file name, shows its text with no
// summary, and escapes it. An unknown ?doc falls back to the README.
func TestRepoHomeShowsUnrecognizedLicense(t *testing.T) {
	t.Parallel()
	f := newLicenseFixture(t)
	f.add("ledger", map[string]string{"README.md": "# ledger\n\nREADME body.\n", "LICENSE": customLicense}, "")

	doc := f.get("/alice/ledger")
	doc.One(`[data-repo-tagline]`).AssertText(`a[data-repo-license="LICENSE"]`, "LICENSE")
	doc.AssertText(`a[data-repo-doc="LICENSE"]`, "LICENSE")

	for _, q := range []string{"?doc=README.md", "?doc=nope", "?doc=../LICENSE", "?doc=license"} {
		d := f.get("/alice/ledger" + q)
		if d.One(`a[data-repo-doc="readme"]`).Attr("aria-current") != "page" {
			t.Errorf("%s: README not selected", q)
		}
		d.AssertNone(`[data-license-doc]`)
	}

	req, _ := http.NewRequest(http.MethodGet, f.base+"/alice/ledger?doc=LICENSE", nil)
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: f.sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(raw), "ask &lt;Robin&gt; before") {
		t.Errorf("license text not escaped:\n%s", raw)
	}
	doc = htmltest.Parse(t, string(raw))
	doc.AssertNone(`[data-license-summary]`)
	if ps := doc.All(`[data-license-text] p`); len(ps) != 2 || ps[0].Text() != "Ledger Tools License" {
		t.Errorf("license text paragraphs = %d", len(ps))
	}
}

// No license file: the meta line and the panel header are as they were.
func TestRepoHomeWithoutLicenseIsUnchanged(t *testing.T) {
	t.Parallel()
	f := newLicenseFixture(t)
	f.add("plain", map[string]string{"README.md": "# plain\n"}, "Just a tagline.")
	doc := f.get("/alice/plain?doc=LICENSE")
	doc.AssertText(`p[data-repo-tagline]`, "Just a tagline.")
	doc.AssertNone(`[data-repo-license]`, `nav[data-repo-docs]`, `[data-license-doc]`)
	doc.Assert(`a[data-readme-file]`)
}

// A license file at the root previews as its license in the code browser,
// with a Preview / Source switch; other files are as they were.
func TestBlobPagePreviewsRootLicense(t *testing.T) {
	t.Parallel()
	f := newLicenseFixture(t)
	f.add("pay", map[string]string{
		"README.md":      "# pay\n",
		"LICENSE":        readRepoFile(t, "LICENSE-APACHE"),
		"notes.txt":      "notes\n",
		"LICENSE-CUSTOM": customLicense,
		"LICENSING.md":   "how we license\n",
		"docs/LICENSE":   readRepoFile(t, "LICENSE-APACHE"),
	}, "")

	doc := f.get("/alice/pay/blob/main/LICENSE")
	sw := doc.One(`nav[aria-label="license view"]`)
	sw.AssertText(`a[data-blob-view="preview"][href="/alice/pay/blob/main/LICENSE"][aria-current="page"]`, "Preview")
	sw.AssertText(`a[data-blob-view="source"][href="/alice/pay/blob/main/LICENSE?view=source"]:not([aria-current])`, "Source")
	lic := doc.One(`[data-blob-license]`)
	lic.AssertText(`[data-license-summary] h2`, "Apache License 2.0")
	lic.Assert(`[data-license-text]`)
	doc.AssertNone(`[data-blob-source]`, `[data-cb-rail]`, `nav[aria-label="markdown view"]`)

	doc = f.get("/alice/pay/blob/main/LICENSE?view=source")
	doc.Assert(`[data-blob-source]`, `a[data-blob-view="source"][aria-current="page"]`)
	doc.AssertNone(`[data-blob-license]`)
	if !strings.Contains(doc.Text(), "text · 202 lines · 11.1 KB") {
		t.Errorf("facts missing \"text · 202 lines · 11.1 KB\"")
	}

	// Unrecognized: the text with no summary.
	doc = f.get("/alice/pay/blob/main/LICENSE-CUSTOM")
	doc.Assert(`nav[aria-label="license view"]`, `[data-blob-license] [data-license-text]`)
	doc.AssertNone(`[data-license-summary]`)

	for _, p := range []string{"notes.txt", "LICENSING.md", "docs/LICENSE"} {
		doc = f.get("/alice/pay/blob/main/" + p)
		doc.AssertNone(`nav[aria-label="license view"]`, `[data-blob-license]`)
	}
	doc = f.get("/alice/pay/blob/main/README.md")
	doc.Assert(`nav[aria-label="markdown view"]`)
}
