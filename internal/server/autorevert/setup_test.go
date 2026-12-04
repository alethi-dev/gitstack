package autorevert

import "testing"

// steps builds a job's steps from "<conclusion> <name>" pairs.
func steps(pairs ...string) []Step {
	out := make([]Step, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, Step{Number: i/2 + 1, Conclusion: pairs[i], Name: pairs[i+1]})
	}
	return out
}

func TestStepsComplete(t *testing.T) {
	if !StepsComplete(steps("success", "Set up job", "failure", "Go tests")) || !StepsComplete(nil) {
		t.Fatal("finished steps read incomplete")
	}
	if StepsComplete(steps("success", "Set up job", "", "Go tests")) {
		t.Fatal("a step with no conclusion yet read complete")
	}
}

func TestFailedInSetup(t *testing.T) {
	for _, tt := range []struct {
		name  string
		steps []Step
		want  bool
	}{
		// build-and-test as ci.yml runs it now, with the sqlc download failing
		// and nothing after it run.
		{"the sqlc install failed, nothing ran", steps(
			"success", "Set up job", "success", "Set up runner", "success", "Initialize containers",
			"success", "Run actions/checkout@v6", "success", "Setup: Scope", "success", "Run actions/setup-go@v6",
			"success", "Run actions/cache@v6", "skipped", "Changelog entries",
			"success", "Run actions/setup-node@v7", "success", "Run oven-sh/setup-bun@v2",
			"success", "Run actions/cache@v6", "failure", "Setup: sqlc", "skipped", "Build", "skipped", "Go tests",
			"skipped", "Post Run actions/cache@v6", "success", "Post Run actions/checkout@v6",
			"success", "Complete job"), true},
		{"no steps: the job never got a runner", []Step{}, true},
		{"the install step named as setup", steps("success", "Run actions/checkout@v6", "failure", "Setup: sqlc", "skipped", "Go tests"), true},
		{"a setup action cut off by its timeout", steps("success", "Run actions/checkout@v6", "cancelled", "Run actions/setup-node@v7", "skipped", "UI unit tests"), true},
		{"service containers did not start", steps("success", "Set up job", "failure", "Initialize containers"), true},
		{"saving the cache after the tests passed", steps("success", "Go tests", "failure", "Post Run actions/cache@v6"), true},
		{"a cache restore", steps("failure", "Run actions/cache/restore@v6"), true},

		{"the tests failed", steps("success", "Run actions/setup-go@v6", "failure", "Go tests"), false},
		{"golangci-lint is an action, but it is the linter", steps("success", "Run actions/setup-go@v6", "failure", "Run golangci/golangci-lint-action@v8"), false},
		// A stale lockfile fails it, but only a land that changes
		// package.json or bun.lock makes one, and that land's setup
		// failures count as real (cisetup.Reads).
		{"bun install, named as setup", steps("success", "Run oven-sh/setup-bun@v2", "failure", "Setup: UI install"), true},
		{"an unmarked run step", steps("success", "Run oven-sh/setup-bun@v2", "failure", "UI install"), false},
		{"setup failed and a test failed", steps("failure", "Run golangci/golangci-lint-action@v8", "failure", "Run actions/setup-node@v7"), false},
		{"setup failed after a real failure", steps("failure", "Go tests", "failure", "Run actions/setup-node@v7"), false},
		{"a test cut off by the job's timeout", steps("success", "Run actions/setup-go@v6", "cancelled", "Go tests"), false},
		{"no step failed (the job failed some other way)", steps("success", "Set up job", "success", "Go tests"), false},
		// Owners not on the list: setup-sqlc was the 2026-10-19 failure, but
		// any owner can name an action setup-*.
		{"a setup-* action of another owner", steps("failure", "Run sqlc-dev/setup-sqlc@v5"), false},
		{"a setup-* action of an unknown owner", steps("failure", "Run someone/setup-everything@v1"), false},
		{"a named uses: step", steps("failure", "Set up Go"), false},
		{"an unnamed run: step that mentions an action", steps("failure", "Run npx foo/setup-x@1 && go test ./..."), false},
		{"an unnamed run: step running checkout's name", steps("failure", "Run actions/checkout@v6 && go test"), false},
		{"a local action", steps("failure", "Run ./.github/actions/setup-env@main"), false},
		{"a run step that only sounds like setup", steps("failure", "Set up database and run tests"), false},
		{"a named step's post is not trusted", steps("failure", "Post Go tests"), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := FailedInSetup(tt.steps); got != tt.want {
				t.Fatalf("FailedInSetup = %v; want %v", got, tt.want)
			}
		})
	}
}
