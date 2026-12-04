package checkpolicy

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

func TestEvaluate(t *testing.T) {
	success := githubinbound.Check{CheckName: "build", Status: "completed", Conclusion: "success"}
	pending := githubinbound.Check{CheckName: "test", Status: "in_progress"}
	failure := githubinbound.Check{CheckName: "lint", Status: "completed", Conclusion: "failure"}
	for _, tt := range []struct {
		name   string
		policy Policy
		checks []githubinbound.Check
		want   State
	}{
		{"disabled", Policy{}, []githubinbound.Check{failure}, StateDisabled},
		{"empty required with no checks", Policy{Enabled: true}, nil, StateMissing},
		{"empty required does not infer observed success", Policy{Enabled: true}, []githubinbound.Check{success}, StateMissing},
		{"named all success", Policy{Enabled: true, Required: []string{"build"}}, []githubinbound.Check{success}, StateSuccess},
		{"named pending", Policy{Enabled: true, Required: []string{"build", "test"}}, []githubinbound.Check{success, pending}, StatePending},
		{"named failing", Policy{Enabled: true, Required: []string{"build", "lint"}}, []githubinbound.Check{success, failure}, StateFailure},
		{"named missing", Policy{Enabled: true, Required: []string{"build", "test"}}, []githubinbound.Check{success}, StateMissing},
		{"named ignores unrelated failure", Policy{Enabled: true, Required: []string{"build"}}, []githubinbound.Check{success, failure}, StateSuccess},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := Evaluate(tt.policy, githubinbound.Neutral(tt.checks)); got.State != tt.want {
				t.Fatalf("Evaluate state = %q, want %q; result=%+v", got.State, tt.want, got)
			}
		})
	}
}

// TestEvaluateNewestRunAndNoResult pins how runs of one required check on
// one commit reduce: the newest run (larger GitHub id) decides, and a run
// that was cancelled or went stale is no result, never a failure.
func TestEvaluateNewestRunAndNoResult(t *testing.T) {
	p := Policy{Enabled: true, Required: []string{"build-and-test", "lint"}}
	run := func(name string, id int64, status, conclusion string) githubinbound.Check {
		return githubinbound.Check{CheckName: name, GitHubID: id, Kind: "check_run", Status: status, Conclusion: conclusion}
	}
	ok := func(name string, id int64) githubinbound.Check { return run(name, id, "completed", "success") }
	for _, tt := range []struct {
		name                                string
		checks                              []githubinbound.Check
		state                               State
		failing, pending, missing, noResult []string
	}{
		{"newest success over an older failure",
			[]githubinbound.Check{run("build-and-test", 1, "completed", "failure"), ok("build-and-test", 2), ok("lint", 3)},
			StateSuccess, nil, nil, nil, nil},
		{"newest failure over an older success",
			[]githubinbound.Check{ok("build-and-test", 1), run("build-and-test", 2, "completed", "failure"), ok("lint", 3)},
			StateFailure, []string{"build-and-test"}, nil, nil, nil},
		{"only cancelled",
			[]githubinbound.Check{run("build-and-test", 1, "completed", "cancelled"), run("lint", 2, "completed", "cancelled")},
			StateMissing, nil, nil, []string{"build-and-test", "lint"}, []string{"build-and-test", "lint"}},
		{"stale is no result",
			[]githubinbound.Check{run("build-and-test", 1, "completed", "stale"), ok("lint", 2)},
			StateMissing, nil, nil, []string{"build-and-test"}, []string{"build-and-test"}},
		{"cancelled superseded by in progress",
			[]githubinbound.Check{run("build-and-test", 1, "completed", "cancelled"), run("build-and-test", 3, "in_progress", ""), ok("lint", 2)},
			StatePending, nil, []string{"build-and-test"}, nil, nil},
		{"cancelled superseded by success",
			[]githubinbound.Check{run("build-and-test", 3, "completed", "success"), run("build-and-test", 1, "completed", "cancelled"), ok("lint", 2)},
			StateSuccess, nil, nil, nil, nil},
		{"cancelled superseded by failure",
			[]githubinbound.Check{run("build-and-test", 1, "completed", "cancelled"), run("build-and-test", 3, "completed", "failure"), ok("lint", 2)},
			StateFailure, []string{"build-and-test"}, nil, nil, nil},
		{"a newer cancelled run is no result even over a success",
			[]githubinbound.Check{ok("build-and-test", 1), run("build-and-test", 3, "completed", "cancelled"), ok("lint", 2)},
			StateMissing, nil, nil, []string{"build-and-test"}, []string{"build-and-test"}},
		{"cancelled while another check runs waits",
			[]githubinbound.Check{run("build-and-test", 1, "completed", "cancelled"), run("lint", 4, "queued", "")},
			StatePending, nil, []string{"lint"}, nil, []string{"build-and-test"}},
		{"cancelled beside a failure fails",
			[]githubinbound.Check{run("build-and-test", 1, "completed", "cancelled"), run("lint", 2, "completed", "failure")},
			StateFailure, []string{"lint"}, nil, nil, []string{"build-and-test"}},
		{"cancelled beside one never reported",
			[]githubinbound.Check{run("build-and-test", 1, "completed", "cancelled")},
			StateMissing, nil, nil, []string{"build-and-test", "lint"}, []string{"build-and-test"}},
		{"skipped passes",
			[]githubinbound.Check{run("build-and-test", 1, "completed", "skipped"), ok("lint", 2)},
			StateSuccess, nil, nil, nil, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := Evaluate(p, githubinbound.Neutral(tt.checks))
			if got.State != tt.state ||
				strings.Join(got.Failing, ",") != strings.Join(tt.failing, ",") ||
				strings.Join(got.Pending, ",") != strings.Join(tt.pending, ",") ||
				strings.Join(got.Missing, ",") != strings.Join(tt.missing, ",") ||
				strings.Join(got.NoResult, ",") != strings.Join(tt.noResult, ",") {
				t.Fatalf("Evaluate = %+v; want state %s failing %v pending %v missing %v no result %v",
					got, tt.state, tt.failing, tt.pending, tt.missing, tt.noResult)
			}
		})
	}
}

func TestConfigPolicy(t *testing.T) {
	yes, no := true, false
	for _, tt := range []struct {
		name    string
		cfg     Config
		linked  bool
		enabled bool
		req     []string
	}{
		{"linked without required", Config{}, true, false, nil},
		{"unlinked without required", Config{}, false, false, nil},
		{"linked with required", Config{Required: []string{"test", "build", " build ", ""}}, true, true, []string{"build", "test"}},
		{"unlinked with required, no enabled key", Config{Required: []string{"build"}}, false, false, []string{"build"}},
		{"explicit enable without required", Config{Enabled: &yes}, false, true, nil},
		{"explicit disable", Config{Enabled: &no, Required: []string{"build"}}, true, false, []string{"build"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := tt.cfg.Policy(tt.linked)
			if p.Enabled != tt.enabled || strings.Join(p.Required, ",") != strings.Join(tt.req, ",") {
				t.Fatalf("Policy = %+v; want enabled=%v required=%v", p, tt.enabled, tt.req)
			}
		})
	}
	p := Config{Enabled: &yes}.Policy(false)
	if got := Evaluate(p, githubinbound.Neutral([]githubinbound.Check{{CheckName: "build", Status: "completed", Conclusion: "success"}})); got.State != StateMissing {
		t.Fatalf("explicitly enabled policy without required names evaluated as %+v, want missing", got)
	}
}

func TestParseInvalidConfigFails(t *testing.T) {
	if _, err := Parse([]byte("enabled = definitely\n")); err == nil {
		t.Fatal("Parse invalid config succeeded; want error")
	}
	if _, err := Parse([]byte("dispatch = \".github/workflows/ci.yml\"\n")); err == nil {
		t.Fatal("Parse with a dispatch path succeeded; want error")
	}
}

func TestDispatch(t *testing.T) {
	for _, ok := range []string{"", "ci.yml", "ci.yaml", "build-and-test.yml", "v2_ci.yml", "ci.main.yml"} {
		if err := ValidateDispatch(ok); err != nil {
			t.Errorf("ValidateDispatch(%q) = %v; want ok", ok, err)
		}
	}
	for _, bad := range []string{"ci", "ci.json", ".yml", "ci .yml", " ci.yml", ".github/workflows/ci.yml", "../ci.yml", `dir\ci.yml`, "ci.yml\n"} {
		if err := ValidateDispatch(bad); err == nil {
			t.Errorf("ValidateDispatch(%q) = nil; want an error", bad)
		}
	}
	cfg, err := Parse([]byte("required = [\"build\"]\ndispatch = \"ci.yml\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if p := cfg.Policy(true); p.Dispatch != "ci.yml" || !p.Enabled {
		t.Fatalf("Policy = %+v; want dispatch ci.yml, enabled", p)
	}
}

func TestHasCI(t *testing.T) {
	if HasCI(nil) || HasCI(&registry.Repo{}) {
		t.Fatal("repo with no CI reported CI")
	}
	if HasCI(&registry.Repo{GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "demo", InstallationID: 1}}) {
		t.Fatal("mirror-disabled repo reported CI")
	}
	if !HasCI(&registry.Repo{GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "demo", InstallationID: 1, MirrorEnabled: true}}) {
		t.Fatal("mirrored repo reported no CI")
	}
	if !HasCI(&registry.Repo{CIIntegrations: 1}) {
		t.Fatal("repo with a CI integration reported no CI")
	}
}

func TestLandBlocker(t *testing.T) {
	for state, want := range map[State]string{
		StateFailure:  "checks_failed",
		StatePending:  "checks_pending",
		StateMissing:  "checks_missing",
		StateSuccess:  "",
		StateDisabled: "",
	} {
		if got := LandBlocker(Result{State: state}); got != want {
			t.Errorf("LandBlocker(%s) = %q; want %q", state, got, want)
		}
	}
}
