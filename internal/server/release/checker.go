// Package release lets the server learn the newest gs release from the
// public release repo, share it with clients, and tell the admin about a
// newer server (docs/design/2026-11-01-releases.md, "The update check").
//
// It trusts a release only when its checksums carry a signature from a key
// on the root-signed key list (internal/releasetrust), the same check gs
// update makes, so a forged release never nudges gs toward a version that
// does not install. It is best-effort: a failed refresh keeps the last
// known-good values, and a checker that never succeeds reports "".
package release

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/releasetrust"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
)

const (
	// DefaultRepo is the public mirror repo GoReleaser publishes releases to.
	DefaultRepo = releasetrust.DefaultRepo
	// DefaultInterval is how often the releases are read again.
	DefaultInterval = time.Hour
)

// Checker caches what it learned from the release repo. Its reads are safe
// while the background refresh writes.
type Checker struct {
	mu sync.RWMutex
	// latest is the newest verified release this server supports: its
	// min_server is at most the server's version.
	latest string
	// newest is the newest verified release, whatever server it needs.
	newest string
	// seen is the highest key list version trusted so far, so a later
	// refresh refuses an older list.
	seen int

	source   releasetrust.Source
	trust    releasetrust.Trust
	server   string
	interval time.Duration
	disabled bool
}

// Options configures New. All fields are optional.
type Options struct {
	Repo     string        // default DefaultRepo
	Interval time.Duration // default DefaultInterval
	Disabled bool          // when true, StartRefresh is a no-op and Latest() stays empty
	Client   *http.Client  // default: a client with a 30s timeout
	// API and Download are the GitHub API and download roots; set by tests.
	API      string
	Download string
	// Trust is the root key and floor key list; default the compiled-in
	// ones. Set by tests.
	Trust *releasetrust.Trust
	// ServerVersion is this server's version; default buildinfo.Version.
	ServerVersion string
}

// New builds a Checker. It performs no network work until StartRefresh.
func New(opts Options) *Checker {
	interval := opts.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}
	trust := releasetrust.Compiled()
	if opts.Trust != nil {
		trust = *opts.Trust
	}
	server := opts.ServerVersion
	if server == "" {
		server = buildinfo.Version
	}
	return &Checker{
		source: releasetrust.Source{
			Repo:      opts.Repo,
			API:       opts.API,
			Download:  opts.Download,
			Client:    opts.Client,
			UserAgent: "gitstack-server",
		},
		trust:    trust,
		server:   server,
		interval: interval,
		disabled: opts.Disabled,
	}
}

// NewStatic returns a Checker that always reports v as both the newest
// release and the newest this server supports, and never refreshes. Used
// by tests and available as an operator pin if ever needed.
func NewStatic(v string) *Checker { return &Checker{latest: v, newest: v, disabled: true} }

// Latest returns the newest verified release this server supports
// (without a leading "v"), or "" when nothing has been learned yet. It is
// what gs is told to upgrade to.
func (c *Checker) Latest() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.latest
}

// Newest returns the newest verified release, which may need a newer
// server than this one, or "" when nothing has been learned yet.
func (c *Checker) Newest() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.newest
}

// StartRefresh starts a job on r that reads the releases once immediately,
// then every interval until ctx is done. It is a no-op when the checker is
// disabled. The job is per-server: each process caches its own values.
func (c *Checker) StartRefresh(ctx context.Context, r jobs.Runner) {
	if c.disabled {
		return
	}
	r.Start(ctx, jobs.Job{
		Name:      "release-check",
		Scope:     jobs.PerServer,
		Interval:  c.interval,
		Immediate: true,
		Run: func(ctx context.Context) {
			if err := c.refreshOnce(ctx); err != nil {
				log.Debug("release check failed", "err", err)
			}
		},
	})
}

// refreshOnce reads the releases once and stores what it learned. On any
// failure it returns an error and leaves the cached values untouched
// (keep-last-good).
//
// Newest first by semver, it verifies each release and stops at the first
// this server supports. A release that does not verify is skipped, not
// fatal.
func (c *Checker) refreshOnce(ctx context.Context) error {
	versions, err := c.source.Releases(ctx)
	if err != nil {
		return fmt.Errorf("release check: %w", err)
	}
	c.mu.RLock()
	seen := c.seen
	c.mu.RUnlock()
	list, _, err := c.source.KeyList(ctx, c.trust, seen, versions)
	if err != nil {
		return fmt.Errorf("release check: %w", err)
	}
	var latest, newest string
	var errs []error
	for _, v := range versions {
		rel, err := c.source.Verify(ctx, list, v)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if newest == "" {
			newest = v
		}
		if rel.Supports(c.server) {
			latest = v
			break
		}
	}
	if newest == "" {
		return fmt.Errorf("release check: no release verified: %w", errors.Join(errs...))
	}
	c.mu.Lock()
	c.latest, c.newest, c.seen = latest, newest, max(c.seen, list.Version)
	c.mu.Unlock()
	return nil
}
