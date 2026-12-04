package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// serverVersionHeader is the header every API response names the server's
// build in (internal/protocol.HeaderServer): <release>+YYYY.MM.DD.<sha7>,
// or YYYY.MM.DD-<sha7> from a build stamped before releases were.
const serverVersionHeader = "X-GS-Server-Version"

// buildCommit is the short commit a build ID names: the last dot-separated
// field of the build metadata in "0.12.0+2026.11.01.a1b2c3d", or what
// follows the last "-" in an older "2026.10.18-a1b2c3d". "" when the ID
// names none (an unstamped "dev", a release image's plain "0.12.0").
func buildCommit(build string) string {
	if i := strings.IndexByte(build, '+'); i >= 0 {
		meta := build[i+1:]
		return meta[strings.LastIndexByte(meta, '.')+1:]
	}
	if i := strings.LastIndexByte(build, '-'); i >= 0 {
		return build[i+1:]
	}
	return ""
}

// HealthWait is how a deploy waits for the new build to serve.
type HealthWait struct {
	// URL is the site, such as https://gitstack.sh.
	URL string
	// Commit is the deployed commit; the server must name it.
	Commit  string
	Timeout time.Duration
	Poll    time.Duration
	Client  *http.Client
	// Log gets one line each time what the server says changes.
	Log func(format string, args ...any)
}

// healthBody is the part of /api/v1/health a deploy reads: the ready
// gate's state. A build from before the gate has no "app".
type healthBody struct {
	App *struct {
		Ready     bool   `json:"ready"`
		WaitingOn string `json:"waiting_on"`
		Since     string `json:"since"`
	} `json:"app"`
}

// WaitHealthy waits until the site's health check answers from the deployed
// commit with its ready gate open. Railway moves traffic once the ready
// check (/api/v1/ready) passes, which waits for the gate; this wait reads
// the health check, which answers through a closed gate, so it still says
// which step a slow boot waits on. It fails with what the server last said: the step the
// gate waits on, another build still serving, or the error.
func WaitHealthy(ctx context.Context, w HealthWait) error {
	ctx, cancel := context.WithTimeout(ctx, w.Timeout)
	defer cancel()
	client := w.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	want := w.Commit
	if len(want) > 7 {
		want = want[:7] // the build ID carries the short commit
	}
	last := ""
	for {
		state, done := checkHealth(ctx, client, strings.TrimRight(w.URL, "/")+"/api/v1/health", want)
		if done {
			return nil
		}
		// A read the deadline cut short says nothing new; keep what the
		// server last said.
		if ctx.Err() == nil && state != last {
			w.Log("%s", state)
			last = state
		}
		select {
		case <-ctx.Done():
			if last == "" {
				last = "no answer yet"
			}
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("%s is not serving %s with its database ready after %s: %s", w.URL, want, w.Timeout, last)
			}
			return fmt.Errorf("stopped waiting for %s to serve %s: %s", w.URL, want, last)
		case <-time.After(w.Poll):
		}
	}
}

// checkHealth reads the health check once. done is true when it answers
// 200 from build want with the ready gate open; otherwise state says what
// it answered.
func checkHealth(ctx context.Context, client *http.Client, url, want string) (state string, done bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "health check: " + err.Error(), false
	}
	req.Header.Set("Cache-Control", "no-cache")
	res, err := client.Do(req)
	if err != nil {
		return "health check unreachable: " + err.Error(), false
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<16))
	build := res.Header.Get(serverVersionHeader)
	if buildCommit(build) != want {
		return fmt.Sprintf("health check answers from build %q, not %s yet", build, want), false
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Sprintf("health check answers %d from %s", res.StatusCode, build), false
	}
	var h healthBody
	if err := json.Unmarshal(body, &h); err != nil {
		return fmt.Sprintf("health check body from %s does not parse: %v", build, err), false
	}
	if h.App != nil && !h.App.Ready {
		return fmt.Sprintf("%s is up but its database is not ready: waiting on %q since %s, every other request gets a 503", build, h.App.WaitingOn, h.App.Since), false
	}
	return "", true
}
