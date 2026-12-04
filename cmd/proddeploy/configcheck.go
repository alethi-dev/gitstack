package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	redactpkg "github.com/alethi-dev/gitstack/internal/redact"
)

// configCheckMarker is what gitstack-server check-config prints first
// (cmd/gitstack-server/check_config.go). Output without it comes from a
// build that has no config check.
const configCheckMarker = "gitstack-server check-config v1"

// ConfigCheck is gitstack-server check-config's JSON result.
type ConfigCheck struct {
	Check    string         `json:"check"`
	OK       bool           `json:"ok"`
	Error    string         `json:"error"`
	Storage  *CheckStorage  `json:"storage"`
	ClientIP *CheckClientIP `json:"client_ip"`
	// ClientFloor is nil from a build before the server's floor on gs
	// was reported.
	ClientFloor *CheckClientFloor `json:"client_floor"`
	NotChecked  []string          `json:"not_checked"`
}

// CheckClientFloor is the oldest gs the build would serve. A Warning says
// GITSTACK_MIN_CLIENT_VERSION is ignored (below the build's floor, or not a
// version).
type CheckClientFloor struct {
	MinClient string `json:"min_client"`
	Warning   string `json:"warning"`
}

// CheckClientIP is which proxies the build would read client IPs from
// (GITSTACK_TRUSTED_PROXIES). A Warning says the setting is unset.
// CloudflareOriginSecret counts GITSTACK_CLOUDFLARE_ORIGIN_SECRET's
// values; nil from a build older than the setting.
type CheckClientIP struct {
	TrustedProxies         []string `json:"trusted_proxies"`
	CloudflareOriginSecret *int     `json:"cloudflare_origin_secret"`
	Warning                string   `json:"warning"`
}

// CheckStorage is how the build would run the storage core.
type CheckStorage struct {
	Core    bool   `json:"core"`
	Deletes bool   `json:"deletes"`
	Error   string `json:"error"`
	Warning string `json:"warning"`
}

// errNoConfigCheck is a target built before gitstack-server had
// check-config: its settings cannot be checked.
var errNoConfigCheck = errors.New("the build has no `gitstack-server check-config` (it predates the config check)")

// checkConfigFile is the file that brought check-config; a target without
// it is a build from before the check.
const checkConfigFile = "cmd/gitstack-server/check_config.go"

// checkTimeout bounds one run of check-config, which reads only its
// environment: a run this long has hung.
var checkTimeout = 2 * time.Minute

// envFileVar names a file on the server the server reads its settings
// from; the check has only the variables, so it leaves it out.
const envFileVar = "GITSTACK_ENV_FILE"

// sealedVars are the variables Railway seals on production: its API and
// CLI never return their values, so the check cannot see them. Each is
// checked as it is when Railway returns it, and assumed set when it does
// not (sealedPlaceholder stands in), so a startup rule that needs one
// never blocks a deploy, sealed or not, and the check reports it as not
// checked. Add a variable here when you seal it on Railway.
var sealedVars = []string{
	"GITSTACK_STRIPE_SECRET_KEY", "GITSTACK_STRIPE_WEBHOOK_SECRET",
	"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY",
	"GITSTACK_CLOUDFLARE_ORIGIN_SECRET",
	"GITSTACK_GH_APP_CLIENT_SECRET", "GITSTACK_GH_APP_PRIVATE_KEY", "GITSTACK_GH_APP_WEBHOOK_SECRET",
	"GITSTACK_GH_CLIENT_SECRET",
	"GITSTACK_SECRET_KEY", "GITSTACK_SIGNING_KEY",
	"UPSTASH_REDIS_REST_TOKEN",
}

// sealedPlaceholder is the value a sealed variable gets in the check
// when Railway does not return it, but for the GitHub App's private key
// (sealedPlaceholderFor). The check reads the others as text: the
// Cloudflare origin secret must be 32 printable characters or more with
// no space or comma, which this is; GITSTACK_SIGNING_KEY is read as a key
// only when the server signs a commit, never by the check.
const sealedPlaceholder = "sealed-on-railway-so-not-returned-by-its-api"

// sealedCheckVar tells check-config which variables hold a placeholder,
// comma-separated, so it can say what it could not check with them (the
// settings Admin > Server sealed under GITSTACK_SECRET_KEY). A build from
// before it ignores it.
const sealedCheckVar = "GITSTACK_CHECK_SEALED"

// sealedPlaceholderFor is the placeholder for the sealed variable name.
// The check parses GITSTACK_GH_APP_PRIVATE_KEY as an RSA key, so it gets
// a throwaway one, made here and never stored.
func sealedPlaceholderFor(name string) (string, error) {
	if name != "GITSTACK_GH_APP_PRIVATE_KEY" {
		return sealedPlaceholder, nil
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", fmt.Errorf("make a placeholder GitHub App key: %w", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})), nil
}

// withSealed is vars with every sealed variable Railway did not return
// set to its placeholder, and the names it filled in, which it also
// lists in sealedCheckVar.
func withSealed(vars map[string]string) (map[string]string, []string, error) {
	out := make(map[string]string, len(vars)+len(sealedVars)+1)
	for k, v := range vars {
		out[k] = v
	}
	var filled []string
	for _, k := range sealedVars {
		if _, ok := out[k]; ok {
			continue
		}
		v, err := sealedPlaceholderFor(k)
		if err != nil {
			return nil, nil, err
		}
		out[k] = v
		filled = append(filled, k)
	}
	if len(filled) > 0 {
		out[sealedCheckVar] = strings.Join(filled, ",")
	}
	return out, filled, nil
}

// CheckTargetConfig builds gitstack-server from target in the clone at
// repo.Dir and runs its check-config with vars, and only vars, as its
// environment (plus PATH, HOME and TMPDIR so it can run): the startup
// checks of the exact build Railway will start, against the variables it
// will start with. vars never reach this process's output; the result's
// messages come back redacted. A target from before check-config is
// errNoConfigCheck, found before anything is built.
func CheckTargetConfig(ctx context.Context, repo Repo, target string, vars map[string]string) (ConfigCheck, error) {
	if !HasConfigCheck(ctx, repo, target) {
		return ConfigCheck{}, errNoConfigCheck
	}
	tmp, err := os.MkdirTemp("", "proddeploy-check-")
	if err != nil {
		return ConfigCheck{}, err
	}
	defer os.RemoveAll(tmp)
	src := filepath.Join(tmp, "src")
	if _, err := repo.git(ctx, "worktree", "add", "--quiet", "--detach", src, target); err != nil {
		return ConfigCheck{}, err
	}
	defer func() { _, _ = repo.git(context.WithoutCancel(ctx), "worktree", "remove", "--force", src) }()

	bin := filepath.Join(tmp, "gitstack-server")
	// -trimpath, as the Dockerfile builds it, also keeps src (a new
	// folder each run) out of Go's cache keys, so a warm cache is used.
	// -buildvcs=false: the binary only runs check-config and is thrown
	// away, and Go 1.27's stamping fails in this worktree on CI runners.
	build := exec.CommandContext(ctx, "go", "build", "-trimpath", "-buildvcs=false", "-o", bin, "./cmd/gitstack-server")
	build.Dir = src
	build.Env = append(buildEnv(os.Environ()), "CGO_ENABLED=0") // as the Dockerfile builds it
	if out, err := build.CombinedOutput(); err != nil {
		return ConfigCheck{}, fmt.Errorf("go build ./cmd/gitstack-server at %s failed (%w), so its settings could not be checked:\n%s",
			short(target), err, redactpkg.Values(lastLines(string(out), 20), vars))
	}

	return runConfigCheck(ctx, bin, tmp, vars)
}

// runConfigCheck runs bin's check-config with vars, and only vars, as
// its environment, from a new folder in tmp (so no .env is read), with
// the sealed variables Railway did not return filled in (withSealed).
func runConfigCheck(ctx context.Context, bin, tmp string, vars map[string]string) (ConfigCheck, error) {
	run := filepath.Join(tmp, "run") // no .env here
	if err := os.Mkdir(run, 0o700); err != nil {
		return ConfigCheck{}, err
	}
	checkVars, sealed, err := withSealed(vars)
	if err != nil {
		return ConfigCheck{}, err
	}
	var notChecked []string
	for _, k := range sealed {
		notChecked = append(notChecked, k+" (sealed on Railway, so not returned; assumed set)")
	}
	if _, set := checkVars[envFileVar]; set {
		delete(checkVars, envFileVar)
		notChecked = append(notChecked, envFileVar+" (a file on the server; checked the variables alone)")
	}
	runCtx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	check := exec.CommandContext(runCtx, bin, "check-config", "--json", "--railway")
	check.Dir = run
	check.Env = checkEnv(checkVars, os.Getenv)
	check.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	check.Stdout, check.Stderr = &stdout, &stderr
	runErr := check.Run()
	if runCtx.Err() != nil && ctx.Err() == nil {
		return ConfigCheck{}, fmt.Errorf("check-config ran for more than %s:\n%s", checkTimeout, redactpkg.Values(lastLines(stderr.String(), 20), vars))
	}
	var res ConfigCheck
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil || res.Check != configCheckMarker {
		// The build has the command, so anything but its result (a
		// panic, garbage) is a failed check, never an old build.
		return ConfigCheck{}, fmt.Errorf("check-config printed no result (%v):\n%s", runErr, redactpkg.Values(lastLines(stderr.String(), 20), vars))
	}
	var exit *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exit) {
		return ConfigCheck{}, fmt.Errorf("run check-config: %w", runErr)
	}
	res.NotChecked = append(res.NotChecked, notChecked...)
	return redactCheck(res, vars), nil
}

// HasConfigCheck reports whether target's gitstack-server has
// check-config, read from the clone without building anything.
func HasConfigCheck(ctx context.Context, repo Repo, target string) bool {
	_, err := repo.git(ctx, "cat-file", "-e", target+":"+checkConfigFile)
	return err == nil
}

// buildEnv is the deploy job's environment without its secrets
// (RAILWAY_TOKEN, GITHUB_TOKEN, the runner's tokens): go build needs
// none of them.
func buildEnv(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, e := range environ {
		k, v, _ := strings.Cut(e, "=")
		if !redactpkg.SecretVar(k, v) {
			out = append(out, e)
		}
	}
	return out
}

// checkEnv is the check's environment: vars, plus what a process needs
// to run from the deploy job's own environment. Nothing else of the job
// (its tokens, its GITHUB_* variables) reaches the check.
func checkEnv(vars map[string]string, getenv func(string) string) []string {
	env := make([]string, 0, len(vars)+3)
	for _, k := range []string{"PATH", "HOME", "TMPDIR"} {
		if _, set := vars[k]; !set && getenv(k) != "" {
			env = append(env, k+"="+getenv(k))
		}
	}
	for k, v := range vars {
		env = append(env, k+"="+v)
	}
	sort.Strings(env)
	return env
}

// redact replaces the value of every secret variable in vars
// (redact.SecretVar) with its name. The check already redacts its own
// messages; this is the deploy's own guarantee, for any build.
func redact(s string, vars map[string]string) string {
	return redactpkg.Values(s, vars)
}

func redactCheck(res ConfigCheck, vars map[string]string) ConfigCheck {
	res.Error = redact(res.Error, vars)
	if res.Storage != nil {
		st := *res.Storage
		st.Error, st.Warning = redact(st.Error, vars), redact(st.Warning, vars)
		res.Storage = &st
	}
	if res.ClientIP != nil {
		ci := *res.ClientIP
		ci.Warning = redact(ci.Warning, vars)
		res.ClientIP = &ci
	}
	if res.ClientFloor != nil {
		cf := *res.ClientFloor
		cf.Warning = redact(cf.Warning, vars)
		res.ClientFloor = &cf
	}
	for i, n := range res.NotChecked {
		res.NotChecked[i] = redact(n, vars)
	}
	return res
}

// lastLines is the last n lines of s.
func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
