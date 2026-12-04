package login

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"

	clientconfig "github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
)

// Logout revokes EVERY device the caller owns (server-side via
// DELETE /api/v1/devices/{ulid}) and removes one profile's local
// credentials. profile "" targets the profile the invocation resolves to
// (--profile flag > GS_PROFILE > repo pin > default) — with nothing
// selecting one, that is the default profile, i.e. today's behavior.
// Idempotent: returns nil when the profile's local state is absent or when
// individual device deletes return 404 (already revoked). It also removes
// the credential.<server>.helper entry its login added to the global git
// config, unless another profile still uses that server.
//
// Deletes ALL devices, not just "this one", by design: it avoids storing a
// per-device ULID on disk. Per-device revocation lives in the
// /settings/devices UI.
func Logout(profile string) error {
	var target clientconfig.ResolvedProfile
	if profile != "" {
		dir, err := clientconfig.ProfileDir(profile)
		if err != nil {
			return err
		}
		target = clientconfig.ResolvedProfile{Name: profile, Source: clientconfig.SourceFlag, Dir: dir}
	} else {
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		// Resolution errors propagate: GS_PROFILE (or a pin) naming a
		// nonexistent profile must not degrade into a logout of the
		// default identity.
		target, err = clientconfig.ResolveProfile(wd)
		if err != nil {
			return err
		}
	}
	cfg, err := clientconfig.LoadFrom(target.Dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || os.IsNotExist(err) {
			return nil // no local state; nothing to do
		}
		return err
	}
	// Best-effort server-side revoke; transport errors propagate so
	// the user sees them. Per-device 404s are tolerated.
	if cfg.Token != "" && cfg.Server != "" {
		if err := revokeMyDevices(cfg.Server, cfg.Token); err != nil {
			return err
		}
	}
	server := cfg.Server
	if err := clearProfile(target, cfg); err != nil {
		return err
	}
	// The profile is gone; take its git credential helper with it unless
	// another profile still signs in to the same server. A failure here
	// does not undo the logout, so it is a warning, not an error.
	if err := forgetServerHelper(server); err != nil {
		fmt.Fprintf(os.Stderr, "warning: signed out, but could not remove the git credential helper for %s: %v\n"+
			"run `gs auth prune` to remove it\n", server, err)
	}
	return nil
}

// clearProfile removes target's local credentials (cfg is its config).
func clearProfile(target clientconfig.ResolvedProfile, cfg *clientconfig.Config) error {
	if target.Name != clientconfig.DefaultProfileName {
		if err := os.RemoveAll(target.Dir); err != nil {
			return err
		}
		return clearGlobalDefaultIfPointsTo(target.Name)
	}
	// Default profile: clear the legacy top-level files. When the config
	// carries global state that must survive (a default_profile pointer or
	// named profiles on disk), rewrite it without credentials instead of
	// deleting it.
	_ = os.Remove(filepath.Join(target.Dir, "token"))
	named, _ := clientconfig.ListProfiles()
	if cfg.DefaultProfile == "" && len(named) == 0 {
		// Pure pre-profile state: remove the file, exactly today's behavior.
		_ = os.Remove(filepath.Join(target.Dir, "config.toml"))
		return nil
	}
	cfg.Server, cfg.Token, cfg.Handle = "", "", ""
	return clientconfig.SaveAt(target.Dir, cfg)
}

// clearGlobalDefaultIfPointsTo drops the global default_profile pointer
// when it names the profile that was just removed, so bare gs invocations
// fall back to the default profile instead of hard-erroring on a ghost.
func clearGlobalDefaultIfPointsTo(name string) error {
	dir, err := clientconfig.Dir()
	if err != nil {
		return err
	}
	global, err := clientconfig.LoadFrom(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if global.DefaultProfile != name {
		return nil
	}
	global.DefaultProfile = ""
	return clientconfig.SaveAt(dir, global)
}

func revokeMyDevices(server, token string) error {
	// 1. /api/v1/me — sanity check the token. ONLY swallow a 401 (the
	//    token is already invalid; nothing to revoke). Any other error
	//    — transport failure, DNS blip, 5xx — propagates so a silent
	//    "logout succeeded" doesn't leave a live token server-side.
	_, status, err := getBearerStatus(context.Background(), server+"/api/v1/me", token)
	if err != nil {
		return fmt.Errorf("verify token: %w", err)
	}
	if status == http.StatusUnauthorized {
		return nil
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("verify token: status %d", status)
	}
	// 2. /api/v1/devices — list the caller's devices.
	raw, err := getBearer(context.Background(), server+"/api/v1/devices", token)
	if err != nil {
		return fmt.Errorf("list devices: %w", err)
	}
	var devs []struct {
		ULID string `json:"ulid"`
	}
	if err := json.Unmarshal(raw, &devs); err != nil {
		return fmt.Errorf("decode devices: %w", err)
	}
	for _, d := range devs {
		req, _ := http.NewRequest(http.MethodDelete, server+"/api/v1/devices/"+d.ULID, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := gshttp.Client().Do(req)
		if err != nil {
			return fmt.Errorf("delete device %s: %w", d.ULID, err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusNoContent && res.StatusCode != http.StatusNotFound {
			return fmt.Errorf("delete device %s: status %d", d.ULID, res.StatusCode)
		}
	}
	return nil
}

func getBearer(ctx context.Context, url, token string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := gshttp.Client().Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("status %d: %s", res.StatusCode, raw)
	}
	return raw, nil
}

// getBearerStatus is getBearer's status-aware sibling: it returns the
// HTTP status alongside the body so callers can distinguish 401
// ("token invalid - fine to swallow") from transport/5xx errors that
// should propagate.
func getBearerStatus(ctx context.Context, url, token string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := gshttp.Client().Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return raw, res.StatusCode, nil
}
