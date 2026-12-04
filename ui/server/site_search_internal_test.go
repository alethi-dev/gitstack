package server

import (
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/changelog"
)

// A changelog entry indexes as one record linking to its /changelog
// anchor, with its date and, for a gs release, the version.
func TestChangelogSearchRecords(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC)
	got := changelogSearchRecords([]changelog.Entry{
		{Slug: "stale-manifest", Title: "Leftover data cleared", Date: day, Summary: "Commands clear it.", Body: "Run `gs commit` as **usual**.", Surface: changelog.SurfaceCLI, GSVersion: "0.7.2"},
		{Slug: "top-bar", Title: "A new top bar", Date: day, Summary: "One bar.", Surface: changelog.SurfaceWeb, GSVersion: "0.7.0"},
	})
	want := []searchRecord{
		{ID: "changelog::stale-manifest", Path: "changelog", Hash: "stale-manifest", PageTitle: "Leftover data cleared", Body: "Commands clear it.\nRun   as usual.", Source: "changelog", Date: "2026-10-03", GSVersion: "0.7.2"},
		// A web entry ships in no gs release.
		{ID: "changelog::top-bar", Path: "changelog", Hash: "top-bar", PageTitle: "A new top bar", Body: "One bar.", Source: "changelog", Date: "2026-10-03"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d records; want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("record %d = %+v; want %+v", i, got[i], want[i])
		}
	}
}
