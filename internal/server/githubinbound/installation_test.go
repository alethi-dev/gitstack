package githubinbound_test

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
)

func TestReceiverDispatchesInstallationChange(t *testing.T) {
	// resolve is irrelevant for installation events (not repo-scoped); it must
	// not be consulted.
	resolve := func(context.Context, int64, int64) (string, string, bool) {
		t.Fatal("resolve called for installation event")
		return "", "", false
	}
	r := githubinbound.NewReceiver("topsecret", &fakeStore{}, resolve)
	var gotID int64 = -1
	r.WithInstallationChange(func(_ context.Context, installationID int64) { gotID = installationID })

	for _, event := range []string{"installation", "installation_repositories"} {
		gotID = -1
		body := `{"action":"new_permissions_accepted","installation":{"id":142939680}}`
		status, err := r.Handle(context.Background(), event, []byte(body), sign("topsecret", body))
		if err != nil || status != 200 {
			t.Fatalf("%s: status=%d err=%v", event, status, err)
		}
		if gotID != 142939680 {
			t.Fatalf("%s: installChange got id=%d, want 142939680", event, gotID)
		}
	}
}

func TestReceiverInstallationChangeNilSafe(t *testing.T) {
	// No hook registered: the event is still acked 200, not dropped as an error.
	r := githubinbound.NewReceiver("topsecret", &fakeStore{}, func(context.Context, int64, int64) (string, string, bool) { return "", "", false })
	body := `{"action":"created","installation":{"id":1}}`
	status, err := r.Handle(context.Background(), "installation", []byte(body), sign("topsecret", body))
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
}

func TestReceiverDispatchesRuleChange(t *testing.T) {
	resolve := func(context.Context, int64, int64) (string, string, bool) {
		t.Fatal("resolve called for a rule change event")
		return "", "", false
	}
	r := githubinbound.NewReceiver("topsecret", &fakeStore{}, resolve)
	type change struct {
		id          int64
		owner, repo string
	}
	var got []change
	r.WithRuleChange(func(_ context.Context, installationID int64, owner, repo string) {
		got = append(got, change{installationID, owner, repo})
	})

	for _, tc := range []struct {
		event, body string
		want        change
	}{
		{"repository_ruleset", `{"action":"edited","repository_ruleset":{"id":1},"repository":{"name":"go-tui","owner":{"login":"grindlemire"}},"installation":{"id":7}}`, change{7, "grindlemire", "go-tui"}},
		{"branch_protection_rule", `{"action":"deleted","rule":{"id":2},"repository":{"name":"site","owner":{"login":"acme"}},"installation":{"id":8}}`, change{8, "acme", "site"}},
		{"branch_protection_configuration", `{"action":"disabled","repository":{"name":"site","owner":{"login":"acme"}},"installation":{"id":10}}`, change{10, "acme", "site"}},
		// An organization ruleset carries no repository.
		{"repository_ruleset", `{"action":"created","repository_ruleset":{"id":3},"organization":{"login":"acme"},"installation":{"id":9}}`, change{9, "", ""}},
	} {
		got = nil
		status, err := r.Handle(context.Background(), tc.event, []byte(tc.body), sign("topsecret", tc.body))
		if err != nil || status != 200 {
			t.Fatalf("%s: status=%d err=%v", tc.event, status, err)
		}
		if len(got) != 1 || got[0] != tc.want {
			t.Errorf("%s: ruleChange got %+v, want %+v", tc.event, got, tc.want)
		}
	}
}
