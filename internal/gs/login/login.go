package login

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	clientconfig "github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/serverurl"
)

// NormalizeURL is clientconfig.NormalizeServerURL.
func NormalizeURL(raw string) (string, error) { return clientconfig.NormalizeServerURL(raw) }

// Persist writes the credentials for `server` to the default profile
// (~/.config/gs/*) and (unless skipGitConfig) installs a git
// credential.<server>.helper config so `git push` can authenticate
// against the server. Exported so the integration suite can seed
// credentials without driving a browser handshake. The empty-string git
// config entry first resets any inherited credential.helper list (e.g.
// the osxkeychain entry shipped by Xcode's git) so only our helper runs
// for this URL.
func Persist(server, token string, skipGitConfig bool) error {
	home, _ := os.UserHomeDir()
	return PersistProfileAt(home, "", server, token, "", skipGitConfig)
}

// PersistAt is Persist parameterized on $HOME, so tests can seed per-user
// credential trees without mutating the process HOME.
func PersistAt(home, server, token string, skipGitConfig bool) error {
	return PersistProfileAt(home, "", server, token, "", skipGitConfig)
}

// PersistProfileAt writes credentials into the named profile under
// home/.config/gs. profile "" (or "default") targets the legacy top-level
// layout, byte-for-byte where it matters: config.toml plus the token
// sidecar in the same places `gs login` has always written them. A named
// profile gets its own directory (profiles/<name>/) holding its config.toml
// and token sidecar, so identities never share credential material.
//
// The credential-helper script is a single dispatcher at
// ~/.config/gs/credential-helper.sh (helperScript): it answers git only
// with a profile whose server is the one git asks about, preferring the
// profile gs exported in GS_PROFILE. Every login installs it unless a newer
// gs installed a helper of a higher format (installHelperScript), and
// UpgradeHelperScript rewrites an older copy on any gs run.
func PersistProfileAt(home, profile, server, token, handle string, skipGitConfig bool) error {
	norm, err := NormalizeURL(server)
	if err != nil {
		return err
	}
	if profile != "" {
		if err := clientconfig.ValidateProfileName(profile); err != nil {
			return err
		}
	}
	gsDir := filepath.Join(home, ".config", "gs")
	profDir := gsDir
	if profile != "" && profile != clientconfig.DefaultProfileName {
		profDir = filepath.Join(gsDir, "profiles", profile)
	}
	if err := os.MkdirAll(profDir, 0o700); err != nil {
		return err
	}
	cfg := &clientconfig.Config{Server: norm, Token: token, Handle: handle}
	if existing, err := clientconfig.LoadFrom(profDir); err == nil && existing != nil {
		cfg.Update = existing.Update // keep the user's [update] preference
		// The top-level config carries global fields a login must not eat.
		cfg.DefaultProfile = existing.DefaultProfile
		if handle == "" {
			cfg.Handle = existing.Handle
		}
		// A CA file belongs to the server it was recorded for; dropping it
		// on a re-login would send gs back to the OS verifier.
		if existing.Server == norm {
			cfg.CAFile = existing.CAFile
		}
	}
	if err := clientconfig.SaveAt(profDir, cfg); err != nil {
		return err
	}
	if err := installHelperScript(home); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(profDir, "token"), []byte(token), 0o600); err != nil {
		return err
	}
	if skipGitConfig {
		return nil
	}
	key := "credential." + norm + ".helper"
	_ = exec.Command("git", "config", "--global", "--unset-all", key).Run()
	if out, err := exec.Command("git", "config", "--global", "--add", key, "").CombinedOutput(); err != nil {
		return fmt.Errorf("git config: %w\n%s", err, out)
	}
	if out, err := exec.Command("git", "config", "--global", "--add", key, "!"+helperScriptPath(home)).CombinedOutput(); err != nil {
		return fmt.Errorf("git config: %w\n%s", err, out)
	}
	return nil
}

// SetProfileCAFile records caFile as the CA the named profile under
// home/.config/gs trusts for its server ("" clears it); see
// clientconfig.Config.CAFile. The profile must already exist. The path is
// stored absolute so gs finds it from any working directory.
func SetProfileCAFile(home, profile, caFile string) error {
	if profile != "" {
		if err := clientconfig.ValidateProfileName(profile); err != nil {
			return err
		}
	}
	profDir := filepath.Join(home, ".config", "gs")
	if profile != "" && profile != clientconfig.DefaultProfileName {
		profDir = filepath.Join(profDir, "profiles", profile)
	}
	cfg, err := clientconfig.LoadFrom(profDir)
	if err != nil {
		return err
	}
	if caFile != "" {
		if caFile, err = filepath.Abs(caFile); err != nil {
			return err
		}
	}
	cfg.CAFile = caFile
	return clientconfig.SaveAt(profDir, cfg)
}

// BrowserOption tunes a BrowserHandshake call. Production callers pass
// nothing (defaults are fine); tests inject the browser-open hook + a
// tight poll interval/deadline so they don't sleep for seconds.
type BrowserOption func(*browserConfig)

type browserConfig struct {
	open          func(url string) error
	pollInterval  time.Duration
	pollDeadline  time.Duration
	skipGitConfig bool
	profile       string
	out           io.Writer
	agent         bool
}

// WithBrowserOpen overrides the function used to launch a browser at
// the server-supplied URL. Production default opens via `open`
// (macOS) / `xdg-open` (linux); on failure (no graphical environment)
// the CLI prints the URL and keeps polling.
func WithBrowserOpen(f func(url string) error) BrowserOption {
	return func(c *browserConfig) { c.open = f }
}

// WithPollInterval sets the gap between successive POST /claim calls.
// Default 2s; tests use single-digit ms.
func WithPollInterval(d time.Duration) BrowserOption {
	return func(c *browserConfig) { c.pollInterval = d }
}

// WithPollDeadline sets the total time the CLI will poll before giving
// up. Default 10m, matching the server's handshake TTL; tests use
// 50ms.
func WithPollDeadline(d time.Duration) BrowserOption {
	return func(c *browserConfig) { c.pollDeadline = d }
}

// WithSkipGitConfig disables global `git config` mutation. For tests.
func WithSkipGitConfig() BrowserOption {
	return func(c *browserConfig) { c.skipGitConfig = true }
}

// WithOutput sends what the login prints (the code, the URL) to w instead
// of stdout. For tests.
func WithOutput(w io.Writer) BrowserOption {
	return func(c *browserConfig) { c.out = w }
}

// WithAgent asks the server for an agent's token: what is pushed or
// approved with it counts as an agent's.
func WithAgent() BrowserOption {
	return func(c *browserConfig) { c.agent = true }
}

// WithProfile persists the minted credentials into the named auth profile
// instead of the default one, leaving every other profile untouched.
func WithProfile(name string) BrowserOption {
	return func(c *browserConfig) { c.profile = name }
}

// BrowserHandshake is the `gs login` browser-handshake flow:
//  1. Generate a 32-byte random verifier; challenge = sha256_hex(verifier).
//  2. POST {server}/api/v1/auth/cli/begin with (challenge, deviceName,
//     and agent with WithAgent).
//  3. Print the returned user_code, which the browser asks for before it
//     approves (a server from before codes sends none), then print the
//     returned browser_url and attempt to open it.
//  4. Poll POST /api/v1/auth/cli/claim every pollInterval until the
//     server returns 200 (success), 401 (proof mismatch — abort), 404
//     (expired — abort), 410 (denied, or locked by wrong codes, in the
//     browser — abort), or the pollDeadline elapses.
//  5. On success, persist {server, token, handle} via PersistProfileAt
//     (which writes the selected profile's config.toml + token file and
//     the credential-helper sidecar).
//
// Returns nil on success; an error explaining the failure mode
// otherwise. The token is never returned to the caller — it is
// persisted to disk and consumed via clientconfig.Load by the rest of
// the CLI.
func BrowserHandshake(server, deviceName string, opts ...BrowserOption) error {
	cfg := browserConfig{}
	for _, opt := range opts {
		opt(&cfg)
	}
	server, token, handle, err := Handshake(server, deviceName, opts...)
	if err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	return PersistProfileAt(home, cfg.profile, server, token, handle, cfg.skipGitConfig)
}

// Handshake runs the same browser device-auth flow as BrowserHandshake but
// returns the normalized server URL, minted device token, and the account
// handle WITHOUT persisting anything. gs uses BrowserHandshake (which
// persists to ~/.config/gs); gsadmin uses Handshake to store the token in
// its own multi-environment config instead.
func Handshake(server, deviceName string, opts ...BrowserOption) (string, string, string, error) {
	if server == "" || deviceName == "" {
		return "", "", "", errors.New("login: server and device name are required")
	}
	cfg := browserConfig{
		open:         defaultBrowserOpen,
		pollInterval: 2 * time.Second,
		pollDeadline: 10 * time.Minute,
		out:          os.Stdout,
	}
	for _, opt := range opts {
		opt(&cfg)
	}

	server, err := NormalizeURL(server)
	if err != nil {
		return "", "", "", err
	}

	verifier, err := randomVerifier()
	if err != nil {
		return "", "", "", fmt.Errorf("mint verifier: %w", err)
	}
	challenge := sha256HexHandshake(verifier)

	beginBody := map[string]any{
		"code_challenge": challenge,
		"device_name":    deviceName,
	}
	if cfg.agent {
		beginBody["agent"] = true
	}
	beginResp, err := postJSON(server+"/api/v1/auth/cli/begin", beginBody)
	if err != nil {
		return "", "", "", fmt.Errorf("begin: %w", err)
	}
	var begin struct {
		HandshakeID string `json:"handshake_id"`
		BrowserURL  string `json:"browser_url"`
		// UserCode is the code the confirm page asks for before it
		// approves. A server from before codes sends none.
		UserCode string `json:"user_code"`
	}
	if err := json.Unmarshal(beginResp, &begin); err != nil {
		return "", "", "", fmt.Errorf("decode begin: %w", err)
	}
	out := cfg.out
	if begin.UserCode != "" {
		fmt.Fprintf(out, "Enter this code in your browser: %s\n\n", render.SafeLine(begin.UserCode))
	}
	if urlErr := serverurl.CheckPage(server, begin.BrowserURL); urlErr != nil {
		// The server chose this URL; gs hands it to the system's opener
		// only when it is a web page on the server itself.
		fmt.Fprintf(out, "The server asked gs to open this URL:\n\n  %s\n\n", render.SafeLine(begin.BrowserURL))
		fmt.Fprintf(out, "gs did not open it: %v. Check that it is a page of %s before you open it yourself.\n\n", urlErr, server)
	} else {
		fmt.Fprintf(out, "Open this URL in your browser:\n\n  %s\n\n", begin.BrowserURL)
		if openErr := cfg.open(begin.BrowserURL); openErr != nil {
			fmt.Fprintf(out, "(could not auto-open: %v - copy the URL above)\n", openErr)
		}
	}

	deadline := time.Now().Add(cfg.pollDeadline)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()

	type claimResp struct {
		Token string `json:"token"`
		User  struct {
			ULID, Handle, DisplayName string
		} `json:"user"`
	}
	var got claimResp
poll:
	for {
		raw, status, err := postJSONStatus(ctx,
			server+"/api/v1/auth/cli/claim",
			map[string]string{
				"handshake_id":  begin.HandshakeID,
				"code_verifier": verifier,
			})
		if err != nil {
			// The deadline fired during the request: report the
			// friendly timeout, not the raw transport error.
			if ctx.Err() != nil {
				return "", "", "", fmt.Errorf("login timed out after %s; run login again", cfg.pollDeadline)
			}
			// Transient transport error (DNS blip, TCP reset, server
			// restart mid-poll). Sleep and retry rather than aborting
			// the whole 10-minute window on the first hiccup.
			select {
			case <-ctx.Done():
				return "", "", "", fmt.Errorf("login timed out after %s; run login again", cfg.pollDeadline)
			case <-time.After(cfg.pollInterval):
			}
			continue
		}
		switch status {
		case http.StatusOK:
			if err := json.Unmarshal(raw, &got); err != nil {
				return "", "", "", fmt.Errorf("decode claim: %w", err)
			}
			break poll
		case http.StatusTooEarly:
			// pending — keep polling.
		case http.StatusUnauthorized:
			return "", "", "", fmt.Errorf("login failed: proof mismatch (server rejected verifier)")
		case http.StatusNotFound:
			return "", "", "", fmt.Errorf("login failed: handshake expired or already claimed")
		case http.StatusGone:
			// Denied on the server's confirm page, or locked there by
			// too many wrong codes.
			if errorCode(raw) == "handshake_locked" {
				return "", "", "", errors.New("too many wrong codes were typed in the browser; run login again")
			}
			return "", "", "", errors.New("login denied in the browser; run login again to retry")
		default:
			return "", "", "", fmt.Errorf("claim: unexpected status %d: %s", status, render.SafeLine(string(raw)))
		}
		select {
		case <-ctx.Done():
			return "", "", "", fmt.Errorf("login timed out after %s; run login again", cfg.pollDeadline)
		case <-time.After(cfg.pollInterval):
		}
	}

	return server, got.Token, got.User.Handle, nil
}

// errorCode is the code of an API error body ({"error":{"code":...}}), ""
// when raw is not one.
func errorCode(raw []byte) string {
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return ""
	}
	return body.Error.Code
}

// defaultBrowserOpen runs `open` on macOS, `xdg-open` on linux. Errors
// are propagated to the caller (which prints them but does not abort).
func defaultBrowserOpen(rawURL string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", rawURL)
	case "linux":
		cmd = exec.Command("xdg-open", rawURL)
	default:
		return fmt.Errorf("no browser-open helper for GOOS=%s", runtime.GOOS)
	}
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	return cmd.Start()
}

// randomVerifier returns a base64url-encoded 32-byte random verifier.
// Matches the entropy used by Phase D's randomState helper.
func randomVerifier() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// sha256HexHandshake returns sha256_hex(s). Wrapper named to avoid
// collision with any sha256_hex helper elsewhere in this package.
func sha256HexHandshake(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// postJSON POSTs body as JSON and returns the response bytes on a 2xx
// status, or an error otherwise. Used by Begin (no retries needed).
func postJSON(url string, body any) ([]byte, error) {
	raw, status, err := postJSONStatus(context.Background(), url, body)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("status %d: %s", status, render.SafeLine(string(raw)))
	}
	return raw, nil
}

// postJSONStatus POSTs body as JSON and returns (raw, status, err).
// Used by Claim so the caller can branch on 425 / 401 / 404 / 200.
func postJSONStatus(ctx context.Context, url string, body any) ([]byte, int, error) {
	buf, err := json.Marshal(body)
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := gshttp.Client().Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, res.StatusCode, err
	}
	return raw, res.StatusCode, nil
}
