// Package config holds gsadmin's multi-environment configuration. Unlike the
// gs client (one server + token), gsadmin addresses several deployments
// (prod, dev, ...) selected with --env, each carrying the server URL, an admin
// device token, and PostHog read credentials for the errors/events commands.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	toml "github.com/pelletier/go-toml/v2"
)

// Env is one addressable environment.
type Env struct {
	// Server is the GitStack base URL (e.g. https://gitstack.sh).
	Server string `toml:"server,omitempty"`
	// Token is the admin device token presented as a Bearer credential.
	Token string `toml:"token,omitempty"`
	// CAFile, when set, is the only CA the server's certificate is checked
	// against (the local sandbox's mkcert root CA), as a gs auth profile's
	// ca_file is.
	CAFile string `toml:"ca_file,omitempty"`
	// PostHogProject is the numeric PostHog project id queried for errors/events.
	PostHogProject string `toml:"posthog_project,omitempty"`
	// PostHogKey is the operator's personal API key (read scope).
	PostHogKey string `toml:"posthog_key,omitempty"`
	// PostHogHost is the PostHog API base; defaults to PostHog Cloud US.
	PostHogHost string `toml:"posthog_host,omitempty"`
}

// DefaultPostHogHost is the PostHog Cloud US API base used when an env leaves
// posthog_host unset.
const DefaultPostHogHost = "https://us.posthog.com"

// File is the on-disk gsadmin config: named environments plus the default.
type File struct {
	DefaultEnv string         `toml:"default_env,omitempty"`
	Envs       map[string]Env `toml:"env"`
}

// PathEnv names a config file to use instead of the default, as the
// local sandbox's gsadmin wrapper does.
const PathEnv = "GSADMIN_CONFIG"

// Path returns $GSADMIN_CONFIG when set, else ~/.config/gsadmin/config.toml.
func Path() (string, error) {
	if p := os.Getenv(PathEnv); p != "" {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "gsadmin", "config.toml"), nil
}

// Load reads and parses the config file. A missing file yields an empty File
// (not an error) so first-run commands can give a helpful "configure an env"
// message instead of a read error.
func Load() (*File, error) {
	p, err := Path()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return &File{Envs: map[string]Env{}}, nil
		}
		return nil, fmt.Errorf("read gsadmin config: %w", err)
	}
	var f File
	if err := toml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parse gsadmin config %s: %w", p, err)
	}
	if f.Envs == nil {
		f.Envs = map[string]Env{}
	}
	return &f, nil
}

// Save writes the config to Path with 0600 perms.
func Save(f *File) error {
	p, err := Path()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	body, err := toml.Marshal(f)
	if err != nil {
		return err
	}
	return os.WriteFile(p, body, 0o600)
}

// Resolve selects an environment by name, falling back to default_env, then to
// the sole env when exactly one is configured. It returns the chosen name and
// its Env, or an actionable error naming the available environments.
func (f *File) Resolve(name string) (string, Env, error) {
	if name == "" {
		name = f.DefaultEnv
	}
	if name == "" {
		switch len(f.Envs) {
		case 0:
			return "", Env{}, fmt.Errorf("no environments configured in %s; add an [env.<name>] section", mustPath())
		case 1:
			for only := range f.Envs {
				name = only
			}
		default:
			return "", Env{}, fmt.Errorf("multiple environments configured (%s); pass --env or set default_env", f.names())
		}
	}
	env, ok := f.Envs[name]
	if !ok {
		return "", Env{}, fmt.Errorf("unknown environment %q; configured: %s", name, f.names())
	}
	return name, env, nil
}

// names lists configured environment names, sorted, for error messages.
func (f *File) names() string {
	if len(f.Envs) == 0 {
		return "(none)"
	}
	out := make([]string, 0, len(f.Envs))
	for n := range f.Envs {
		out = append(out, n)
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

func mustPath() string {
	p, err := Path()
	if err != nil {
		return "~/.config/gsadmin/config.toml"
	}
	return p
}
