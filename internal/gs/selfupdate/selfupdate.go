// Package selfupdate is gs update: it picks a release, verifies it, and
// replaces the running gs with it (docs/design/2026-11-01-releases.md,
// "gs update").
//
// It installs only from the compiled-in release repo, and trusts a release
// only when its checksums file carries a minisign signature from a key on
// the newest root-signed key list (internal/releasetrust). The archive's
// SHA-256 must match those verified checksums, and asset names come from
// the compiled-in pattern, never from the API. It never installs a version
// older than the running gs.
package selfupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/protocol"
	"github.com/alethi-dev/gitstack/internal/releasetrust"
)

// maxArchive caps the archive download, which is held in memory.
const maxArchive = 100 << 20

// KeysFile is the newest key list gs has trusted, in the gs config folder
// next to servers.json: a later gs update refuses a list older than it.
const KeysFile = "release-keys.json"

// Updater holds what gs update reads. New is the production one; tests
// swap the source, the trust and the paths.
type Updater struct {
	Source releasetrust.Source
	Trust  releasetrust.Trust
	// KeysPath is the stored key list ("" keeps none).
	KeysPath string
	// Current is the running gs's version.
	Current      string
	GOOS, GOARCH string
}

// New is the production updater: the compiled-in repo and trust, the
// user's stored key list, and this binary's version and platform.
func New(src releasetrust.Source) Updater {
	path := ""
	if dir, err := config.Dir(); err == nil {
		path = filepath.Join(dir, KeysFile)
	}
	return Updater{
		Source:   src,
		Trust:    releasetrust.Compiled(),
		KeysPath: path,
		Current:  buildinfo.Version,
		GOOS:     runtime.GOOS,
		GOARCH:   runtime.GOARCH,
	}
}

// Choice is what gs update would install.
type Choice struct {
	// Current is the running gs; Target the release to install, "" when
	// there is nothing newer to install.
	Current string
	Target  string
	// Newest is the newest verified release, and NewestNeeds the server it
	// needs when that is newer than the server's, so it was passed over.
	Newest      string
	NewestNeeds string
	// TargetNeeds is the server a requested version needs, when the
	// server's is older; it is installed anyway, because it was asked for.
	TargetNeeds string

	release releasetrust.Release
}

var plainVersion = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// Choose picks the release to install. want is a version the user named,
// or "" for the newest release a server at serverVersion supports ("" when
// there is no server, or it is unknown: the newest). Releases that do not
// verify are skipped; a named one that does not verify is an error.
func (u Updater) Choose(ctx context.Context, want, serverVersion string) (Choice, error) {
	c := Choice{Current: u.Current}
	if want != "" {
		if !plainVersion.MatchString(want) {
			return c, fmt.Errorf("%q is not a release version; want X.Y.Z", want)
		}
		if protocol.Compare(want, u.Current) < 0 {
			return c, fmt.Errorf("gs %s is older than this gs (%s), and gs update never installs an older version", want, u.Current)
		}
	}
	versions, err := u.Source.Releases(ctx)
	if err != nil {
		return c, fmt.Errorf("listing gs releases: %w", err)
	}
	list, err := u.keyList(ctx, versions)
	if err != nil {
		return c, err
	}
	if want != "" {
		if protocol.Compare(want, u.Current) == 0 {
			return c, nil
		}
		rel, err := u.Source.Verify(ctx, list, want)
		if err != nil {
			return c, err
		}
		c.Target, c.Newest, c.release = want, want, rel
		if !rel.Supports(serverVersion) {
			c.TargetNeeds = rel.Compat.MinServer
		}
		return c, nil
	}
	var errs []error
	for _, v := range versions {
		if protocol.Compare(v, u.Current) <= 0 {
			break
		}
		rel, err := u.Source.Verify(ctx, list, v)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if c.Newest == "" {
			c.Newest = v
		}
		if !rel.Supports(serverVersion) {
			if c.NewestNeeds == "" {
				c.NewestNeeds = rel.Compat.MinServer
			}
			continue
		}
		c.Target, c.release = v, rel
		return c, nil
	}
	if c.Newest == "" && len(errs) > 0 {
		return c, fmt.Errorf("no newer gs release verified: %w", errors.Join(errs...))
	}
	return c, nil
}

// keyList is the newest key list, counting the one stored by an earlier
// gs update, which it replaces when a newer one verifies.
func (u Updater) keyList(ctx context.Context, versions []string) (releasetrust.KeyList, error) {
	stored, seen := u.loadKeys()
	var known []releasetrust.SignedList
	if seen > 0 {
		known = append(known, stored)
	}
	list, signed, err := u.Source.KeyList(ctx, u.Trust, seen, versions, known...)
	if err != nil {
		return releasetrust.KeyList{}, fmt.Errorf("release key list: %w", err)
	}
	if list.Version > seen {
		u.saveKeys(signed)
	}
	return list, nil
}

// keysFile is release-keys.json: the signed list, as published.
type keysFile struct {
	KeysJSON string `json:"keys_json"`
	Minisig  string `json:"minisig"`
}

// loadKeys is the stored list and its version, 0 when there is none or it
// does not verify against the root key.
func (u Updater) loadKeys() (releasetrust.SignedList, int) {
	if u.KeysPath == "" {
		return releasetrust.SignedList{}, 0
	}
	data, err := os.ReadFile(u.KeysPath)
	if err != nil {
		return releasetrust.SignedList{}, 0
	}
	var f keysFile
	if json.Unmarshal(data, &f) != nil {
		return releasetrust.SignedList{}, 0
	}
	s := releasetrust.SignedList{Body: []byte(f.KeysJSON), Sig: []byte(f.Minisig)}
	l, err := u.Trust.Open(s)
	if err != nil {
		return releasetrust.SignedList{}, 0
	}
	return s, l.Version
}

// saveKeys stores the list through a temp file and a rename. Best-effort:
// a failed write only means the next run does not know the list.
func (u Updater) saveKeys(s releasetrust.SignedList) {
	if u.KeysPath == "" {
		return
	}
	data, err := json.MarshalIndent(keysFile{KeysJSON: string(s.Body), Minisig: string(s.Sig)}, "", "  ")
	if err != nil {
		return
	}
	dir := filepath.Dir(u.KeysPath)
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".release-keys-*.json")
	if err != nil {
		return
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(tmp.Name(), u.KeysPath) != nil {
		_ = os.Remove(tmp.Name())
	}
}

// Download downloads the target's archive for this platform into memory
// and checks it against the verified checksums.
func (u Updater) Download(ctx context.Context, c Choice) ([]byte, error) {
	if c.Target == "" {
		return nil, errors.New("no release chosen")
	}
	name := releasetrust.ArchiveAsset(c.Target, u.GOOS, u.GOARCH)
	archive, err := u.Source.Asset(ctx, c.Target, name, maxArchive)
	if err != nil {
		return nil, fmt.Errorf("gs %s: %s: %w", c.Target, name, err)
	}
	if err := c.release.Check(name, archive); err != nil {
		return nil, err
	}
	return archive, nil
}
