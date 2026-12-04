// Package usageping is the self-host usage ping a server's admin can opt
// in to (docs/design/2026-10-31-open-source.md, Telemetry). The admin page
// shows the payload Build makes, and Send posts that same payload to the
// collector.
package usageping

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/config"
)

// DefaultURL is the collector Alethi runs: POST /v1/ping/gitstack answers
// 204 for a ping it takes, a same-day repeat included.
// GITSTACK_USAGE_PING_URL replaces it (config.Config.UsagePingURL).
const DefaultURL = config.DefaultUsagePingURL

// SendTimeout is how long Send waits for the collector before it gives
// up.
const SendTimeout = 10 * time.Second

// sendTimeout is SendTimeout; tests shorten it.
var sendTimeout = SendTimeout

// Payload is everything the ping sends. It never carries the server's
// public URL, a host name, an email, or a user's or repo's name or id.
// The field names and their rules are the collector's: the gitstack-internal
// repo's docs/design/2026-11-21-usage-ping-service.md, GitStack's fields.
//
// Each group past the first four fields is gathered on its own, and one
// that could not be gathered is left out (nil), with a warning: the
// collector takes a ping without it.
type Payload struct {
	// InstanceID is the random id the server made at first boot
	// (settings.InstanceID).
	InstanceID string `json:"instance_id"`
	Version    string `json:"version"`
	Users      int64  `json:"users"`
	Repos      int64  `json:"repos"`
	*Clients
	*Errors
	*Environment
	*Activity
	*Upgrade
}

// Clients is the gs clients in use.
type Clients struct {
	// ClientVersions is gs version to the devices seen in the last 7 days
	// whose last API call reported it: at most MaxClientVersions keys,
	// the rest under "other" (ClientVersionsOf).
	ClientVersions map[string]int64 `json:"client_versions"`
}

// Errors is the server's errors in the last 24 hours (errcount.Window).
type Errors struct {
	HTTP5xx            int64 `json:"http_5xx_24h"`
	Panics             int64 `json:"panics_24h"`
	EmailFailures      int64 `json:"email_failures_24h"`
	MirrorPushFailures int64 `json:"mirror_push_failures_24h"`
	// JobErrors is background job to the error lines it logged: at most
	// MaxJobErrors keys, the rest under "other".
	JobErrors map[string]int64 `json:"job_errors_24h"`
}

// Environment is what the server runs on.
type Environment struct {
	// OSArch is runtime.GOOS/runtime.GOARCH.
	OSArch string `json:"os_arch"`
	// PostgresMajor is the database's major version, such as "17".
	PostgresMajor string `json:"postgres_major"`
	// Storage is "disk" for a file:// GITSTACK_OBJSTORE and "s3" for an
	// s3:// one (StorageKind).
	Storage string `json:"storage,omitempty"`
	// Servers is the server processes running on the database now.
	Servers int64 `json:"servers"`
}

// Activity is the last 7 days' use.
type Activity struct {
	ActiveUsers    int64 `json:"active_users_7d"`
	Pushes         int64 `json:"pushes_7d"`
	ReviewsCreated int64 `json:"reviews_created_7d"`
	ReviewsLanded  int64 `json:"reviews_landed_7d"`
}

// Upgrade is how far the install has come.
type Upgrade struct {
	// SchemaVersion is the database's migration versions, app tables,
	// review data and ref store, as "16.5.19".
	SchemaVersion      string `json:"schema_version"`
	DaysSinceFirstBoot int64  `json:"days_since_first_boot"`
}

// Source is where Build reads the payload's values. A nil group func
// leaves that group out.
type Source struct {
	InstanceID  func() string
	Users       func(context.Context) (int64, error)
	Repos       func(context.Context) (int64, error)
	Clients     func(context.Context) (Clients, error)
	Errors      func(context.Context) (Errors, error)
	Environment func(context.Context) (Environment, error)
	Activity    func(context.Context) (Activity, error)
	Upgrade     func(context.Context) (Upgrade, error)
}

// Build is the payload as the server stands now. The users and repos
// counts are the ping: when either cannot be read, Build fails. Any other
// group that cannot be gathered is logged and left out.
func Build(ctx context.Context, src Source) (Payload, error) {
	users, err := src.Users(ctx)
	if err != nil {
		return Payload{}, err
	}
	repos, err := src.Repos(ctx)
	if err != nil {
		return Payload{}, err
	}
	p := Payload{InstanceID: src.InstanceID(), Version: buildinfo.Version, Users: users, Repos: repos}
	p.Clients = gather(ctx, "clients", src.Clients)
	p.Errors = gather(ctx, "errors", src.Errors)
	p.Environment = gather(ctx, "environment", src.Environment)
	p.Activity = gather(ctx, "activity", src.Activity)
	p.Upgrade = gather(ctx, "upgrade", src.Upgrade)
	return p, nil
}

// gather runs one group's func: nil when there is none or it failed.
func gather[T any](ctx context.Context, group string, fn func(context.Context) (T, error)) *T {
	if fn == nil {
		return nil
	}
	v, err := fn(ctx)
	if err != nil {
		log.WarnContext(ctx, "usage ping: a group of fields is left out", "group", group, "err", err)
		return nil
	}
	return &v
}

// JSON is the payload as it goes over the wire, indented for a person to
// read.
func (p Payload) JSON() string {
	b, _ := json.MarshalIndent(p, "", "  ")
	return string(b)
}

// userAgent names the software and its version, nothing about the server
// it runs on.
func userAgent() string { return "gitstack/" + buildinfo.Version }

// maxErrorBody bounds how much of a refusal Send reads back for its error.
const maxErrorBody = 512

// Send posts p to url once, giving up after SendTimeout. The request
// carries the payload, a JSON content type and a User-Agent of
// gitstack/<version>, and nothing else of the server's. The collector's
// 204 (any 2xx) is nil; anything else is an error naming the status and
// the start of the collector's answer. A redirect is not followed. Send
// never retries: the next ping is the next day's.
func Send(ctx context.Context, client *http.Client, url string, p Payload) error {
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent())
	if client == nil {
		client = http.DefaultClient
	}
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noRedirect.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 == 2 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBody))
		return nil
	}
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	return fmt.Errorf("usage ping: collector answered %s: %s", resp.Status, strings.TrimSpace(string(msg)))
}
