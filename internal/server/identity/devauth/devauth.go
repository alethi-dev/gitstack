// Package devauth owns the local-dev / integration-test auth escape
// hatch ("dev_auth"). Every entry point in this package is gated upstream
// on cfg.Auth.DevAuth == true:
//   - POST /auth/dev/login is registered by internal/server/httpapi only
//     when DevAuth is true (route is otherwise unmounted; 404).
//   - The "gitstack-server dev mint-device-token" CLI subcommand refuses
//     to run unless cfg.Auth.DevAuth == true.
//
// Dev-minted users carry GitHubID = 0 as a sentinel — a value that
// users.Store.ByGitHubID never matches. The resulting users coexist with
// real GitHub-OAuth users without colliding on the immutable identity key.
package devauth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// MintDeviceToken upserts a dev user with the given handle (GitHubID = 0
// sentinel), mints a fresh plaintext device token, writes a devices.Device
// row (an agent's token when agent is set, devices.Device.Agent), and
// returns (plaintext, deviceULID).
//
// The device row is the sole source of truth; Bearer/Basic auth resolves
// via devices.Store.ByTokenHash.
//
// Returns an error when the handle is invalid (per users.ValidHandle),
// the device name is empty, or any store write fails.
func MintDeviceToken(ctx context.Context, us users.Store, ds devices.Store, handle, deviceName string, agent bool) (string, string, error) {
	handle = strings.ToLower(strings.TrimSpace(handle))
	if !users.ValidHandle(handle) {
		return "", "", fmt.Errorf("invalid handle %q", handle)
	}
	if strings.TrimSpace(deviceName) == "" {
		return "", "", fmt.Errorf("device name is required")
	}

	plaintext, err := auth.NewDeviceToken()
	if err != nil {
		return "", "", fmt.Errorf("mint token: %w", err)
	}
	hash := auth.HashToken(plaintext)
	now := time.Now().UTC().Format(time.RFC3339)

	u, err := ensureDevUser(ctx, us, handle, now)
	if err != nil {
		return "", "", err
	}

	devULID, err := ulid.New()
	if err != nil {
		return "", "", fmt.Errorf("mint device ulid: %w", err)
	}
	if err := ds.Create(ctx, devices.Device{
		ULID:      devULID,
		UserULID:  u.ULID,
		Name:      deviceName,
		TokenHash: hash,
		CreatedAt: now,
		Agent:     agent,
	}); err != nil {
		return "", "", fmt.Errorf("create device: %w", err)
	}
	return plaintext, devULID, nil
}

// ensureDevUser returns the user with handle, adding one created at
// createdAt when there is none. Dev users have no GitHub account (GitHubID 0).
func ensureDevUser(ctx context.Context, us users.Store, handle, createdAt string) (*users.User, error) {
	if u, ok := us.ByHandle(ctx, handle); ok {
		return u, nil
	}
	uid, err := ulid.New()
	if err != nil {
		return nil, fmt.Errorf("mint user ulid: %w", err)
	}
	fresh := users.User{ULID: uid, Handle: handle, DisplayName: handle, CreatedAt: createdAt}
	if err := us.Add(ctx, fresh); err != nil {
		return nil, fmt.Errorf("add user: %w", err)
	}
	return &fresh, nil
}

// Mint signs u in on this browser: the server's one session mint, which
// every sign-in method ends in (httpapi's mintSession). It returns the user
// as signed in.
type Mint func(w http.ResponseWriter, r *http.Request, u *users.User) (*users.User, error)

// HandleDevLogin returns the POST /auth/dev/login handler. It is closed
// over its dependencies so the httpapi server registers it without
// importing the in-memory state of this package. The route is registered
// only when cfg.Auth.DevAuth == true; with the flag off, the route is
// unmounted (404).
//
// Request body: {"handle": "joel"}. The handler upserts the dev user via
// users.Store.Add when missing (GitHubID = 0 sentinel — this is the
// browser flow, not the CLI flow, so no Bearer is involved), signs it in
// through mint, and returns 200 with {"ulid": "...", "handle": "..."}.
// A disabled account is refused (403 account_disabled).
//
// Dev users carry no sign-in account, so the bootstrap-admin list matches
// them only by ULID; `gitstack-server dev mint-device-token --admin` makes a
// dev admin instead.
func HandleDevLogin(us users.Store, mint Mint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Handle string `json:"handle"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "bad_request", "malformed JSON body")
			return
		}
		handle := strings.ToLower(strings.TrimSpace(body.Handle))
		if !users.ValidHandle(handle) {
			writeErr(w, http.StatusBadRequest, "invalid_handle",
				"handle must be lowercase alphanumeric with optional hyphens")
			return
		}

		u, err := ensureDevUser(r.Context(), us, handle, time.Now().UTC().Format(time.RFC3339))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", "add dev user")
			return
		}
		if u.Disabled {
			writeErr(w, http.StatusForbidden, "account_disabled", "this account is disabled")
			return
		}
		u, err = mint(w, r, u)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", "mint session")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"ulid":   u.ULID,
			"handle": u.Handle,
		})
	}
}

// writeErr writes the canonical JSON error envelope. Kept local so devauth
// has no dependency on internal/server/httpapi.
func writeErr(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{"code": code, "message": msg},
	})
}
