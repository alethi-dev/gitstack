package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// tokenHelp is what a missing token prints.
const tokenHelp = `RAILWAY_TOKEN is not set, so production cannot be deployed.
Create a Railway project token for the production environment (the
project's Settings, then Tokens) and store it as the RAILWAY_TOKEN secret
of this repository's "gitstack / production" GitHub environment.`

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout))
}

func run(args []string, getenv func(string) string, stdout io.Writer) int {
	fs := flag.NewFlagSet("proddeploy", flag.ContinueOnError)
	sha := fs.String("sha", "", "commit to deploy; empty means main's tip")
	rollback := fs.Bool("rollback", false, "deploy even if the commit is not newer than production's")
	dir := fs.String("dir", ".", "git clone to read history from")
	timeout := fs.Duration("timeout", 25*time.Minute, "how long to wait for the deployment to come up")
	poll := fs.Duration("poll", 10*time.Second, "how often to read the deployment's status")
	ciTimeout := fs.Duration("ci-timeout", 30*time.Minute, "how long to wait for the commit's ci run on main when it is still running")
	skipCheck := fs.Bool("skip-config-check", false, "deploy without checking that the build starts with production's variables, and over a production that does not trust its proxy")
	siteURL := fs.String("site", "https://gitstack.sh", "the site whose health check must answer from the deployed build with its database ready")
	readyTimeout := fs.Duration("ready-timeout", 3*time.Minute, "how long to wait, once Railway reports the deployment up, for the site to serve it with its database ready")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	// The config check and the deployment wait log from goroutines of
	// their own.
	var logMu sync.Mutex
	logf := func(format string, a ...any) {
		logMu.Lock()
		defer logMu.Unlock()
		fmt.Fprintf(stdout, format+"\n", a...)
	}
	fail := func(format string, a ...any) int {
		msg := fmt.Sprintf(format, a...)
		logMu.Lock()
		defer logMu.Unlock()
		// ::error:: puts the message on the run's summary page.
		for _, line := range strings.Split(msg, "\n") {
			fmt.Fprintf(stdout, "::error::%s\n", line)
		}
		summary(getenv, "Not deployed: "+msg)
		return 1
	}

	token := getenv("RAILWAY_TOKEN")
	if strings.TrimSpace(token) == "" {
		return fail("%s", tokenHelp)
	}
	rw := &Railway{
		Endpoint:      railwayEndpoint,
		Token:         token,
		ProjectID:     getenv("RAILWAY_PROJECT_ID"),
		EnvironmentID: getenv("RAILWAY_ENVIRONMENT_ID"),
		ServiceID:     getenv("RAILWAY_SERVICE_ID"),
	}
	if endpoint := getenv("RAILWAY_API_URL"); endpoint != "" {
		rw.Endpoint = endpoint
	}
	if rw.ProjectID == "" || rw.EnvironmentID == "" || rw.ServiceID == "" {
		return fail("RAILWAY_PROJECT_ID, RAILWAY_ENVIRONMENT_ID and RAILWAY_SERVICE_ID must all be set")
	}
	gh := &GitHub{API: getenv("GITHUB_API_URL"), Repo: getenv("GITHUB_REPOSITORY"), Token: getenv("GITHUB_TOKEN")}
	if gh.API == "" {
		gh.API = "https://api.github.com"
	}
	if gh.Repo == "" || gh.Token == "" {
		return fail("GITHUB_REPOSITORY and GITHUB_TOKEN (with actions: read) must be set, to check the commit's CI")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := rw.CheckToken(ctx); err != nil {
		return fail("%v. Make a new Railway project token for the production environment (the project's Settings, then Tokens) and store it as the RAILWAY_TOKEN secret of the \"gitstack / production\" GitHub environment.", err)
	}
	repo := Repo{Dir: *dir, Remote: "origin", Branch: "main"}
	ciPassed := func(ctx context.Context, sha string) (bool, error) {
		return WaitForCI(ctx, gh.CIStatus, sha, CIWait{Timeout: *ciTimeout, Poll: 30 * time.Second, Log: logf})
	}
	f, err := Gather(ctx, repo, rw.ProductionCommit, ciPassed, strings.TrimSpace(*sha), *rollback)
	if err != nil {
		return fail("%v", err)
	}
	for _, sha := range f.Passed {
		logf("main moved past %s before its ci passed (a land cancels the previous tip's run), so this deploys the newer tip", short(sha))
	}
	logf("target %s, main's tip %s, production %s", f.Target, f.MainTip, orUnknown(f.Prod))

	d := Decide(f)
	if !d.Deploy {
		return fail("refusing to deploy: %s", d.Reason)
	}
	// A build from before history rewrites cannot find a repo that had one.
	// It would answer "not found" for each, so production says first
	// whether it has any. A site that is down cannot say, which is often
	// why someone rolls back: that only warns.
	if !KnowsRewrites(ctx, repo, f.Target) {
		switch any, err := rewrittenRepos(ctx, *siteURL); {
		case err != nil:
			logf("::warning::%s is from before history rewrites, and production could not say whether a repo had one (%v); each that did will be not found until a newer build is deployed", short(f.Target), err)
		case any && !*skipCheck:
			return fail("refusing to deploy: %s is from before history rewrites, and repos on production had their history rewritten (gsadmin storage doctor lists them). They would be not found until a newer build is deployed; nothing would be lost. Pick a newer commit, or run again with skip_config_check to deploy anyway", short(f.Target))
		case any:
			logf("::warning::%s is from before history rewrites; the repos that had one are not found until a newer build is deployed", short(f.Target))
		}
	}
	// Production's own word on the proxy settings, asked through the site
	// (Cloudflare): a server that does not trust its proxy sees every
	// visitor at the proxy's address. The settings are production's, not
	// the build's, so a deploy cannot fix them; it refuses, unless the
	// config check is skipped or this is a rollback, which only warn.
	switch v, reason := checkProxy(ctx, *siteURL, ""); v {
	case ProxyUntrusted:
		msg := fmt.Sprintf("production at %s did not trust this job's request: %s", *siteURL, proxyFix)
		if !*skipCheck && !*rollback {
			return fail("refusing to deploy: %s. Then deploy again, or run again with skip_config_check to deploy anyway", msg)
		}
		logf("::warning::%s", msg)
	case ProxyUnknown:
		logf("::warning::could not tell whether production trusts its proxy (%s); the deployed build is checked once it serves", reason)
	default:
		logf("production at %s trusts its proxy: this job's request reached it with the Cloudflare origin secret or from a listed proxy", *siteURL)
	}
	// The config check builds the target's gitstack-server, which takes
	// as long as Railway's own build, so it runs while Railway builds. A
	// failed check cancels the deployment before it goes live; what can
	// fail without building (the variables, a build with no check) fails
	// here, before Railway is asked for anything.
	var pending <-chan checkOutcome
	var vars map[string]string
	if *skipCheck {
		logf("::warning::the config check was skipped (skip_config_check): nothing checked that %s starts with production's variables", short(f.Target))
	} else {
		var code int
		var ok bool
		if vars, code, ok = readCheckVars(ctx, rw, repo, f.Target, fail); !ok {
			return code
		}
		logf("checking that %s starts with production's %d variables (building its gitstack-server and running check-config, while Railway builds)", short(f.Target), len(vars))
		out := make(chan checkOutcome, 1)
		go func() {
			res, err := checkTargetConfig(ctx, repo, f.Target, vars)
			out <- checkOutcome{res, err}
		}()
		pending = out
	}
	// A check that already failed (a build that does not compile fails in
	// seconds) refuses before Railway is asked for anything.
	select {
	case o := <-pending:
		pending = nil
		if refusal := judgeCheck(o, f.Target, vars, logf); refusal != "" {
			return fail("%s", refusal)
		}
	default:
	}
	logf("deploying: %s", d.Reason)

	id, err := rw.Deploy(ctx, f.Target)
	if err != nil {
		return fail("Railway refused the deploy of %s: %v", f.Target, err)
	}
	logf("deployment %s started; waiting up to %s for it to come up", id, *timeout)
	var checked atomic.Bool
	checked.Store(pending == nil)
	waitCtx, stopWait := context.WithCancel(ctx)
	var waiting sync.WaitGroup
	// Every return stops the wait and lets it finish, so nothing logs
	// after run returns.
	defer waiting.Wait()
	defer stopWait()
	waited := make(chan error, 1)
	waiting.Add(1)
	go func() {
		defer waiting.Done()
		// Railway can go from BUILDING to SUCCESS between two reads (a
		// rebuild of a commit it has built is seconds), so any status past
		// the build counts, once.
		warned := false
		waited <- rw.WaitFor(waitCtx, id, Wait{Timeout: *timeout, Poll: *poll, Log: logf, OnStatus: func(status string) {
			if !warned && (status == "DEPLOYING" || status == statusSuccess) && !checked.Load() {
				warned = true
				logf("::warning::Railway is starting %s before its config check finished, so a failed check can no longer stop it", short(f.Target))
			}
		}})
	}()
	for pending != nil || waited != nil {
		select {
		case o := <-pending:
			pending = nil
			checked.Store(true)
			if refusal := judgeCheck(o, f.Target, vars, logf); refusal != "" {
				stopWait()
				return fail("%s", cancelRefused(ctx, rw, id, f, refusal, *poll))
			}
		case err := <-waited:
			waited = nil
			// The job was stopped while the check still ran: the build
			// must not go live unchecked.
			if err != nil && pending != nil && ctx.Err() != nil {
				return fail("%s", cancelRefused(ctx, rw, id, f,
					fmt.Sprintf("stopped before %s's config check finished: %v", short(f.Target), err), *poll))
			}
			if err != nil {
				return fail("deploy of %s failed: %v. Build and deploy logs: %s", short(f.Target), err, rw.deploymentURL(id))
			}
		}
	}
	// Railway calls the deployment up once its health check passes, which
	// it does while the server's ready gate is closed and every other
	// request gets a 503. The deploy is done when the site serves the
	// build with its database ready.
	logf("deployment %s is up; waiting up to %s for %s to serve %s with its database ready", id, *readyTimeout, *siteURL, short(f.Target))
	if err := waitHealthy(ctx, HealthWait{URL: *siteURL, Commit: f.Target, Timeout: *readyTimeout, Poll: 5 * time.Second, Log: logf}); err != nil {
		return fail("deployed %s, but the site is not serving it: %v. The server log says why (railway logs); roll back with mage deploy --rollback if it does not recover", short(f.Target), err)
	}
	// The deployed build's own word, now that it serves: a production the
	// check before could not ask (a build from before the report), or a
	// build that no longer trusts the proxy production's settings name,
	// fails the job here, and so does a build that never answers. The
	// answer counts only from the deployed build, and it is asked a few
	// times, so a blip or an old replica still answering is asked again.
	// Skipped checks and rollbacks only warn.
	v, reason := ProxyUnknown, ""
	for try := 0; try < proxyRecheck.tries && v == ProxyUnknown; try++ {
		if try > 0 {
			select {
			case <-ctx.Done():
				return fail("stopped while asking %s whether it trusts this job's request: %v", short(f.Target), ctx.Err())
			case <-time.After(proxyRecheck.gap):
			}
		}
		v, reason = checkProxy(ctx, *siteURL, f.Target)
	}
	switch v {
	case ProxyUntrusted:
		msg := fmt.Sprintf("deployed %s and it serves, but it did not trust this job's request: %s. The server keeps working meanwhile (cookies stay Secure, rate limits key on the address Railway's edge reports) and warns in Admin > Overview", short(f.Target), proxyFix)
		if !*skipCheck && !*rollback {
			return fail("%s", msg)
		}
		logf("::warning::%s", msg)
	case ProxyUnknown:
		msg := fmt.Sprintf("deployed %s and it serves, but it never said whether it trusts this job's request (%s), so production's proxy settings are unchecked; check Admin > Server > Client IP shows \"Origin secret matched: yes\"", short(f.Target), reason)
		if !*skipCheck && !*rollback {
			return fail("%s", msg)
		}
		logf("::warning::%s", msg)
	default:
		logf("%s trusts its proxy: this job's request reached it with the Cloudflare origin secret or from a listed proxy", short(f.Target))
	}
	logf("deployed %s", f.Target)
	summary(getenv, fmt.Sprintf("Deployed %s (%s)", f.Target, d.Reason))
	// For the step after, which announces the changelog entries this
	// deploy put on the site (cmd/announce deploy): the commit production
	// ran before, when this clone has it, and the one it runs now.
	if f.ProdInRepo {
		output(getenv, "previous", f.Prod)
	}
	output(getenv, "deployed", f.Target)
	return 0
}

// waitHealthy is WaitHealthy; tests replace it, so none reaches the site.
var waitHealthy = WaitHealthy

// checkTargetConfig is CheckTargetConfig; tests replace it.
var checkTargetConfig = CheckTargetConfig

// hasConfigCheck is HasConfigCheck; tests replace it.
var hasConfigCheck = HasConfigCheck

// checkOutcome is what CheckTargetConfig returned.
type checkOutcome struct {
	res ConfigCheck
	err error
}

// readCheckVars reads the service's variables for the config check and
// refuses a target that has no check, before anything is built or
// deployed. A rollback is checked too: an old build meets today's
// variables. ok is false when the deploy must stop, with code the exit
// code.
func readCheckVars(ctx context.Context, rw *Railway, repo Repo, target string, fail func(string, ...any) int) (vars map[string]string, code int, ok bool) {
	vars, err := rw.Variables(ctx)
	if err != nil {
		return nil, fail("reading the service's variables from Railway, to check that %s starts with them: %v. "+
			"Deploy without the check only if you are sure of them: run again with skip_config_check", short(target), err), false
	}
	if !hasConfigCheck(ctx, repo, target) {
		return nil, fail("refusing to deploy: %s cannot check its settings: %v. Run again with skip_config_check to deploy it unchecked", short(target), errNoConfigCheck), false
	}
	return vars, 0, true
}

// judgeCheck reads the config check's outcome: the target build's own
// startup config check with the service's variables (CheckTargetConfig).
// The variables stay in this process; only the check's redacted
// messages reach the log. It returns why the deploy must stop, or "" when
// the check passed, after logging its warnings.
func judgeCheck(o checkOutcome, target string, vars map[string]string, logf func(string, ...any)) string {
	res, err := o.res, o.err
	switch {
	case errors.Is(err, errNoConfigCheck):
		return fmt.Sprintf("refusing to deploy: %s cannot check its settings: %v. Run again with skip_config_check to deploy it unchecked", short(target), err)
	case err != nil:
		return fmt.Sprintf("refusing to deploy: checking %s's settings failed: %s\n"+
			"Run again with skip_config_check only if you are sure this build starts with production's variables", short(target), redact(err.Error(), vars))
	case !res.OK:
		return fmt.Sprintf("refusing to deploy: %s fails its config check with production's variables: %s\n"+
			"Fix the variable on Railway without deploying (railway variable set ... --skip-deploys), then deploy again", short(target), res.Error)
	}
	if st := res.Storage; st != nil && st.Error != "" {
		logf("::warning::the storage settings have an error: %s", st.Error)
	}
	if st := res.Storage; st != nil && st.Warning != "" {
		logf("::warning::%s", st.Warning)
	}
	if ci := res.ClientIP; ci != nil && ci.CloudflareOriginSecret != nil {
		logf("client ip: Cloudflare origin secret values: %d", *ci.CloudflareOriginSecret)
	}
	if ci := res.ClientIP; ci != nil && ci.Warning != "" {
		logf("::warning::%s", ci.Warning)
	}
	if cf := res.ClientFloor; cf != nil && cf.Warning != "" {
		logf("::warning::%s", cf.Warning)
	}
	for _, n := range res.NotChecked {
		logf("not checked: %s", n)
	}
	logf("config check passed: %s starts with production's variables", short(target))
	return ""
}

// cancelRefused stops deployment id after its config check failed (or
// the job stopped before it finished), and says what production runs
// now. A deployment still building is cancelled, so production keeps its
// build. One Railway has started already went too far for that, and the
// message says how to roll back. It runs on even when ctx is cancelled:
// stopping the job must not leave a build going live unchecked.
func cancelRefused(ctx context.Context, rw *Railway, id string, f Facts, refusal string, poll time.Duration) string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	d, err := readDeployment(ctx, rw, id, poll)
	switch {
	case err != nil:
		return fmt.Sprintf("%s\nCould not read deployment %s to cancel it (%v): cancel it in Railway now: %s", refusal, id, err, rw.deploymentURL(id))
	case slices.Contains(gone, d.Status):
		return fmt.Sprintf("%s\nDeployment %s is %s: another deploy replaced it, so there was nothing to cancel", refusal, id, d.Status)
	case d.Status == statusFailed || d.Status == statusCrashed:
		return fmt.Sprintf("%s\nDeployment %s already %s, so there was nothing to cancel. If the site is down, %s", refusal, id, d.Status, rollbackHint(f))
	case !slices.Contains(beforeLive, d.Status):
		return fmt.Sprintf("%s\nDeployment %s is already %s, so it was not cancelled. %s", refusal, id, d.Status, upperFirst(rollbackHint(f)))
	}
	if err := rw.Cancel(ctx, id); err != nil {
		return fmt.Sprintf("%s\nCancelling deployment %s failed (%v): cancel it in Railway now: %s", refusal, id, err, rw.deploymentURL(id))
	}
	// Railway may have moved on between the read and the cancel; say
	// what it reports now, not what it was.
	after, err := readDeployment(ctx, rw, id, poll)
	if err == nil && slices.Contains(gone, after.Status) {
		return fmt.Sprintf("%s\nCancelled deployment %s while it was %s; production still runs %s", refusal, id, d.Status, short(orUnknown(f.Prod)))
	}
	now := "could not be read: " + fmt.Sprint(err)
	if err == nil {
		now = "reports " + after.Status
	}
	return fmt.Sprintf("%s\nAsked Railway to cancel deployment %s (it was %s), but it %s. Check that the site is up; if not, %s", refusal, id, d.Status, now, rollbackHint(f))
}

// readDeployment reads deployment id, retrying a failed read as the wait
// does: one dropped read must not decide whether a bad build goes live.
func readDeployment(ctx context.Context, rw *Railway, id string, poll time.Duration) (Deployment, error) {
	var err error
	for range maxReadFailures {
		var d Deployment
		if d, err = rw.Deployment(ctx, id); err == nil {
			return d, nil
		}
		select {
		case <-ctx.Done():
			return Deployment{}, err
		case <-time.After(poll):
		}
	}
	return Deployment{}, err
}

// rollbackHint is how to put production back on the build it ran.
func rollbackHint(f Facts) string {
	if f.Prod == "" {
		return "roll back to the previous deployment in Railway's dashboard"
	}
	return "roll back with: mage deploy " + f.Prod + " --rollback"
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// deploymentURL is the deployment's page in the Railway dashboard.
func (r *Railway) deploymentURL(id string) string {
	return fmt.Sprintf("https://railway.com/project/%s/service/%s?environmentId=%s&id=%s", r.ProjectID, r.ServiceID, r.EnvironmentID, id)
}

// summary appends a line to the job's summary page, when there is one.
func summary(getenv func(string) string, line string) {
	path := getenv("GITHUB_STEP_SUMMARY")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintln(f, line)
}

// output sets one of the step's outputs, when it has an output file.
func output(getenv func(string) string, key, value string) {
	path := getenv("GITHUB_OUTPUT")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s=%s\n", key, value)
}

func orUnknown(sha string) string {
	if sha == "" {
		return "unknown"
	}
	return sha
}
