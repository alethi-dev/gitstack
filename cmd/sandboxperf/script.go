package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// The script's actions, in the order each run takes them. The report
// prints them in this order.
const (
	actPush     = "push a review"
	actComment  = "comment"
	actApprove  = "approve"
	actUserPage = "user page"
	actRepoHome = "repo home"
	actReview   = "review page"
	actHistory  = "history page"
	actManifest = "branch manifest API"
	actLand     = "land"
	actClone    = "clone"
	actFetch    = "fetch"
)

// The cold-cache actions, run under the storage core only: each is the
// first request for the repo on a server whose caches were wiped, as on
// a fresh deploy (see runCold).
const (
	actColdClone    = "clone, cold cache"
	actColdFetch    = "fetch, cold cache"
	actColdRepoHome = "repo home, cold cache"
	actColdReview   = "review page, cold cache"
	actColdPush     = "push a review, cold cache"
)

// coldActions are the cold-cache actions, in the order each cold run
// takes them.
var coldActions = []string{actColdClone, actColdFetch, actColdRepoHome, actColdReview, actColdPush}

var actionOrder = []string{
	actPush, actComment, actApprove, actUserPage, actRepoHome, actReview, actHistory, actManifest, actLand,
	actClone, actFetch,
}

// reportOrder is the report's rows: the script's actions, a push's
// advertises and hooks after it, and the cold-cache actions last.
var reportOrder = append(append([]string{actPush, actAdvertise, actPreReceive, actPostReceive}, actionOrder[1:]...), coldActions...)

// actionRun is one action of one run: its time window on this machine's
// clock, which the server's spans share, and how long the client waited.
type actionRun struct {
	Pass     string    `json:"pass"`
	Run      int       `json:"run"`
	Action   string    `json:"action"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	ClientMs float64   `json:"client_ms"`
	// Review is the review a push made, for the cold review page.
	Review string `json:"review,omitempty"`
}

// scriptConfig is what the script needs to know about the sandbox.
type scriptConfig struct {
	baseURL   string // https://127.0.0.1:<port>
	caFile    string // the sandbox's CA, or "" when it serves http
	gsBin     string
	envFile   string // the sandbox's sandbox.env, for GITSTACK_ENV_FILE
	profiles  string // gs auth profile prefix: sandbox-<port>-
	tokenFile string // the owner's API token
	owner     string // pushes, reads and lands
	reviewer  string // comments and approves
	repo      string // <ns>/<name>
	workDir   string
	pass      string
	runs      int
	// clockURL, when set, is the collector's /clock on the server's
	// machine: the action windows are moved onto that clock.
	clockURL string
}

// script runs one pass: a warm-up run (0, which the report leaves out)
// and then cfg.runs runs, each on a fresh branch.
type script struct {
	cfg    scriptConfig
	client *http.Client
	token  string
	clone  string
	// fetcher is a second clone that fetches what each run landed.
	fetcher string
	out     []actionRun
	// offset is the server's clock less this machine's (measureClock).
	offset time.Duration
}

func runScript(ctx context.Context, cfg scriptConfig) ([]actionRun, error) {
	s := &script{cfg: cfg}
	if err := s.setup(ctx); err != nil {
		return nil, err
	}
	for run := 0; run <= cfg.runs; run++ {
		if err := s.run(ctx, run); err != nil {
			return s.out, fmt.Errorf("%s run %d: %w", cfg.pass, run, err)
		}
	}
	return s.out, nil
}

func (s *script) setup(ctx context.Context) error {
	if err := s.login(ctx); err != nil {
		return err
	}
	s.clone = filepath.Join(s.cfg.workDir, s.cfg.pass)
	if err := s.gs(ctx, s.cfg.owner, s.cfg.workDir, "clone", s.cfg.baseURL+"/"+s.cfg.repo+".git", s.clone); err != nil {
		return err
	}
	s.fetcher = filepath.Join(s.cfg.workDir, s.cfg.pass+"-fetcher")
	return s.gs(ctx, s.cfg.owner, s.cfg.workDir, "clone", s.cfg.baseURL+"/"+s.cfg.repo+".git", s.fetcher)
}

// login makes the HTTP client, reads the owner's token and signs in, so
// pages load as a signed-in browser's.
func (s *script) login(ctx context.Context) error {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if s.cfg.caFile != "" {
		pem, err := os.ReadFile(s.cfg.caFile)
		if err != nil {
			return err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return fmt.Errorf("no certificate in %s", s.cfg.caFile)
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return err
	}
	s.client = &http.Client{Transport: tr, Jar: jar, Timeout: time.Minute}
	if s.cfg.clockURL != "" {
		if s.offset, err = measureClock(ctx, s.cfg.clockURL); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "sandboxperf: the server's clock is %s ahead of this machine's\n", s.offset)
	}
	tok, err := os.ReadFile(s.cfg.tokenFile)
	if err != nil {
		return err
	}
	s.token = strings.TrimSpace(string(tok))

	// The pages are loaded as a signed-in browser would, with a session.
	body, _ := json.Marshal(map[string]string{"handle": s.cfg.owner})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.baseURL+"/auth/dev/login", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := s.do(req); err != nil {
		return fmt.Errorf("dev login: %w", err)
	}
	return nil
}

// run pushes a one-commit review on a new branch, comments on and
// approves it as the reviewer, loads the pages a person would open, lands
// it, then clones the repo afresh and fetches the land into a second
// clone. After the land, gs resets the branch to main's tip, so the next
// run's branch starts there.
func (s *script) run(ctx context.Context, run int) error {
	branch, err := s.prepareCommit(ctx, run)
	if err != nil {
		return err
	}
	rid, err := s.push(ctx, run, actPush, branch)
	if err != nil {
		return err
	}
	if err := s.timed(run, actComment, func() error {
		return s.gs(ctx, s.cfg.reviewer, s.clone, "review", "comment", rid, "-m", "Looks right.")
	}); err != nil {
		return err
	}
	if err := s.timed(run, actApprove, func() error {
		return s.gs(ctx, s.cfg.reviewer, s.clone, "review", "approve", rid)
	}); err != nil {
		return err
	}
	ns, _, _ := strings.Cut(s.cfg.repo, "/")
	pages := []struct{ action, path string }{
		{actUserPage, "/" + ns},
		{actRepoHome, "/" + s.cfg.repo},
		{actReview, "/" + s.cfg.repo + "/reviews/" + rid},
		{actHistory, "/" + s.cfg.repo + "/history"},
	}
	for _, pg := range pages {
		if err := s.timed(run, pg.action, func() error { return s.get(ctx, pg.path, false) }); err != nil {
			return err
		}
	}
	// The manifest API is gs's read, so it goes with gs's token.
	if err := s.timed(run, actManifest, func() error {
		return s.get(ctx, "/api/v1/repos/"+s.cfg.repo+"/branches/"+branch+"/manifest", true)
	}); err != nil {
		return err
	}
	if err := s.timed(run, actLand, func() error { return s.gs(ctx, s.cfg.owner, s.clone, "submit") }); err != nil {
		return err
	}
	dir := filepath.Join(s.cfg.workDir, fmt.Sprintf("%s-clone-%d", s.cfg.pass, run))
	if err := s.timed(run, actClone, func() error {
		return s.gs(ctx, s.cfg.owner, s.cfg.workDir, "clone", s.cfg.baseURL+"/"+s.cfg.repo+".git", dir)
	}); err != nil {
		return err
	}
	return s.timed(run, actFetch, func() error { return s.gs(ctx, s.cfg.owner, s.fetcher, "fetch") })
}

// prepareCommit starts a new branch in the clone with one file staged,
// for the push, and returns the branch.
func (s *script) prepareCommit(ctx context.Context, run int) (string, error) {
	branch := fmt.Sprintf("perf-%s-%d-%d", s.cfg.pass, run, time.Now().UnixNano())
	if err := s.gs(ctx, s.cfg.owner, s.clone, "switch", "-c", branch); err != nil {
		return "", err
	}
	file := filepath.Join("perf", branch+".txt")
	if err := os.MkdirAll(filepath.Join(s.clone, "perf"), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(s.clone, file), []byte(branch+"\n"), 0o644); err != nil {
		return "", err
	}
	return branch, s.gs(ctx, s.cfg.owner, s.clone, "add", file)
}

// push commits what prepareCommit staged as a review, timed as action,
// and returns the review.
func (s *script) push(ctx context.Context, run int, action, branch string) (string, error) {
	title := "perf: " + branch
	if err := s.timed(run, action, func() error {
		return s.gs(ctx, s.cfg.owner, s.clone, "commit", "-m", title, "--review", "-t", title)
	}); err != nil {
		return "", err
	}
	rid, err := topReview(s.clone)
	if err != nil {
		return "", err
	}
	s.out[len(s.out)-1].Review = rid
	return rid, nil
}

// runCold is one cold-cache action, the first request for the repo since
// the server started with its caches wiped (the mage target restarts it
// so before each). The process is warmed first with gs whoami, which
// reads no repo, so the action pays for the empty cache and not for a
// fresh process's connections and lookups. (A page would not do: a repo
// page starts work for the signer's other repos, which would fill the
// cache before the action.) With prepare it only readies the action (the
// push's commit, made before the restart, since gs's own calls would
// fill the cache), and measures nothing.
func runCold(ctx context.Context, cfg scriptConfig, action string, run int, from string, prepare bool) ([]actionRun, error) {
	s := &script{cfg: cfg, clone: filepath.Join(cfg.workDir, cfg.pass)}
	branchFile := filepath.Join(cfg.workDir, cfg.pass+"-cold-branch")
	if prepare {
		if action != actColdPush {
			return nil, nil
		}
		branch, err := s.prepareCommit(ctx, run)
		if err != nil {
			return nil, err
		}
		return nil, os.WriteFile(branchFile, []byte(branch), 0o600)
	}
	if err := s.login(ctx); err != nil {
		return nil, err
	}
	if err := s.gs(ctx, cfg.owner, cfg.workDir, "whoami"); err != nil {
		return nil, fmt.Errorf("warm the process: %w", err)
	}
	var err error
	switch action {
	case actColdClone:
		dir := filepath.Join(cfg.workDir, fmt.Sprintf("%s-cold-clone-%d", cfg.pass, run))
		err = s.timed(run, action, func() error {
			return s.gs(ctx, cfg.owner, cfg.workDir, "clone", cfg.baseURL+"/"+cfg.repo+".git", dir)
		})
	case actColdFetch:
		err = s.timed(run, action, func() error { return s.gs(ctx, cfg.owner, s.clone, "fetch") })
	case actColdRepoHome:
		err = s.timed(run, action, func() error { return s.get(ctx, "/"+cfg.repo, false) })
	case actColdReview:
		rid, rerr := lastReview(from)
		if rerr != nil {
			return nil, rerr
		}
		err = s.timed(run, action, func() error { return s.get(ctx, "/"+cfg.repo+"/reviews/"+rid, false) })
	case actColdPush:
		b, rerr := os.ReadFile(branchFile)
		if rerr != nil {
			return nil, fmt.Errorf("the cold push was not prepared: %w", rerr)
		}
		if _, err = s.push(ctx, run, action, string(b)); err == nil {
			// Landed untimed, so the clone's next branch starts at main.
			err = s.gs(ctx, cfg.owner, s.clone, "submit")
		}
	default:
		return nil, fmt.Errorf("unknown cold action %q", action)
	}
	return s.out, err
}

// lastReview is the review the last push of a pass's action file made.
func lastReview(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var as []actionRun
	if err := json.Unmarshal(b, &as); err != nil {
		return "", err
	}
	for i := len(as) - 1; i >= 0; i-- {
		if as[i].Review != "" {
			return as[i].Review, nil
		}
	}
	return "", fmt.Errorf("%s has no push", path)
}

func (s *script) timed(run int, action string, fn func() error) error {
	start := time.Now()
	if err := fn(); err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	end := time.Now()
	s.out = append(s.out, actionRun{
		Pass: s.cfg.pass, Run: run, Action: action, Start: start.Add(s.offset), End: end.Add(s.offset),
		ClientMs: float64(end.Sub(start).Microseconds()) / 1000,
	})
	return nil
}

func (s *script) get(ctx context.Context, path string, bearer bool) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cfg.baseURL+path, nil)
	if err != nil {
		return err
	}
	if bearer {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	return s.do(req)
}

// do sends req and reads the whole body, as a browser waits for the
// whole page.
func (s *script) do(req *http.Request) error {
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s %s: %s", req.Method, req.URL.Path, resp.Status)
	}
	return nil
}

// gs runs gs as a sandbox user in dir.
func (s *script) gs(ctx context.Context, handle, dir string, args ...string) error {
	c := exec.CommandContext(ctx, s.cfg.gsBin, args...)
	c.Dir = dir
	c.Env = append(os.Environ(),
		"GS_PROFILE="+s.cfg.profiles+handle,
		"GITSTACK_ENV_FILE="+s.cfg.envFile,
		"GS_SKILL_REFRESH=off",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME="+handle, "GIT_AUTHOR_EMAIL="+handle+"@sandbox",
		"GIT_COMMITTER_NAME="+handle, "GIT_COMMITTER_EMAIL="+handle+"@sandbox",
	)
	out, err := c.CombinedOutput()
	if err != nil {
		return fmt.Errorf("gs %s: %w\n%s", strings.Join(args, " "), err, out)
	}
	return nil
}

// topReview is the top review of the clone's stack, from its manifest.
func topReview(clone string) (string, error) {
	b, err := os.ReadFile(filepath.Join(clone, ".gitstack", "branch-reviews.json"))
	if err != nil {
		return "", err
	}
	var m struct {
		Reviews []struct {
			ReviewID string `json:"review_id"`
		} `json:"reviews"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return "", err
	}
	if len(m.Reviews) == 0 {
		return "", fmt.Errorf("no review in %s's manifest", clone)
	}
	return m.Reviews[len(m.Reviews)-1].ReviewID, nil
}

// measureClock is how far the clock behind url (the collector's /clock)
// is ahead of this one: of a few round trips, the quickest, against its
// midpoint, so the error is under half that round trip. It waits up to
// 30 seconds for the address to answer, as a VM's port forward appears
// a moment after the listener does.
func measureClock(ctx context.Context, url string) (time.Duration, error) {
	client := &http.Client{Timeout: 2 * time.Second}
	sample := func() (offset, rtt time.Duration, err error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return 0, 0, err
		}
		t0 := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			return 0, 0, err
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		t1 := time.Now()
		if err != nil {
			return 0, 0, err
		}
		var ns int64
		if _, err := fmt.Sscan(string(b), &ns); err != nil {
			return 0, 0, fmt.Errorf("%s answered %q", url, b)
		}
		mid := t0.Add(t1.Sub(t0) / 2)
		return time.Unix(0, ns).Sub(mid), t1.Sub(t0), nil
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		_, _, err := sample()
		if err == nil {
			break
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return 0, fmt.Errorf("read the server's clock: %w", err)
		}
		time.Sleep(250 * time.Millisecond)
	}
	var best, bestRTT time.Duration
	for i := 0; i < 15; i++ {
		off, rtt, err := sample()
		if err != nil {
			return 0, fmt.Errorf("read the server's clock: %w", err)
		}
		if i == 0 || rtt < bestRTT {
			best, bestRTT = off, rtt
		}
	}
	if bestRTT > 20*time.Millisecond {
		return 0, fmt.Errorf("the server's clock is %s away by its quickest round trip; too slow to trust", bestRTT)
	}
	return best, nil
}
