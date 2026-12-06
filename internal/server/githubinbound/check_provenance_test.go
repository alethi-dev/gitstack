package githubinbound

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// checkRunPayload is a check_run delivery for commit abc123 in repo 4242
// by a third-party CI app, its check suite's fields spliced in as suite (a
// JSON object body, "" for no check_suite at all).
func checkRunPayload(suite string) string {
	return checkRunPayloadBy("some-ci", suite)
}

// checkRunPayloadBy is checkRunPayload by the app whose slug is app.
func checkRunPayloadBy(app, suite string) string {
	cs := ""
	if suite != "" {
		cs = `,"check_suite":{` + suite + `}`
	}
	return `{"action":"completed","check_run":{"id":5,"name":"build","head_sha":"abc123","status":"completed",
		"conclusion":"success","html_url":"https://github.com/acme/site/runs/5","app":{"slug":"` + app + `"}` + cs + `},
		"repository":{"id":4242,"name":"site","owner":{"login":"acme"}}}`
}

// forkActionsSuite is the check suite GitHub sends for a fork's pull
// request workflow run: the fork's branch name and no pull requests.
const forkActionsSuite = `"id":200,"head_branch":"ivan/normalize-tmp","pull_requests":[]`

// Another app's check run counts as the repo's own only when its check
// suite runs on a branch of the repo: one with no head branch, one whose
// suite names a pull request whose head lives in another repo, or one with
// no suite at all is from a fork. A GitHub Actions run's suite can't say
// (a fork's carries the fork's branch name and no pull requests), so the
// parse leaves it to the workflow run lookup: it records the suite and
// marks nothing.
func TestParseCheckRunEventFromFork(t *testing.T) {
	repoID, ck, err := parseCheckRunEvent([]byte(checkRunPayloadBy("github-actions", forkActionsSuite)))
	if err != nil {
		t.Fatal(err)
	}
	if repoID != 4242 || ck.ActionsSuiteID != 200 {
		t.Fatalf("a fork's Actions run parsed %d %+v; want suite 200 left to the lookup", repoID, ck)
	}
	for name, tc := range map[string]struct {
		suite string
		fork  bool
	}{
		"push to a branch":            {`"head_branch":"main","pull_requests":[]`, false},
		"gitstack ci branch":          {`"head_branch":"gitstack/ci/R12","pull_requests":[]`, false},
		"same-repo pull request":      {`"head_branch":"feat","pull_requests":[{"number":3,"head":{"ref":"feat","repo":{"id":4242}},"base":{"ref":"main","repo":{"id":4242}}}]`, false},
		"no head branch":              {`"head_branch":null,"pull_requests":[]`, true},
		"empty head branch":           {`"head_branch":"","pull_requests":[]`, true},
		"pull request from elsewhere": {`"head_branch":"main","pull_requests":[{"number":3,"head":{"ref":"main","repo":{"id":999}},"base":{"ref":"main","repo":{"id":4242}}}]`, true},
		"no check suite":              {"", true},
	} {
		t.Run(name, func(t *testing.T) {
			repoID, ck, err := parseCheckRunEvent([]byte(checkRunPayload(tc.suite)))
			if err != nil {
				t.Fatal(err)
			}
			if repoID != 4242 || ck.CommitSHA != "abc123" || ck.CheckName != "build" {
				t.Fatalf("parsed %d %+v", repoID, ck)
			}
			if ck.FromFork != tc.fork {
				t.Fatalf("FromFork = %v; want %v", ck.FromFork, tc.fork)
			}
		})
	}
}

// The receiver asks the workflow run lookup about a GitHub Actions run
// and stores what it answers; with no lookup wired, the run is a fork's.
func TestReceiverActionsRunProvenance(t *testing.T) {
	resolve := func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true }
	for name, tc := range map[string]struct {
		hook func(ctx context.Context, ns, name, sha string, suiteID int64) (bool, bool)
		fork bool
	}{
		"hook answers fork": {func(_ context.Context, ns, name, sha string, suiteID int64) (bool, bool) {
			if ns != "acme" || name != "site" || sha != "abc123" || suiteID != 200 {
				t.Errorf("lookup of %s/%s %s suite %d; want acme/site abc123 suite 200", ns, name, sha, suiteID)
			}
			return true, true
		}, true},
		"hook answers own": {func(context.Context, string, string, string, int64) (bool, bool) { return false, true }, false},
		"no hook":          {nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			store := &capturingCheckStore{}
			r := NewReceiver("secret", store, resolve)
			if tc.hook != nil {
				r.WithActionsProvenance(tc.hook)
			}
			if status, err := r.Process(context.Background(), "check_run", []byte(checkRunPayloadBy("github-actions", forkActionsSuite))); status != 200 || err != nil {
				t.Fatalf("process = %d %v", status, err)
			}
			if len(store.got) != 1 || store.got[0].FromFork != tc.fork {
				t.Fatalf("stored %+v; want one check with FromFork %v", store.got, tc.fork)
			}
		})
	}
}

// A run whose suite GitHub doesn't list yet is stored as a fork's, then
// read again after a short wait, off the delivery: once the lookup knows
// the suite, the run is stored as the repo's own and handed to the check
// request callback. A lookup that never answers stops after the last
// retry.
func TestReceiverReadsAnUnlistedActionsRunAgain(t *testing.T) {
	old := actionsLookupRetries
	actionsLookupRetries = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond}
	t.Cleanup(func() { actionsLookupRetries = old })
	resolve := func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true }
	for name, tc := range map[string]struct {
		listedAfter int32 // lookups that find no run before GitHub lists it; 0 = never
		want        []bool
	}{
		"listed on the second read": {1, []bool{true, false}},
		"never listed":              {0, []bool{true, true, true}},
	} {
		t.Run(name, func(t *testing.T) {
			var lookups atomic.Int32
			store := &capturingCheckStore{}
			r := NewReceiver("secret", store, resolve)
			r.WithActionsProvenance(func(context.Context, string, string, string, int64) (bool, bool) {
				if n := lookups.Add(1); tc.listedAfter > 0 && n > tc.listedAfter {
					return false, true
				}
				return true, false
			})
			var handed []bool
			var mu sync.Mutex
			r.WithActionsCheck(func(_ context.Context, _, _ string, ck Check) {
				mu.Lock()
				defer mu.Unlock()
				handed = append(handed, ck.FromFork)
			})
			if status, err := r.Process(context.Background(), "check_run", []byte(checkRunPayloadBy("github-actions", forkActionsSuite))); status != 200 || err != nil {
				t.Fatalf("process = %d %v", status, err)
			}
			deadline := time.Now().Add(5 * time.Second)
			for store.count() < len(tc.want) && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			time.Sleep(50 * time.Millisecond) // no read past the last retry
			got := store.forks()
			if len(got) != len(tc.want) {
				t.Fatalf("stored fork marks %v; want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("stored fork marks %v; want %v", got, tc.want)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if len(handed) != len(tc.want) || handed[len(handed)-1] != tc.want[len(tc.want)-1] {
				t.Fatalf("handed to the check callback %v; want %v", handed, tc.want)
			}
		})
	}
}

// capturingCheckStore keeps every check written.
type capturingCheckStore struct {
	Store
	mu  sync.Mutex
	got []Check
}

func (c *capturingCheckStore) UpsertCheck(_ context.Context, ck Check) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, ck)
	return nil
}

func (c *capturingCheckStore) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.got)
}

// forks is the fork mark of each check written, in order.
func (c *capturingCheckStore) forks() []bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]bool, len(c.got))
	for i, ck := range c.got {
		out[i] = ck.FromFork
	}
	return out
}

// A commit status carries no provenance; it is never marked from a fork.
func TestParseStatusEventNotFromFork(t *testing.T) {
	_, ck, err := parseStatusEvent([]byte(`{"id":1,"sha":"abc123","context":"ci","state":"success","repository":{"id":4242}}`))
	if err != nil || ck.FromFork {
		t.Fatalf("status = %+v, %v; want not from a fork", ck, err)
	}
}
