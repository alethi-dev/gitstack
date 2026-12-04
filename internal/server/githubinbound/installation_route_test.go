package githubinbound_test

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
)

// Every repository lookup carries the installation the delivery came from,
// so the resolver can drop a delivery about a repository id the repo is
// not linked to through that installation. Before the fix the lookup had
// only the repository id.
func TestReceiverResolvesWithTheDeliveryInstallation(t *testing.T) {
	store := &fakeStore{}
	var asked []int64
	resolve := func(_ context.Context, repoID, installationID int64) (string, string, bool) {
		asked = append(asked, installationID)
		return "acme", "site", repoID == 4242 && installationID == 9
	}
	r := githubinbound.NewReceiver("topsecret", store, resolve)
	ctx := context.Background()
	for _, inst := range []string{`"installation":{"id":9},`, `"installation":{"id":8},`, ``} {
		body := `{"action":"opened","issue":{"number":7,"id":1001,"title":"Bug","state":"open","updated_at":"2026-06-13T01:00:00Z"},` + inst + `"repository":{"id":4242}}`
		if status, err := r.Process(ctx, "issues", []byte(body)); status != 200 || err != nil {
			t.Fatalf("Process(%s) = %d, %v; want 200", inst, status, err)
		}
	}
	if len(store.issues) != 1 {
		t.Fatalf("stored %d issues; want only installation 9's", len(store.issues))
	}
	check := `{"action":"completed","check_run":{"id":5,"name":"ci","head_sha":"abc","status":"completed","conclusion":"success"},"installation":{"id":8},"repository":{"id":4242}}`
	if _, err := r.Process(ctx, "check_run", []byte(check)); err != nil {
		t.Fatal(err)
	}
	if len(store.checks) != 0 {
		t.Fatalf("a check from installation 8 was stored: %+v", store.checks)
	}
	want := []int64{9, 8, 0, 8}
	if len(asked) != len(want) {
		t.Fatalf("resolver asked with %v; want %v", asked, want)
	}
	for i := range want {
		if asked[i] != want[i] {
			t.Fatalf("resolver asked with %v; want %v", asked, want)
		}
	}
}
