package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	toml "github.com/pelletier/go-toml/v2"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
)

type Config struct {
	Server string `toml:"server"`
	Token  string `toml:"token"`
	// Handle is the account handle this config authenticates as, recorded
	// at login so `gs auth list` can name identities without a network
	// round-trip. Configs written before profiles existed lack it.
	Handle string `toml:"handle,omitempty"`
	// CAFile, when set, is a PEM file of the only CA certificates this
	// profile trusts for Server. gs verifies the server against it in pure
	// Go, never through the OS verifier, and points git at it for Server's
	// URL (http.<server>/.sslCAInfo). `mage sandbox up`/`reload` set it to
	// mkcert's root CA on an https dev sandbox's profiles, so gs and git
	// work inside agent sandboxes that block the macOS trust service.
	CAFile string `toml:"ca_file,omitempty"`
	// DefaultProfile names the profile bare gs invocations act as when no
	// --profile flag, GS_PROFILE env, or repo pin selects one. Only
	// meaningful in the top-level (global) config.toml; empty means the
	// legacy "default" profile.
	DefaultProfile string        `toml:"default_profile,omitempty"`
	Update         *UpdateConfig `toml:"update,omitempty"`
	Skill          *SkillConfig  `toml:"skill,omitempty"`
}

// SkillConfig is the [skill] section. AutoRefresh = false stops gs from
// rewriting an out-of-date agent skill it installed; gs then only reminds.
// A pointer so an unset value means the default (on).
type SkillConfig struct {
	AutoRefresh *bool `toml:"auto_refresh,omitempty"`
}

// UpdateConfig is the [update] section: it holds the client's update-nudge
// preference. Nudge is a Go duration ("24h", "168h") or "never"; empty means
// the default cadence. A pointer with omitempty so a config with no [update]
// section round-trips byte-for-byte.
type UpdateConfig struct {
	Nudge string `toml:"nudge,omitempty"`
}

const DefaultServer = "https://gitstack.sh"

// Dir returns the gs config directory (~/.config/gs).
func Dir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "gs"), nil
}

// notLoggedInError reports a missing client config with a friendly "run
// gs login" message. It unwraps to fs.ErrNotExist so callers that treat an
// absent config as "logged out" (gs logout/status/whoami) keep detecting it
// via errors.Is, while auth-requiring commands surface the message.
type notLoggedInError struct{ path string }

func (e *notLoggedInError) Error() string {
	return fmt.Sprintf("not logged in; run `gs login` first (no config at %s)", e.path)
}

func (e *notLoggedInError) Unwrap() error { return fs.ErrNotExist }

// ErrorCode is the --json error code.
func (e *notLoggedInError) ErrorCode() string { return clierr.CodeNotSignedIn }

// Load reads the config of the profile that answers for the current
// working directory (see ResolveProfile: --profile flag > GS_PROFILE env >
// repo pin > global default). With nothing selecting a profile this reads
// the legacy top-level config.toml exactly as before profiles existed.
// Every command flows through here, so profile resolution applies
// uniformly.
func Load() (*Config, error) {
	cfg, _, err := LoadResolved()
	return cfg, err
}

// LoadFrom reads config.toml out of an explicit gs dir. Load is LoadFrom over
// the default Dir().
func LoadFrom(gsDir string) (*Config, error) {
	p := filepath.Join(gsDir, "config.toml")
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, &notLoggedInError{path: p}
		}
		return nil, fmt.Errorf("read client config: %w", err)
	}
	var cfg Config
	if err := toml.Unmarshal(data, &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// SaveAt writes config.toml into gsDir (typically $HOME/.config/gs).
func SaveAt(gsDir string, cfg *Config) error {
	if err := os.MkdirAll(gsDir, 0o700); err != nil {
		return err
	}
	body, err := toml.Marshal(cfg)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(gsDir, "config.toml"), body, 0o600)
}
