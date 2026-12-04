package views

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// TestSettingsBilling_RendersStorageRow proves the personal billing page
// shows storage usage against the cap, and omits it when usage is unknown.
func TestSettingsBilling_RendersStorageRow(t *testing.T) {
	d := SettingsBillingData{
		Namespace: "joel",
		Enabled:   true,
		State:     BillingState{Tier: "free", ManagedBy: "manual", Seats: 1},
		Storage:   StorageUsage{Known: true, Used: "1.2 GiB", Limit: "2.0 GiB", Percent: 60},
	}
	html := string(renderSettingsBilling(t, d))
	if !strings.Contains(html, "1.2 GiB of 2.0 GiB") {
		t.Errorf("/settings/billing does not show storage usage\n--- HTML ---\n%s", html)
	}

	d.Storage = StorageUsage{}
	if html := string(renderSettingsBilling(t, d)); strings.Contains(html, "data-storage-usage") {
		t.Errorf("/settings/billing should omit the row when usage is unknown\n--- HTML ---\n%s", html)
	}
}

// TestOrgSettings_RendersStorageRow proves the org settings page shows
// storage usage too, including the over-the-cap note. An org's storage pool
// is the one a team is most likely to fill.
func TestOrgSettings_RendersStorageRow(t *testing.T) {
	d := OrgSettingsData{
		Handle:      "acme",
		DisplayName: "Acme Inc",
		Billing: SettingsBillingData{
			Namespace: "acme",
			Org:       true,
			Enabled:   true,
			State:     BillingState{Tier: "free", ManagedBy: "manual", Seats: 3},
			Storage:   StorageUsage{Known: true, Used: "3.0 GiB", Limit: "2.0 GiB", Percent: 100, Over: true},
		},
	}
	var buf bytes.Buffer
	if err := OrgSettings(d, "csrf-token-xyz").Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	html := buf.String()
	for _, want := range []string{"data-storage-usage", "3.0 GiB of 2.0 GiB", "data-storage-over"} {
		if !strings.Contains(html, want) {
			t.Errorf("org settings missing %q\n--- HTML ---\n%s", want, html)
		}
	}
}
