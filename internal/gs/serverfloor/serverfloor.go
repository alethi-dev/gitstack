// Package serverfloor is gs's floor on the server: before a command talks
// to a server, Require refuses one older than buildinfo.MinServer with
// server_upgrade_required. It reads the version gs last recorded for the
// server (servers.json, internal/gs/serverstate) and asks the server's
// public health endpoint when nothing was recorded in the last hour, or
// when what was recorded is below the floor, so an admin's upgrade takes
// effect at once.
//
// A dev server (an unstamped "dev" build) and a server build ID from before
// release stamping ("2026.10.18-05db118", which compares as very new) pass,
// as does a server that cannot be asked: the command then fails on its own,
// with its own words. The floor is about compatibility, not security; the
// server writes its own version header.
package serverfloor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/serverstate"
	"github.com/alethi-dev/gitstack/internal/protocol"
)

// Code is the --json error code of a refusal.
const Code = "server_upgrade_required"

// Error is the refusal: the server runs a version below the floor.
type Error struct {
	Server  string // the server's URL
	Version string // what it runs
	Floor   string // the oldest this gs talks to
}

// ErrorCode implements clierr.Coder.
func (e *Error) ErrorCode() string { return Code }

// Error talks to the person running gs: the fix is the server admin's, so
// it carries no "next:" line and the --json hint stays empty.
func (e *Error) Error() string {
	return fmt.Sprintf("the server at %s runs GitStack %s, and this gs (%s) needs a server running %s or newer. "+
		"Ask the server's admin to upgrade it",
		e.Server, e.Version, buildinfo.Version, e.Floor)
}

// IsRefusal reports whether err is (or wraps) a refusal, which callers
// that otherwise swallow errors pass through.
func IsRefusal(err error) bool {
	var e *Error
	return errors.As(err, &e)
}

// maxAge is how long a recorded version is trusted before Require asks the
// server again.
const maxAge = time.Hour

// probeTimeout bounds the health call, so a slow server delays a command by
// at most this much before the command's own call.
const probeTimeout = 5 * time.Second

// Checker holds Require's inputs; the zero value is not usable, use New.
type Checker struct {
	Floor string           // buildinfo.MinServer
	Path  string           // servers.json
	Now   func() time.Time // the clock
	// Probe asks the server at serverURL for its version.
	Probe func(ctx context.Context, serverURL string) (string, error)
}

// New is the production checker: the compiled-in floor, the user's
// servers.json, the real clock and a health call.
func New() Checker {
	return Checker{Floor: buildinfo.MinServer, Path: serverstate.DefaultPath(), Now: time.Now, Probe: Probe}
}

// Require returns a *Error when the server at serverURL runs a version
// below the floor, and nil when it does not, when its version is unknown,
// or when there is no server. It never hides another error as a refusal:
// a gs the server itself refuses gets that *gshttp.OutdatedError instead.
func (c Checker) Require(ctx context.Context, serverURL string) error {
	if strings.TrimSpace(serverURL) == "" {
		return nil
	}
	e := serverstate.Get(c.Path, serverURL)
	fresh := e.Version != "" && c.Now().Sub(e.SeenAt) < maxAge
	if fresh && protocol.Compare(e.Version, c.Floor) >= 0 {
		return nil
	}
	// Nothing recent, or a recorded version below the floor: ask again
	// before refusing, so an upgrade counts as soon as it is live.
	v, err := c.Probe(ctx, serverURL)
	var outdated *gshttp.OutdatedError
	if errors.As(err, &outdated) {
		return err
	}
	if err != nil || v == "" {
		return nil
	}
	serverstate.Update(c.Path, serverURL, func(e *serverstate.Entry) {
		e.Version, e.SeenAt = v, c.Now().UTC()
	})
	if protocol.Compare(v, c.Floor) < 0 {
		return &Error{Server: strings.TrimRight(serverURL, "/"), Version: v, Floor: c.Floor}
	}
	return nil
}

// Probe asks the server's public health endpoint for its version: the
// X-GS-Server-Version header, "" when it sends none gs accepts.
func Probe(ctx context.Context, serverURL string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(serverURL, "/")+"/api/v1/health", nil)
	if err != nil {
		return "", err
	}
	res, err := gshttp.Client().Do(req)
	if err != nil {
		return "", err
	}
	res.Body.Close()
	return gshttp.HeaderVersion(res.Header, protocol.HeaderServer), nil
}
