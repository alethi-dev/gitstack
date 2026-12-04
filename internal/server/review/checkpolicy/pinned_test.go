package checkpolicy

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
)

func row(integration, kind, name string, o checks.Outcome) checks.Check {
	return checks.Check{Integration: integration, Kind: kind, CheckName: name, Outcome: o}
}

// TestEvaluateAcrossIntegrations pins the rule for a name more than one
// integration reports, and for names pinned to a connector kind.
func TestEvaluateAcrossIntegrations(t *testing.T) {
	gh := func(name string, o checks.Outcome) checks.Check { return row("github", "github", name, o) }
	bk := func(name string, o checks.Outcome) checks.Check { return row("01BK", "buildkite", name, o) }
	for _, tt := range []struct {
		name     string
		required []string
		reported []checks.Check
		want     State
	}{
		{"unqualified passes on one passing report", []string{"test"}, []checks.Check{bk("test", checks.OutcomePass)}, StateSuccess},
		{"unqualified fails when any integration fails", []string{"test"},
			[]checks.Check{gh("test", checks.OutcomePass), bk("test", checks.OutcomeFail)}, StateFailure},
		{"unqualified waits while one still runs", []string{"test"},
			[]checks.Check{gh("test", checks.OutcomePass), bk("test", checks.OutcomeRunning)}, StatePending},
		{"unqualified passes beside a cancelled run", []string{"test"},
			[]checks.Check{gh("test", checks.OutcomeCancelled), bk("test", checks.OutcomePass)}, StateSuccess},
		{"only cancelled is no result", []string{"test"},
			[]checks.Check{gh("test", checks.OutcomeCancelled), bk("test", checks.OutcomeStale)}, StateMissing},
		{"pinned ignores another kind's pass", []string{"buildkite:test"}, []checks.Check{gh("test", checks.OutcomePass)}, StateMissing},
		{"pinned reads its own kind", []string{"buildkite:test"},
			[]checks.Check{gh("test", checks.OutcomeFail), bk("test", checks.OutcomePass)}, StateSuccess},
		{"pinned fails on its own kind's failure", []string{"buildkite:test"},
			[]checks.Check{gh("test", checks.OutcomePass), bk("test", checks.OutcomeFail)}, StateFailure},
		{"pinned github", []string{"github:lint"}, []checks.Check{gh("lint", checks.OutcomePass), bk("lint", checks.OutcomeFail)}, StateSuccess},
		{"an unknown prefix is part of the name", []string{"ci: test"},
			[]checks.Check{gh("ci: test", checks.OutcomePass)}, StateSuccess},
		{"an unknown prefix is never a kind", []string{"ci:test"}, []checks.Check{gh("test", checks.OutcomePass)}, StateMissing},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := Evaluate(Policy{Enabled: true, Required: tt.required}, tt.reported)
			if got.State != tt.want {
				t.Fatalf("Evaluate = %+v, want %q", got, tt.want)
			}
			if got.State == StateMissing && (len(got.Missing) != 1 || got.Missing[0] != tt.required[0]) {
				t.Fatalf("Missing = %v, want the required name as written", got.Missing)
			}
		})
	}
}

func TestParseName(t *testing.T) {
	for in, want := range map[string][2]string{
		"test":             {"", "test"},
		"buildkite:deploy": {"buildkite", "deploy"},
		"github:ci / test": {"github", "ci / test"},
		"circleci:test":    {"", "circleci:test"},
		"buildkite:":       {"buildkite", ""},
	} {
		if k, n := checks.ParseName(in); k != want[0] || n != want[1] {
			t.Errorf("ParseName(%q) = %q, %q; want %q, %q", in, k, n, want[0], want[1])
		}
	}
}

func TestParseRejectsPinnedNameWithoutCheck(t *testing.T) {
	if _, err := Parse([]byte(`required = ["buildkite:"]`)); err == nil || !strings.Contains(err.Error(), "names no check") {
		t.Fatalf("Parse = %v, want a names-no-check error", err)
	}
	if _, err := Parse([]byte(`required = ["buildkite:deploy", "test"]`)); err != nil {
		t.Fatalf("Parse pinned = %v", err)
	}
}
