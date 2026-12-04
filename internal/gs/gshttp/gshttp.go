// Package gshttp is the shared HTTP client for all gs → server API calls.
// It stamps the client version on every request, converts the server's
// "client too old" response (426) into a typed, actionable error, and
// retries a rate-limited request (429) once after honoring the server's
// Retry-After.
package gshttp

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/gs/serverstate"
	"github.com/alethi-dev/gitstack/internal/protocol"
)

// observed holds, per server origin (serverstate.Key), the newest
// X-GS-Latest-Client-Version seen this process. Written by the transport,
// read once after the command runs by the update nudge.
var observed sync.Map // origin -> string

// observedServer holds, per server origin, the X-GS-Server-Version of the
// last response this process. The transport only records it, whatever it
// says: the request may already have changed state on the server, so the
// response is never hidden. gs saves it to servers.json after the command
// (RecordObserved), for the next command's floor check.
var observedServer sync.Map // origin -> string

// ObservedLatest returns the latest-client version the server at serverURL
// advertised during this process, or "" if it advertised none.
func ObservedLatest(serverURL string) string {
	v, _ := observed.Load(serverstate.Key(serverURL))
	s, _ := v.(string)
	return s
}

// RecordObserved saves the server versions this process saw to the
// servers.json at path, stamped with now. main calls it after the command.
func RecordObserved(path string, now time.Time) {
	observedServer.Range(func(k, v any) bool {
		version := v.(string)
		serverstate.Update(path, k.(string), func(e *serverstate.Entry) {
			e.Version, e.SeenAt = version, now.UTC()
		})
		return true
	})
}

// resetObserved clears the holders. Test-only.
func resetObserved() {
	observed.Clear()
	observedServer.Clear()
}

// HeaderVersion is a version header a server sent, or "" when it is not a
// version gs accepts: strict semver with optional build metadata, at most
// protocol.MaxVersionLen bytes, or "dev". A server controls these values,
// and gs prints them, so anything else (terminal control text, prose) is
// ignored.
func HeaderVersion(h http.Header, name string) string {
	v := h.Get(name)
	if v == "dev" || protocol.Valid(v) {
		return v
	}
	return ""
}

// OutdatedError means the server refused this gs as too old (HTTP 426).
// It is built from the response's headers alone, never its body.
type OutdatedError struct {
	ServerVersion string
	MinVersion    string
}

// ErrorCode is the --json error code.
func (e *OutdatedError) ErrorCode() string { return "client_upgrade_required" }

// Error talks to the person running gs. The upgrade is theirs to make, so
// it carries no "next:" line: an agent reading the --json hint gets no
// command to run.
func (e *OutdatedError) Error() string {
	need := "a newer gs"
	if e.MinVersion != "" {
		need = "gs " + e.MinVersion + " or newer"
	}
	return fmt.Sprintf("this server needs %s, and this is gs %s. Upgrade gs to continue: gs update",
		need, displayVersion())
}

func displayVersion() string {
	if buildinfo.Version == "" {
		return "devel"
	}
	return buildinfo.Version
}

// PublicClient is a client for public hosts, such as GitHub's release
// downloads: the system roots with the same trust service fallback as
// Client, and none of the GitStack server transport (no gs version
// headers, no 426 handling, never a profile's CA file).
func PublicClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: newTrustFallback(http.DefaultTransport.(*http.Transport).Clone(), systemCAFile)}
}

// shared is the process-wide client. By default it verifies servers with
// the OS verifier plus the trustd fallback; UseCAFile swaps it once at
// startup for a client pinned to a profile's CA file.
var shared = newClient(newTrustFallback(http.DefaultTransport.(*http.Transport), systemCAFile))

func newClient(base http.RoundTripper) *http.Client {
	return &http.Client{Transport: &transport{base: base}}
}

// Client returns the process-wide client. All API call sites use this
// instead of http.DefaultClient.
func Client() *http.Client { return shared }

type transport struct{ base http.RoundTripper }

// retryAfterCap bounds how long a 429's Retry-After is honored before the
// single retry. A server asking for more than this is effectively saying
// "come back later"; sleeping minutes inside a CLI command would read as a
// hang, so the retry fires at the cap and a still-limited server surfaces
// its 429 to the caller as a normal error.
const retryAfterCap = 10 * time.Second

// sleepFn waits for d or until ctx is done. Package-level so tests can stub
// the wait out and assert on the requested duration.
var sleepFn = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := t.send(req, req.Body)
	if err != nil || res.StatusCode != http.StatusTooManyRequests {
		return res, err
	}
	// Rate-limited (the server's per-account API limiter answers 429 +
	// Retry-After). Honor the wait and retry ONCE; a second 429 is returned
	// to the caller unchanged, so it surfaces as a normal API error with the
	// server's message. No Retry-After (or an unparseable one) means no
	// retry, and a request whose body cannot be replayed is never retried.
	wait, ok := retryAfterDelay(res.Header.Get("Retry-After"))
	if !ok || (req.Body != nil && req.GetBody == nil) {
		return res, nil
	}
	// Drain and close the refused response so its connection is reusable.
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	res.Body.Close()
	if err := sleepFn(req.Context(), wait); err != nil {
		return nil, err
	}
	var body io.ReadCloser
	if req.GetBody != nil {
		if body, err = req.GetBody(); err != nil {
			return nil, err
		}
	}
	return t.send(req, body)
}

// retryAfterDelay parses a Retry-After header as delay-seconds, clamped to
// [1s, retryAfterCap]. ok=false for an absent or unparseable value (an
// HTTP-date form is treated as unparseable: skipping the retry beats
// guessing at clock skew).
func retryAfterDelay(h string) (time.Duration, bool) {
	h = strings.TrimSpace(h)
	if h == "" {
		return 0, false
	}
	secs, err := strconv.Atoi(h)
	if err != nil || secs < 0 {
		return 0, false
	}
	d := time.Duration(secs) * time.Second
	if d < time.Second {
		d = time.Second
	}
	if d > retryAfterCap {
		d = retryAfterCap
	}
	return d, true
}

// send performs one attempt: clone the caller's request (per the
// RoundTripper contract, never mutate it), stamp the client version, and
// convert a 426 into *OutdatedError. body is the request body for THIS
// attempt; on a retry it comes from req.GetBody().
func (t *transport) send(req *http.Request, body io.ReadCloser) (*http.Response, error) {
	r2 := req.Clone(req.Context())
	r2.Body = body
	r2.Header.Set(protocol.HeaderClient, buildinfo.Version)
	res, err := t.base.RoundTrip(r2)
	if err != nil {
		return nil, err
	}
	// Record the advertised latest-client version for every non-transport-error
	// response, including the 426 path below (before its early return).
	origin := serverstate.Key(req.URL.String())
	if v := HeaderVersion(res.Header, protocol.HeaderLatestClient); v != "" {
		observed.Store(origin, v)
	}
	if v := HeaderVersion(res.Header, protocol.HeaderServer); v != "" {
		observedServer.Store(origin, v)
	}
	if moved := res.Header.Get(protocol.HeaderRepoMoved); moved != "" {
		noteRepoMoved(req.URL, moved)
	}
	if res.StatusCode == http.StatusUpgradeRequired {
		oe := &OutdatedError{
			ServerVersion: HeaderVersion(res.Header, protocol.HeaderServer),
			MinVersion:    HeaderVersion(res.Header, protocol.HeaderMinClient),
		}
		res.Body.Close()
		return nil, oe
	}
	return res, nil
}
