package analytics

import (
	"os"
	"regexp"
	"testing"
)

// TestIngestRoutesMatchTheLockedPosthogJS: ingestRoutes is read off one
// posthog-js release's request call sites, and the proxy answers 404 to
// anything else, so a posthog-js upgrade that requests a new path would
// lose that data silently after a deploy. CI fails here instead: upgrading
// posthog-js means re-reading its RequestRouter call sites, updating
// ingestRoutes, and then IngestRoutesPosthogJS.
func TestIngestRoutesMatchTheLockedPosthogJS(t *testing.T) {
	lock, err := os.ReadFile("../../../ui/bun.lock")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`"posthog-js": \["posthog-js@([0-9][0-9A-Za-z.+-]*)"`).FindSubmatch(lock)
	if m == nil {
		t.Fatal("ui/bun.lock locks no posthog-js")
	}
	if got := string(m[1]); got != IngestRoutesPosthogJS {
		t.Fatalf("ui/bun.lock locks posthog-js %s, but ingestRoutes was read from %s: check the paths %s requests "+
			"from api_host (its RequestRouter call sites), update ingestRoutes, then IngestRoutesPosthogJS", got, IngestRoutesPosthogJS, got)
	}
}
