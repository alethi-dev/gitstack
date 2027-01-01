package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type runResult struct {
	code    int
	out     string
	summary string
	// outputs is what run wrote to GITHUB_OUTPUT.
	outputs string
}

func runWith(t *testing.T, env map[string]string, args ...string) runResult {
	t.Helper()
	summaryPath := filepath.Join(t.TempDir(), "summary.md")
	outputPath := filepath.Join(t.TempDir(), "output")
	getenv := func(k string) string {
		switch k {
		case "GITHUB_STEP_SUMMARY":
			return summaryPath
		case "GITHUB_OUTPUT":
			return outputPath
		}
		return env[k]
	}
	// No test reaches the real site: the health wait answers from
	// env["TEST_HEALTH_ERR"], nil when unset.
	oldWait := waitHealthy
	waitHealthy = func(_ context.Context, w HealthWait) error {
		if w.URL != "https://gitstack.sh" || w.Commit == "" {
			t.Errorf("health wait for %q at %q; want the deployed commit at the production site", w.Commit, w.URL)
		}
		if msg := env["TEST_HEALTH_ERR"]; msg != "" {
			return errors.New(msg)
		}
		return nil
	}
	t.Cleanup(func() { waitHealthy = oldWait })
	// Production's word on the job's own request: env["TEST_PROXY"] before
	// the deploy and env["TEST_PROXY_AFTER"] once it serves, "trusted"
	// when unset. TEST_PROXY_AFTER is a comma list, one verdict per
	// post-deploy call; the last one repeats.
	oldProxy, oldRecheck := checkProxy, proxyRecheck
	proxyRecheck.gap = time.Millisecond
	proxyCalls := 0
	rewrittenRepos = func(context.Context, string) (bool, error) {
		switch env["TEST_REWRITTEN"] {
		case "yes":
			return true, nil
		case "down":
			return false, errors.New("no answer")
		}
		return false, nil
	}
	checkProxy = func(_ context.Context, site, want string) (ProxyVerdict, string) {
		if site != "https://gitstack.sh" {
			t.Errorf("proxy check at %q; want the production site", site)
		}
		proxyCalls++
		answer := env["TEST_PROXY"]
		if proxyCalls == 1 && want != "" {
			t.Errorf("the check before the deploy asked for build %q; want none", want)
		}
		if proxyCalls > 1 {
			if want == "" {
				t.Errorf("post-deploy proxy check %d named no build", proxyCalls-1)
			}
			after := strings.Split(env["TEST_PROXY_AFTER"], ",")
			answer = after[min(proxyCalls-2, len(after)-1)]
		}
		switch answer {
		case "untrusted":
			return ProxyUntrusted, ""
		case "unknown":
			return ProxyUnknown, "production's build predates the report"
		}
		return ProxyTrusted, ""
	}
	t.Cleanup(func() { checkProxy, proxyRecheck = oldProxy, oldRecheck })
	var out bytes.Buffer
	code := run(append(args, "-poll=1ms", "-timeout=5s"), getenv, &out)
	summary, _ := os.ReadFile(summaryPath)
	outputs, _ := os.ReadFile(outputPath)
	t.Logf("exit %d\n%s", code, out.String())
	return runResult{code, out.String(), string(summary), string(outputs)}
}

// fakeCheck stands in for CheckTargetConfig: it records what it was
// asked and answers res, err. A build has a check unless err is
// errNoConfigCheck. When before is set, the check answers only once it
// returns, so a test can hold it until the deployment reaches a status.
type fakeCheck struct {
	mu      sync.Mutex
	targets []string
	vars    map[string]string
	res     ConfigCheck
	err     error
	before  func()
}

func passing() ConfigCheck { return ConfigCheck{Check: configCheckMarker, OK: true} }

func (c *fakeCheck) install(t *testing.T) {
	oldCheck, oldHas := checkTargetConfig, hasConfigCheck
	checkTargetConfig = func(_ context.Context, _ Repo, target string, vars map[string]string) (ConfigCheck, error) {
		c.mu.Lock()
		c.targets, c.vars = append(c.targets, target), vars
		before, res, err := c.before, c.res, c.err
		c.mu.Unlock()
		if before != nil {
			before()
		}
		return res, err
	}
	hasConfigCheck = func(context.Context, Repo, string) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return !errors.Is(c.err, errNoConfigCheck)
	}
	t.Cleanup(func() { checkTargetConfig, hasConfigCheck = oldCheck, oldHas })
}

// checkedTargets is what the check was asked to check so far.
func (c *fakeCheck) checkedTargets() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.targets)
}

func TestRun(t *testing.T) {
	h := newHistory(t)
	fake, rw := newFakeRailway(t)
	fake.vars = map[string]string{"GITSTACK_SECRET_KEY": "the-production-secret", "GITSTACK_STORAGE": "off"}
	check := &fakeCheck{res: passing()}
	check.install(t)
	ghFake := &fakeGitHub{runs: []workflowRun{pushRun(1, h.c2, "success", 1), pushRun(2, h.c3, "success", 1)}}
	gh := newFakeGitHub(t, ghFake)
	env := map[string]string{
		"RAILWAY_TOKEN":          "tok",
		"RAILWAY_PROJECT_ID":     "proj",
		"RAILWAY_ENVIRONMENT_ID": "env",
		"RAILWAY_SERVICE_ID":     "svc",
		"RAILWAY_API_URL":        rw.Endpoint,
		"GITHUB_API_URL":         gh.API,
		"GITHUB_REPOSITORY":      "o/r",
		"GITHUB_TOKEN":           "ghtok",
	}
	without := func(key string) map[string]string {
		m := map[string]string{}
		for k, v := range env {
			if k != key {
				m[k] = v
			}
		}
		return m
	}
	dir := "-dir=" + h.clone

	t.Run("missing token fails loudly", func(t *testing.T) {
		r := runWith(t, without("RAILWAY_TOKEN"), dir)
		if r.code != 1 || !strings.Contains(r.out, "::error::RAILWAY_TOKEN is not set") || !strings.Contains(r.out, "RAILWAY_TOKEN secret") {
			t.Fatalf("want a failing run that says how to add the token, got %+v", r)
		}
	})

	t.Run("missing GitHub token fails", func(t *testing.T) {
		r := runWith(t, without("GITHUB_TOKEN"), dir)
		if r.code != 1 || !strings.Contains(r.out, "GITHUB_TOKEN") {
			t.Fatalf("got %+v", r)
		}
	})

	t.Run("main's tip deploys and waits", func(t *testing.T) {
		fake.prod = h.c2
		fake.statuses["dep-1"] = []string{"BUILDING", "DEPLOYING", "SUCCESS"}
		r := runWith(t, env, dir)
		if r.code != 0 || !strings.Contains(r.out, "deployed "+h.c3) || !strings.Contains(r.summary, "Deployed") {
			t.Fatalf("got %+v", r)
		}
		if len(fake.deployed) != 1 || fake.deployed[0] != h.c3 {
			t.Fatalf("deployed %v, want [%s]", fake.deployed, h.c3)
		}
		if want := "previous=" + h.c2 + "\ndeployed=" + h.c3 + "\n"; r.outputs != want {
			t.Fatalf("step outputs %q, want %q", r.outputs, want)
		}
		if targets := check.checkedTargets(); len(targets) != 1 || targets[0] != h.c3 || check.vars["GITSTACK_SECRET_KEY"] != "the-production-secret" {
			t.Fatalf("checked %v with %d variables", targets, len(check.vars))
		}
		if strings.Contains(r.out, "the-production-secret") {
			t.Fatal("the log carries a variable's value")
		}
	})

	t.Run("an older commit without rollback is refused", func(t *testing.T) {
		fake.prod = h.c3
		r := runWith(t, env, "-sha="+h.c2, dir)
		if r.code != 1 || !strings.Contains(r.out, "::error::refusing to deploy") || !strings.Contains(r.out, "not newer") {
			t.Fatalf("got %+v", r)
		}
		if r.outputs != "" {
			t.Fatalf("a refused deploy set step outputs %q", r.outputs)
		}
		if len(fake.deployed) != 1 {
			t.Fatalf("deployed %v", fake.deployed)
		}
	})

	t.Run("a commit without passing CI is refused, even with rollback", func(t *testing.T) {
		fake.prod = h.c3
		r := runWith(t, env, "-rollback", "-sha="+h.c1, dir)
		if r.code != 1 || !strings.Contains(r.out, "no successful ci run") {
			t.Fatalf("got %+v", r)
		}
		if len(fake.deployed) != 1 {
			t.Fatalf("deployed %v", fake.deployed)
		}
	})

	t.Run("rollback deploys the older commit, and a failure fails the job", func(t *testing.T) {
		fake.prod = h.c3
		fake.statuses["dep-2"] = []string{"BUILDING", "FAILED"}
		r := runWith(t, env, "-rollback", "-sha="+h.c2, dir)
		if r.code != 1 || !strings.Contains(r.out, "FAILED") || !strings.Contains(r.out, "railway.com/project/proj/service/svc") {
			t.Fatalf("got %+v", r)
		}
		if len(fake.deployed) != 2 || fake.deployed[1] != h.c2 {
			t.Fatalf("deployed %v, want %s second", fake.deployed, h.c2)
		}
	})

	t.Run("a token for another environment fails before anything else", func(t *testing.T) {
		fake.tokenEnv = "staging"
		defer func() { fake.tokenEnv = "" }()
		r := runWith(t, env, dir)
		if r.code != 1 || !strings.Contains(r.out, "environment staging") {
			t.Fatalf("got %+v", r)
		}
		if len(fake.deployed) != 2 {
			t.Fatalf("deployed %v", fake.deployed)
		}
	})

	// From here production runs c2 and main's tip c3 is the target.
	deployedBefore := func() int { return len(fake.deployed) }

	// building makes the next deployment build until it is cancelled, and
	// returns its id.
	building := func() string {
		id := fmt.Sprintf("dep-%d", deployedBefore()+1)
		fake.setStatuses(id, "BUILDING")
		return id
	}
	cancelledOnly := func(t *testing.T, id string) {
		t.Helper()
		if got := fake.takeCancelled(); !slices.Equal(got, []string{id}) {
			t.Fatalf("cancelled %v, want [%s]", got, id)
		}
	}

	t.Run("a build that would not start with production's variables is cancelled while Railway builds it", func(t *testing.T) {
		fake.prod = h.c2
		id := building()
		check.res = ConfigCheck{Check: configCheckMarker, Error: "GITSTACK_REDIS_URL: parse redis url: bad scheme"}
		defer func() { check.res = passing() }()
		r := runWith(t, env, dir)
		if r.code != 1 || !strings.Contains(r.out, "::error::refusing to deploy") || !strings.Contains(r.out, "fails its config check with production's variables: GITSTACK_REDIS_URL") ||
			!strings.Contains(r.out, "Cancelled deployment "+id+" while it was BUILDING; production still runs "+h.c2[:12]) ||
			!strings.Contains(r.summary, "Not deployed") {
			t.Fatalf("got %+v", r)
		}
		cancelledOnly(t, id)
	})

	t.Run("a rollback is checked too", func(t *testing.T) {
		fake.prod = h.c3
		id := building()
		check.res = ConfigCheck{Check: configCheckMarker, Error: "GITSTACK_SECRET_KEY is required"}
		defer func() { check.res = passing() }()
		r := runWith(t, env, "-rollback", "-sha="+h.c2, dir)
		if targets := check.checkedTargets(); r.code != 1 || !strings.Contains(r.out, "fails its config check") || targets[len(targets)-1] != h.c2 {
			t.Fatalf("got %+v, checked %v", r, targets)
		}
		cancelledOnly(t, id)
	})

	t.Run("a check that fails once Railway has started the build says how to roll back", func(t *testing.T) {
		fake.prod = h.c2
		id := fmt.Sprintf("dep-%d", deployedBefore()+1)
		fake.setStatuses(id, "BUILDING", "DEPLOYING")
		// The check answers only once the wait has handled DEPLOYING.
		check.before = func() { fake.sawServed(id, "DEPLOYING", true) }
		check.res = ConfigCheck{Check: configCheckMarker, Error: "GITSTACK_SECRET_KEY is required"}
		defer func() { check.res, check.before = passing(), nil }()
		r := runWith(t, env, dir)
		if r.code != 1 || !strings.Contains(r.out, "fails its config check") ||
			!strings.Contains(r.out, "::warning::Railway is starting "+h.c3[:12]+" before its config check finished") ||
			!strings.Contains(r.out, "Deployment "+id+" is already DEPLOYING, so it was not cancelled. Roll back with: mage deploy "+h.c2+" --rollback") {
			t.Fatalf("got %+v", r)
		}
		if got := fake.takeCancelled(); len(got) != 0 {
			t.Fatalf("cancelled %v", got)
		}
	})

	t.Run("a check that fails before Railway is asked deploys nothing", func(t *testing.T) {
		fake.prod = h.c2
		n := deployedBefore()
		check.err = errors.New("go build: syntax error")
		defer func() { check.err = nil }()
		// Run's deploy step can win the race with the check goroutine; a
		// deploy that does start must then be cancelled while building.
		id := building()
		r := runWith(t, env, dir)
		if r.code != 1 || !strings.Contains(r.out, "checking "+h.c3[:12]+"'s settings failed") {
			t.Fatalf("got %+v", r)
		}
		if deployedBefore() != n {
			cancelledOnly(t, id)
		}
	})

	t.Run("a dropped read does not stop the cancel", func(t *testing.T) {
		fake.prod = h.c2
		id := fmt.Sprintf("dep-%d", deployedBefore()+1)
		fake.setStatuses(id, "BUILDING")
		check.before = func() {
			fake.sawServed(id, "BUILDING", false)
			fake.mu.Lock()
			fake.readErrors = 2
			fake.mu.Unlock()
		}
		check.res = ConfigCheck{Check: configCheckMarker, Error: "GITSTACK_SECRET_KEY is required"}
		defer func() { check.res, check.before = passing(), nil }()
		r := runWith(t, env, dir)
		if r.code != 1 || !strings.Contains(r.out, "Cancelled deployment "+id+" while it was BUILDING") {
			t.Fatalf("got %+v", r)
		}
		cancelledOnly(t, id)
	})

	t.Run("a deployment another deploy replaced is not rolled back", func(t *testing.T) {
		fake.prod = h.c2
		id := fmt.Sprintf("dep-%d", deployedBefore()+1)
		fake.setStatuses(id, "BUILDING", "REMOVED")
		check.before = func() { fake.sawServed(id, "REMOVED", false) }
		check.res = ConfigCheck{Check: configCheckMarker, Error: "GITSTACK_SECRET_KEY is required"}
		defer func() { check.res, check.before = passing(), nil }()
		r := runWith(t, env, dir)
		if r.code != 1 || strings.Contains(r.out, "--rollback") ||
			!(strings.Contains(r.out, "another deploy replaced it")) {
			t.Fatalf("got %+v", r)
		}
		if got := fake.takeCancelled(); len(got) != 0 {
			t.Fatalf("cancelled %v", got)
		}
	})

	t.Run("a deployment that comes up waits for its check", func(t *testing.T) {
		fake.prod = h.c2
		id := fmt.Sprintf("dep-%d", deployedBefore()+1)
		fake.setStatuses(id, "BUILDING", "SUCCESS")
		// The check answers only once the wait has read SUCCESS.
		check.before = func() { fake.sawServed(id, "SUCCESS", false) }
		check.res = ConfigCheck{Check: configCheckMarker, Error: "GITSTACK_SECRET_KEY is required"}
		defer func() { check.res, check.before = passing(), nil }()
		r := runWith(t, env, dir)
		if r.code != 1 || !strings.Contains(r.out, "fails its config check") || !strings.Contains(r.out, "is already SUCCESS, so it was not cancelled") ||
			strings.Contains(r.out, "deployed "+h.c3) {
			t.Fatalf("got %+v", r)
		}
	})

	t.Run("a build without the check is refused unless skipped", func(t *testing.T) {
		fake.prod = h.c3
		fake.statuses[fmt.Sprintf("dep-%d", deployedBefore()+1)] = []string{"SUCCESS"}
		n := deployedBefore()
		check.err = errNoConfigCheck
		defer func() { check.err = nil }()
		r := runWith(t, env, "-rollback", "-sha="+h.c2, dir)
		if r.code != 1 || !strings.Contains(r.out, "cannot check its settings") || !strings.Contains(r.out, "skip_config_check") || deployedBefore() != n {
			t.Fatalf("got %+v", r)
		}
		checked := len(check.checkedTargets())
		r = runWith(t, env, "-rollback", "-skip-config-check", "-sha="+h.c2, dir)
		if r.code != 0 || !strings.Contains(r.out, "::warning::the config check was skipped") || deployedBefore() != n+1 || len(check.checkedTargets()) != checked {
			t.Fatalf("skipped: got %+v, deployed %v", r, fake.deployed)
		}
	})

	t.Run("a rollback to a build that cannot find rewritten repos", func(t *testing.T) {
		for _, tt := range []struct {
			name, says string
			args       []string
			code       int
			out        string
		}{
			{"refused", "yes", nil, 1, "::error::refusing to deploy: " + h.c2[:7]},
			{"skipped", "yes", []string{"-skip-config-check"}, 0, "are not found until a newer build is deployed"},
			{"production is down", "down", nil, 0, "production could not say whether a repo had one (no answer)"},
			{"nothing rewritten", "", nil, 0, ""},
		} {
			fake.prod = h.c3
			n := deployedBefore()
			fake.statuses[fmt.Sprintf("dep-%d", n+1)] = []string{"SUCCESS"}
			e := maps.Clone(env)
			e["TEST_REWRITTEN"] = tt.says
			r := runWith(t, e, append(tt.args, "-rollback", "-sha="+h.c2, dir)...)
			if r.code != tt.code || !strings.Contains(r.out, tt.out) || deployedBefore() != n+1-tt.code {
				t.Errorf("%s: got %+v", tt.name, r)
			}
			if tt.out == "" && strings.Contains(r.out, "history rewrites") {
				t.Errorf("%s: says %s", tt.name, r.out)
			}
		}
	})

	t.Run("a failed check never prints a value", func(t *testing.T) {
		fake.prod = h.c2
		n := deployedBefore()
		id := building()
		check.err = errors.New("go build: the-production-secret leaked")
		defer func() { check.err = nil }()
		r := runWith(t, env, dir)
		if r.code != 1 || strings.Contains(r.out+r.summary, "the-production-secret") || !strings.Contains(r.out, "<GITSTACK_SECRET_KEY> leaked") || deployedBefore() != n+1 {
			t.Fatalf("got %+v", r)
		}
		cancelledOnly(t, id)
	})

	t.Run("variables Railway will not give refuse the deploy", func(t *testing.T) {
		fake.prod = h.c2
		n := deployedBefore()
		fake.varsErr = "Not Authorized"
		defer func() { fake.varsErr = "" }()
		r := runWith(t, env, dir)
		if r.code != 1 || !strings.Contains(r.out, "reading the service's variables") || deployedBefore() != n {
			t.Fatalf("got %+v", r)
		}
	})

	t.Run("a database error is refused and named", func(t *testing.T) {
		fake.prod = h.c2
		n := deployedBefore()
		res := ConfigCheck{Check: configCheckMarker,
			Error: "the server would start, but answer 503 to every request: GITSTACK_DATABASE_URL is not a postgres:// URL"}
		id := building()
		check.res = res
		defer func() { check.res = passing() }()
		r := runWith(t, env, dir)
		if r.code != 1 || !strings.Contains(r.out, "fails its config check with production's variables: the server would start, but answer 503 to every request") ||
			strings.Contains(r.out, "would not start") || deployedBefore() != n+1 {
			t.Fatalf("got %+v", r)
		}
		cancelledOnly(t, id)
	})

	t.Run("a storage error warns and deploys", func(t *testing.T) {
		fake.prod = h.c2
		fake.statuses[fmt.Sprintf("dep-%d", deployedBefore()+1)] = []string{"SUCCESS"}
		n := deployedBefore()
		res := passing()
		res.Storage = &CheckStorage{Error: "GITSTACK_OBJSTORE is not set"}
		check.res = res
		defer func() { check.res = passing() }()
		r := runWith(t, env, dir)
		if r.code != 0 || !strings.Contains(r.out, "::warning::the storage settings have an error: GITSTACK_OBJSTORE") || deployedBefore() != n+1 {
			t.Fatalf("got %+v", r)
		}
	})

	t.Run("trusted proxies unset warns and deploys", func(t *testing.T) {
		fake.prod = h.c2
		fake.statuses[fmt.Sprintf("dep-%d", deployedBefore()+1)] = []string{"SUCCESS"}
		n := deployedBefore()
		res := passing()
		res.ClientIP = &CheckClientIP{Warning: "GITSTACK_TRUSTED_PROXIES is not set, so client IPs can be spoofed"}
		check.res = res
		defer func() { check.res = passing() }()
		r := runWith(t, env, dir)
		if r.code != 0 || !strings.Contains(r.out, "::warning::GITSTACK_TRUSTED_PROXIES is not set") || deployedBefore() != n+1 {
			t.Fatalf("got %+v", r)
		}
	})

	t.Run("the Cloudflare origin secret is counted, never shown", func(t *testing.T) {
		fake.prod = h.c2
		fake.statuses[fmt.Sprintf("dep-%d", deployedBefore()+1)] = []string{"SUCCESS"}
		n := deployedBefore()
		res := passing()
		two := 2
		res.ClientIP = &CheckClientIP{CloudflareOriginSecret: &two}
		check.res = res
		defer func() { check.res = passing() }()
		r := runWith(t, env, dir)
		if r.code != 0 || !strings.Contains(r.out, "client ip: Cloudflare origin secret values: 2") || deployedBefore() != n+1 {
			t.Fatalf("got %+v", r)
		}
	})

	with := func(kv ...string) map[string]string {
		m := map[string]string{}
		for k, v := range env {
			m[k] = v
		}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}

	t.Run("production that does not trust the job's request through Cloudflare refuses the deploy", func(t *testing.T) {
		fake.prod = h.c2
		n := deployedBefore()
		r := runWith(t, with("TEST_PROXY", "untrusted"), dir)
		if r.code != 1 || !strings.Contains(r.out, "::error::refusing to deploy: production at https://gitstack.sh did not trust") ||
			!strings.Contains(r.out, "GITSTACK_CLOUDFLARE_ORIGIN_SECRET") || !strings.Contains(r.out, "GITSTACK_TRUSTED_PROXIES") ||
			!strings.Contains(r.out, "skip_config_check") || deployedBefore() != n {
			t.Fatalf("got %+v", r)
		}
	})

	t.Run("skip_config_check deploys over an untrusted production, warning", func(t *testing.T) {
		fake.prod = h.c2
		fake.statuses[fmt.Sprintf("dep-%d", deployedBefore()+1)] = []string{"SUCCESS"}
		n := deployedBefore()
		r := runWith(t, with("TEST_PROXY", "untrusted"), "-skip-config-check", dir)
		if r.code != 0 || !strings.Contains(r.out, "::warning::") || deployedBefore() != n+1 {
			t.Fatalf("got %+v", r)
		}
	})

	t.Run("a rollback over an untrusted production warns and deploys", func(t *testing.T) {
		fake.prod = h.c3
		fake.statuses[fmt.Sprintf("dep-%d", deployedBefore()+1)] = []string{"SUCCESS"}
		n := deployedBefore()
		r := runWith(t, with("TEST_PROXY", "untrusted", "TEST_PROXY_AFTER", "untrusted"), "-rollback", "-sha="+h.c2, dir)
		if r.code != 0 || !strings.Contains(r.out, "::warning::production at https://gitstack.sh did not trust") || deployedBefore() != n+1 {
			t.Fatalf("got %+v", r)
		}
	})

	t.Run("production from before the report warns and deploys, then the new build is checked", func(t *testing.T) {
		fake.prod = h.c2
		fake.statuses[fmt.Sprintf("dep-%d", deployedBefore()+1)] = []string{"SUCCESS"}
		n := deployedBefore()
		r := runWith(t, with("TEST_PROXY", "unknown"), dir)
		if r.code != 0 || !strings.Contains(r.out, "::warning::could not tell whether production trusts") ||
			!strings.Contains(r.out, "predates") || deployedBefore() != n+1 {
			t.Fatalf("got %+v", r)
		}
	})

	t.Run("a new build that does not trust the job's request fails the job, naming the fix", func(t *testing.T) {
		fake.prod = h.c2
		fake.statuses[fmt.Sprintf("dep-%d", deployedBefore()+1)] = []string{"SUCCESS"}
		r := runWith(t, with("TEST_PROXY", "unknown", "TEST_PROXY_AFTER", "untrusted"), dir)
		if r.code != 1 || !strings.Contains(r.out, "::error::deployed "+h.c3[:12]+" and it serves, but it did not trust") ||
			!strings.Contains(r.out, "GITSTACK_CLOUDFLARE_ORIGIN_SECRET") {
			t.Fatalf("got %+v", r)
		}
	})

	t.Run("a new build that never says whether it trusts the job's request fails the job", func(t *testing.T) {
		fake.prod = h.c2
		fake.statuses[fmt.Sprintf("dep-%d", deployedBefore()+1)] = []string{"SUCCESS"}
		r := runWith(t, with("TEST_PROXY", "unknown", "TEST_PROXY_AFTER", "unknown"), dir)
		if r.code != 1 || !strings.Contains(r.out, "::error::deployed") || !strings.Contains(r.out, "never said") {
			t.Fatalf("got %+v", r)
		}
	})

	t.Run("a blip after the deploy is asked again", func(t *testing.T) {
		fake.prod = h.c2
		fake.statuses[fmt.Sprintf("dep-%d", deployedBefore()+1)] = []string{"SUCCESS"}
		r := runWith(t, with("TEST_PROXY_AFTER", "unknown,trusted"), dir)
		if r.code != 0 {
			t.Fatalf("got %+v", r)
		}
	})

	t.Run("a rollback whose build cannot say only warns", func(t *testing.T) {
		fake.prod = h.c3
		fake.statuses[fmt.Sprintf("dep-%d", deployedBefore()+1)] = []string{"SUCCESS"}
		r := runWith(t, with("TEST_PROXY_AFTER", "unknown"), "-rollback", "-sha="+h.c2, dir)
		if r.code != 0 || !regexp.MustCompile(`::warning::[^\n]*never said`).MatchString(r.out) {
			t.Fatalf("got %+v", r)
		}
	})

	t.Run("a deployment Railway calls up but the site does not serve fails the job", func(t *testing.T) {
		fake.prod = h.c2
		fake.statuses[fmt.Sprintf("dep-%d", deployedBefore()+1)] = []string{"SUCCESS"}
		stuck := map[string]string{"TEST_HEALTH_ERR": `the server is up but its database is not ready: waiting on "database"`}
		for k, v := range env {
			stuck[k] = v
		}
		r := runWith(t, stuck, dir)
		if r.code != 1 || !strings.Contains(r.out, `::error::deployed `+h.c3[:12]+`, but the site is not serving it`) ||
			!strings.Contains(r.out, `waiting on "database"`) || !strings.Contains(r.summary, "Not deployed") {
			t.Fatalf("got %+v", r)
		}
	})
}
