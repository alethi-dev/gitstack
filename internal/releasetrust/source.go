package releasetrust

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/protocol"
	"github.com/alethi-dev/gitstack/release"
)

// DefaultRepo is the repo releases are published to. gs update installs
// only from it.
const DefaultRepo = "alethi-dev/gitstack-releases"

// Size caps on what a Source reads. An archive is capped by its caller.
const (
	maxListBody      = 4 << 20
	maxChecksumsBody = 1 << 20
	maxSmallAsset    = 64 << 10
)

// maxListReleases is how many of the newest releases a key list is read
// from. Every release attaches the list current when it was cut, so the
// newest few hold the newest list even when one of them was tampered with.
const maxListReleases = 5

// Source reads releases from the release repo: the list through GitHub's
// API, and assets through their download URLs, which do not count against
// the API's rate limit. Asset names come from the release's version and
// the compiled-in pattern, never from the API's answer.
type Source struct {
	Repo      string       // owner/name; default DefaultRepo
	API       string       // default https://api.github.com
	Download  string       // default https://github.com
	Client    *http.Client // default: a client with a 30s timeout
	UserAgent string       // default "gitstack"
}

// ErrNoAsset is a release asset that does not exist.
var ErrNoAsset = errors.New("no such release asset")

// ChecksumsAsset, CompatAsset and ArchiveAsset are a release's asset
// names, as .goreleaser.yml writes them.
func ChecksumsAsset(version string) string { return "gitstack_" + version + "_checksums.txt" }

// CompatAsset is the release's compat.json.
func CompatAsset(version string) string { return "gitstack_" + version + "_compat.json" }

// ArchiveAsset is the release's gs archive for an OS and architecture.
func ArchiveAsset(version, goos, goarch string) string {
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	return "gitstack_" + version + "_" + goos + "_" + goarch + ext
}

func (s Source) repo() string {
	if s.Repo == "" {
		return DefaultRepo
	}
	return s.Repo
}

func (s Source) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (s Source) get(ctx context.Context, u, accept string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	ua := s.UserAgent
	if ua == "" {
		ua = "gitstack"
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", accept)
	res, err := s.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return nil, ErrNoAsset
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", u, res.Status)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", u, err)
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("GET %s: larger than %d bytes", u, limit)
	}
	return body, nil
}

var plainVersion = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// Releases lists the published releases among the newest 30, newest
// first by semver rather than the API's order, as plain X.Y.Z versions.
// Drafts, prereleases and tags that are not vX.Y.Z are left out.
func (s Source) Releases(ctx context.Context) ([]string, error) {
	api := s.API
	if api == "" {
		api = "https://api.github.com"
	}
	u := strings.TrimRight(api, "/") + "/repos/" + s.repo() + "/releases?per_page=30"
	body, err := s.get(ctx, u, "application/vnd.github+json", maxListBody)
	if errors.Is(err, ErrNoAsset) {
		return nil, fmt.Errorf("GET %s: 404 Not Found", u)
	}
	if err != nil {
		return nil, err
	}
	var rels []struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if err := json.Unmarshal(body, &rels); err != nil {
		return nil, fmt.Errorf("GET %s: %w", u, err)
	}
	var out []string
	for _, r := range rels {
		v := strings.TrimPrefix(r.Tag, "v")
		if r.Draft || r.Prerelease || !strings.HasPrefix(r.Tag, "v") || !plainVersion.MatchString(v) || slices.Contains(out, v) {
			continue
		}
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b string) int { return protocol.Compare(b, a) })
	return out, nil
}

// Asset downloads a release asset of at most limit bytes. A missing asset
// is ErrNoAsset.
func (s Source) Asset(ctx context.Context, version, name string, limit int64) ([]byte, error) {
	dl := s.Download
	if dl == "" {
		dl = "https://github.com"
	}
	u := strings.TrimRight(dl, "/") + "/" + s.repo() + "/releases/download/v" + url.PathEscape(version) + "/" + url.PathEscape(name)
	return s.get(ctx, u, "application/octet-stream", limit)
}

// KeyList is the key list to verify releases with: the newest among the
// compiled-in one, those attached to the newest releases in versions
// (newest first, as Releases returns them) and known (lists the caller
// kept), refusing one older than seen (see Trust.Newest). A release with
// no list, or one that does not verify, is skipped.
func (s Source) KeyList(ctx context.Context, t Trust, seen int, versions []string, known ...SignedList) (KeyList, SignedList, error) {
	if err := t.Err(); err != nil {
		return KeyList{}, SignedList{}, err
	}
	candidates := slices.Clone(known)
	for _, v := range versions[:min(len(versions), maxListReleases)] {
		body, err := s.Asset(ctx, v, release.KeyListAsset, maxSmallAsset)
		if err != nil {
			continue
		}
		sig, err := s.Asset(ctx, v, release.KeyListSigAsset, maxSmallAsset)
		if err != nil {
			continue
		}
		candidates = append(candidates, SignedList{Body: body, Sig: sig})
	}
	return t.Newest(seen, candidates...)
}

// Compat is a release's compat.json (cmd/releasetool compat).
type Compat struct {
	Version     string `json:"version"`
	MinServer   string `json:"min_server"`
	MinClient   string `json:"min_client"`
	ImageDigest string `json:"image_digest,omitempty"`
}

// Release is a release whose checksums file carries a signature from a key
// on the list it was verified with.
type Release struct {
	Version string
	// Compat is the release's compat.json, which the signed checksums
	// cover; nil for a release without one.
	Compat *Compat
	sums   map[string]string // asset name -> sha256 hex
}

// Verify reads a release's checksums file and its minisign signature, and
// checks the signature against list. When the checksums list compat.json,
// it is read and checked against them too.
func (s Source) Verify(ctx context.Context, list KeyList, version string) (Release, error) {
	if !plainVersion.MatchString(version) {
		return Release{}, fmt.Errorf("%q is not a release version", version)
	}
	name := ChecksumsAsset(version)
	sums, err := s.Asset(ctx, version, name, maxChecksumsBody)
	if err != nil {
		return Release{}, fmt.Errorf("gs %s: %s: %w", version, name, err)
	}
	sig, err := s.Asset(ctx, version, name+".minisig", maxSmallAsset)
	if err != nil {
		return Release{}, fmt.Errorf("gs %s: %s.minisig: %w", version, name, err)
	}
	if err := list.Verify(sums, sig); err != nil {
		return Release{}, fmt.Errorf("gs %s: %s: %w", version, name, err)
	}
	r := Release{Version: version}
	if r.sums, err = parseChecksums(sums); err != nil {
		return Release{}, fmt.Errorf("gs %s: %s: %w", version, name, err)
	}
	compatName := CompatAsset(version)
	if _, listed := r.sums[compatName]; !listed {
		return r, nil
	}
	body, err := s.Asset(ctx, version, compatName, maxSmallAsset)
	if err != nil {
		return Release{}, fmt.Errorf("gs %s: %s: %w", version, compatName, err)
	}
	if err := r.Check(compatName, body); err != nil {
		return Release{}, err
	}
	var c Compat
	if err := json.Unmarshal(body, &c); err != nil {
		return Release{}, fmt.Errorf("gs %s: %s: %w", version, compatName, err)
	}
	if c.Version != version || (c.MinServer != "" && !protocol.Valid(c.MinServer)) {
		return Release{}, fmt.Errorf("gs %s: %s names version %q, min_server %q", version, compatName, c.Version, c.MinServer)
	}
	r.Compat = &c
	return r, nil
}

var checksumLine = regexp.MustCompile(`^([0-9a-f]{64})  (\S+)$`)

func parseChecksums(body []byte) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(body))
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" {
			continue
		}
		m := checksumLine.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("not a checksums line: %q", line)
		}
		if _, dup := out[m[2]]; dup {
			return nil, fmt.Errorf("%s is listed twice", m[2])
		}
		out[m[2]] = m[1]
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// Check reports whether body is the asset the verified checksums list
// under name.
func (r Release) Check(name string, body []byte) error {
	want, ok := r.sums[name]
	if !ok {
		return fmt.Errorf("gs %s: the signed checksums do not list %s", r.Version, name)
	}
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != want {
		return fmt.Errorf("gs %s: %s does not match its signed checksum", r.Version, name)
	}
	return nil
}

// Supports reports whether a server at serverVersion meets the release's
// min_server. A release without compat.json, a server whose version is
// unknown (""), and a dev server meet it.
func (r Release) Supports(serverVersion string) bool {
	if r.Compat == nil || r.Compat.MinServer == "" {
		return true
	}
	return protocol.Compare(serverVersion, r.Compat.MinServer) >= 0
}
