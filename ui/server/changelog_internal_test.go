package server

import (
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/changelog"
)

// A quiet entry is listed in the panel but never marked unread or counted.
func TestWhatsNewPanelQuietEntryNotUnread(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	seen := now.AddDate(0, 0, -7)
	entries := []changelog.Entry{
		{Slug: "quiet", Title: "Quiet", Date: now.AddDate(0, 0, -1), Surface: changelog.SurfaceWeb, Quiet: true},
		{Slug: "loud", Title: "Loud", Date: now.AddDate(0, 0, -2), Surface: changelog.SurfaceWeb},
	}
	p := whatsNewPanel(entries, seen, now)
	if p.Unread != 1 {
		t.Errorf("Unread = %d, want 1", p.Unread)
	}
	unread := map[string]bool{}
	for _, g := range p.Groups {
		for _, e := range g.Entries {
			unread[e.Slug] = e.Unread
		}
	}
	if len(unread) != 2 || unread["quiet"] || !unread["loud"] {
		t.Errorf("panel unread = %v, want quiet listed but not unread, loud unread", unread)
	}
}
