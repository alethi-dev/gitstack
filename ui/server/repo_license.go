package server

import (
	"context"
	"errors"
	"net/url"
	"strings"

	lru "github.com/hashicorp/golang-lru/v2"

	"github.com/alethi-dev/gitstack/internal/codesearch"
	"github.com/alethi-dev/gitstack/internal/gitcaches"
	"github.com/alethi-dev/gitstack/internal/licenseinfo"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The license files at a repo's root: which ones there are and which
// license each is (licenseinfo), for the repo home's meta line and README
// panel and for the code browser's license preview.

// licenseIDs caches licenseinfo.Identify by blob id: a blob's text never
// changes, and the repo home, a hot page, asks about the same few blobs on
// every view. A blob too large or binary to read is cached as
// unrecognized too.
var licenseIDs = newLicenseIDCache()

func newLicenseIDCache() *lru.Cache[string, licenseinfo.Match] {
	c, err := lru.New[string, licenseinfo.Match](2048)
	if err != nil {
		panic("license id cache: " + err.Error())
	}
	gitcaches.Register(c.Purge)
	return c
}

// identifyLicense is licenseinfo.Identify through the licenseIDs cache.
func identifyLicense(blobSHA string, body []byte) licenseinfo.Match {
	if blobSHA != "" {
		if m, ok := licenseIDs.Get(blobSHA); ok {
			return m
		}
	}
	var m licenseinfo.Match
	if len(body) <= licenseinfo.MaxBytes && !codesearch.IsBinary(body) {
		m = licenseinfo.Identify(body)
	}
	if blobSHA != "" {
		licenseIDs.Add(blobSHA, m)
	}
	return m
}

// rootLicense is one license file found at the root.
type rootLicense struct {
	path string
	id   string
}

// findLicenses lists the license files among the root listing's files, in
// display order (licenseinfo.Sort), at most licenseinfo.MaxFiles of them,
// and identifies each: from the cache when its blob is known, else by
// reading it up to licenseinfo.MaxBytes.
func findLicenses(ctx context.Context, ct *codeTree, root []TreeEntry) []rootLicense {
	shas := map[string]string{}
	var names []string
	for _, e := range root {
		if e.Kind != TreeEntryKindBlob || e.Mode == "160000" || !licenseinfo.IsCandidate(e.Name) {
			continue
		}
		names = append(names, e.Name)
		shas[e.Name] = e.SHA
	}
	licenseinfo.Sort(names)
	if len(names) > licenseinfo.MaxFiles {
		names = names[:licenseinfo.MaxFiles]
	}
	out := make([]rootLicense, 0, len(names))
	for _, n := range names {
		out = append(out, rootLicense{path: n, id: rootLicenseID(ctx, ct, n, shas[n])})
	}
	return out
}

// rootLicenseID identifies the license file at path, whose blob is sha.
func rootLicenseID(ctx context.Context, ct *codeTree, path, sha string) string {
	if sha != "" {
		if m, ok := licenseIDs.Get(sha); ok {
			return m.ID
		}
	}
	body, blobSHA, _, err := ct.readBlobMax(ctx, path, licenseinfo.MaxBytes)
	switch {
	case errors.Is(err, ErrBlobTooLarge):
		if sha != "" {
			licenseIDs.Add(sha, licenseinfo.Match{})
		}
		return ""
	case err != nil:
		return ""
	}
	return identifyLicense(blobSHA, body).ID
}

// isRootLicensePath reports whether path is a license file at the repo
// root, the files the code browser previews as a license.
func isRootLicensePath(path string) bool {
	return path != "" && !strings.Contains(path, "/") && licenseinfo.IsCandidate(path)
}

// licenseDoc reads a license file's text as a document: the rules
// summary of its license, when known, and the reflowed text (or, for
// markdown, the rendered markdown in markdownHTML).
func licenseDoc(path, id string, body []byte, markdownHTML string) views.LicenseDoc {
	doc := views.LicenseDoc{Path: path, ID: id}
	if id != "" {
		doc.Rules, doc.HasRules = licenseinfo.Lookup(id)
	}
	if markdownHTML != "" {
		doc.MarkdownHTML = markdownHTML
	} else {
		doc.Blocks = licenseinfo.Reflow(string(body))
	}
	return doc
}

// repoHomeDocURL is the repo home with doc selected in the README panel
// ("" selects the README), keeping the requested branch ("" for the
// default). It ends at the panel, so a click there keeps it in view.
func repoHomeDocURL(ns, name, branch, doc string) string {
	q := url.Values{}
	if branch != "" {
		q.Set("branch", branch)
	}
	if doc != "" {
		q.Set("doc", doc)
	}
	u := "/" + url.PathEscape(ns) + "/" + url.PathEscape(name)
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u + "#" + views.RepoReadmeAnchor
}

// loadRepoHomeLicenses fills the repo home's licenses: the meta line's and
// switch's entries and, when doc names one of them, the license the panel
// shows instead of the README.
func loadRepoHomeLicenses(ctx context.Context, ct *codeTree, data *views.RepoHomeData, root []TreeEntry, requestedBranch, doc string) {
	found := findLicenses(ctx, ct, root)
	if len(found) == 0 {
		return
	}
	ns, name := data.Namespace, data.Name
	data.ReadmeDocURL = repoHomeDocURL(ns, name, requestedBranch, "")
	for _, l := range found {
		entry := views.RepoLicense{Path: l.path, ID: l.id, URL: repoHomeDocURL(ns, name, requestedBranch, l.path)}
		if doc != "" && doc == l.path && data.License == nil {
			entry.Selected = true
			data.License = loadPanelLicense(ctx, ct, ns, name, l, len(found) > 1)
		}
		data.Licenses = append(data.Licenses, entry)
	}
}

// loadPanelLicense reads the license l for the README panel, with the
// README's limits: a binary or too large file shows a note instead.
func loadPanelLicense(ctx context.Context, ct *codeTree, ns, name string, l rootLicense, showFile bool) *views.RepoHomeLicense {
	out := &views.RepoHomeLicense{Path: l.path}
	body, blobSHA, _, err := ct.readBlob(ctx, l.path)
	switch {
	case errors.Is(err, ErrBlobTooLarge):
		out.TooLarge = true
		return out
	case err != nil:
		return out
	}
	out.Size = int64(len(body))
	if codesearch.IsBinary(body) {
		out.Binary = true
		return out
	}
	if out.Size > BlobMaxRenderSize {
		out.TooLarge = true
		return out
	}
	md := ""
	if isMarkdownPath(l.path) {
		md, _ = renderRepositoryMarkdownHTML(ctx, ct, ns, name, l.path, blobSHA, string(body))
	}
	out.Doc = licenseDoc(l.path, l.id, body, md)
	out.Doc.ShowFile = showFile
	return out
}
