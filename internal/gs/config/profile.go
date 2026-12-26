package config

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Profiles let one machine hold several gs identities. Each profile bundles a
// server URL, the account's handle, and the credential material (session
// token + sidecar token file) for one identity:
//
//	~/.config/gs/
//	  config.toml            # the "default" profile + global default_profile
//	  token                  # the default profile's git-credential token
//	  credential-helper.sh   # shared dispatcher script (see internal/gs/login)
//	  profiles/
//	    <name>/
//	      config.toml        # server, token, handle
//	      token              # this profile's git-credential token
//
// The pre-profile layout is itself the profile named "default": the
// top-level config.toml and token sidecar are read and written exactly as
// before, so an existing installation with no profiles/ dir keeps working
// with zero migration. The legacy file is never relocated; it simply IS the
// default profile.

// DefaultProfileName is the reserved profile name for the legacy top-level
// layout (~/.config/gs/config.toml + token). It always refers to that
// layout; a profiles/default directory is never created.
const DefaultProfileName = "default"

// ProfileEnv is the environment variable naming the profile to act as.
// cmd/gs exports it (set to the resolved profile) before spawning git
// subprocesses so the credential helper answers as the same identity.
const ProfileEnv = "GS_PROFILE"

// RepoPinFile is the file name, inside the repository's common git dir
// (.git/ for a plain checkout), that pins the repo to a profile. It is
// machine-local git state: never committed, never touched by checkouts.
const RepoPinFile = "gs-profile"

// ProfileSource says which selector picked the profile, in resolution
// order: flag > env > repo pin > global default.
type ProfileSource string

const (
	SourceFlag    ProfileSource = "--profile"
	SourceEnv     ProfileSource = "GS_PROFILE"
	SourceRepoPin ProfileSource = "repo pin"
	SourceDefault ProfileSource = "default"
	// SourceTokenEnv marks a LoadResolved result whose token came from
	// GS_TOKEN rather than from the profile.
	SourceTokenEnv ProfileSource = "GS_TOKEN"
)

// TokenEnv and ServerEnv let a machine with no browser (a CI runner, a
// headless server, an integration) use gs without `gs login`: GS_TOKEN is a
// device token or a scoped token, GS_SERVER the server it belongs to.
// GS_SERVER means nothing without GS_TOKEN.
const (
	TokenEnv  = "GS_TOKEN"
	ServerEnv = "GS_SERVER"
)

// ScopedTokenPrefix starts a scoped token (gs token create): one repo,
// read and push to some branches, until it expires. It cannot call the
// account's routes (/me, /devices); GET /api/v1/tokens/self says who it
// acts as.
const ScopedTokenPrefix = "gst_"

// IsScopedToken reports whether token is a scoped token.
func IsScopedToken(token string) bool { return strings.HasPrefix(token, ScopedTokenPrefix) }

// ResolvedProfile is the outcome of profile resolution: which identity
// answers for this invocation and why.
type ResolvedProfile struct {
	Name   string
	Source ProfileSource
	// Dir is the directory holding this profile's config.toml and token
	// sidecar: Dir() itself for the default profile, Dir()/profiles/<name>
	// otherwise.
	Dir string
}

// profileOverride carries the --profile flag value. cmd/gs sets it once at
// startup (before the command tree runs) so config.Load, the choke point
// every command passes through, sees it.
var profileOverride string

// SetProfileOverride records the --profile flag value ("" clears it).
func SetProfileOverride(name string) { profileOverride = name }

// frozenProfile pins the resolution cmd/gs computed once at startup.
// Freezing serves two purposes: subsequent Load calls cannot drift from
// the identity the invocation started with, and — because cmd/gs also
// exports GS_PROFILE for subprocesses — the in-process source attribution
// stays truthful (a repo-pin selection keeps reporting "repo pin" instead
// of rediscovering its own exported env var).
var frozenProfile *ResolvedProfile

// FreezeProfile records the startup resolution; later ResolveProfile
// calls in this process return it verbatim.
func FreezeProfile(p ResolvedProfile) { frozenProfile = &p }

// UnfreezeProfile clears the frozen resolution. Test seam only: production
// code freezes exactly once per process, but tests that exercise
// freezeProfileEnv need to re-resolve within one process.
func UnfreezeProfile() { frozenProfile = nil }

var profileNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// ValidateProfileName rejects names that cannot be a profile: empty, path
// traversal, or characters that would misbehave in a directory name or the
// GS_PROFILE environment variable.
func ValidateProfileName(name string) error {
	if name == "" {
		return fmt.Errorf("profile name is empty")
	}
	if name == "." || name == ".." || !profileNameRE.MatchString(name) {
		return fmt.Errorf("invalid profile name %q (use letters, digits, '.', '_', '-')", name)
	}
	return nil
}

// ProfilesDir returns ~/.config/gs/profiles.
func ProfilesDir() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "profiles"), nil
}

// ProfileDir returns the directory holding the named profile's config and
// token sidecar. The default profile maps to Dir() itself (the legacy
// layout).
func ProfileDir(name string) (string, error) {
	if err := ValidateProfileName(name); err != nil {
		return "", err
	}
	if name == DefaultProfileName {
		return Dir()
	}
	pd, err := ProfilesDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(pd, name), nil
}

// ProfileExists reports whether the named profile has a config.toml on
// disk. The default profile "exists" when the legacy top-level config.toml
// does.
func ProfileExists(name string) (bool, error) {
	dir, err := ProfileDir(name)
	if err != nil {
		return false, err
	}
	_, statErr := os.Stat(filepath.Join(dir, "config.toml"))
	if statErr == nil {
		return true, nil
	}
	if os.IsNotExist(statErr) {
		return false, nil
	}
	return false, statErr
}

// ListProfiles returns the named profiles on disk (directories under
// profiles/ that carry a config.toml), sorted by the filesystem's dir
// order (lexicographic). The default profile is not included; callers
// treat it separately because it may exist as the legacy layout only.
func ListProfiles() ([]string, error) {
	pd, err := ProfilesDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(pd)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		// A hand-made profiles/default dir is unreachable by resolution
		// (ProfileDir maps the reserved name to the top-level layout), so
		// listing it would split-brain every consumer; skip it.
		if e.Name() == DefaultProfileName {
			continue
		}
		if _, err := os.Stat(filepath.Join(pd, e.Name(), "config.toml")); err == nil {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

// unknownProfileError is a hard error: a selector named a profile that does
// not exist. It deliberately does NOT unwrap to fs.ErrNotExist — falling
// through to the default identity when the requested one is missing is the
// exact failure profiles exist to prevent, and callers that treat
// fs.ErrNotExist as "logged out" (whoami/status/logout) must not swallow it.
type unknownProfileError struct {
	name   string
	source ProfileSource
}

// ErrorCode is the --json error code.
func (e *unknownProfileError) ErrorCode() string { return "unknown_profile" }

func (e *unknownProfileError) Error() string {
	msg := fmt.Sprintf("profile %q (from %s) does not exist; run `gs login --profile %s` to create it or `gs auth list` to see known profiles",
		e.name, e.source, e.name)
	if e.source == SourceRepoPin {
		msg += "; or repin this repository with 'gs auth use <name> --repo'"
	}
	return msg
}

// ResolveProfile applies the selection order --profile flag > GS_PROFILE
// env > repo pin > the profile whose server is the repository's origin
// (remote.go) > global default, and verifies the selected profile exists.
// A selector naming a nonexistent profile is a hard error, never a
// fallthrough to the default. wd anchors the repo-pin lookup.
func ResolveProfile(wd string) (ResolvedProfile, error) {
	if frozenProfile != nil {
		return *frozenProfile, nil
	}
	name, source, err := selectProfile(wd, true)
	if err != nil {
		return ResolvedProfile{}, err
	}
	if err := ValidateProfileName(name); err != nil {
		return ResolvedProfile{}, fmt.Errorf("profile (from %s): %w", source, err)
	}
	if name != DefaultProfileName {
		ok, err := ProfileExists(name)
		if err != nil {
			return ResolvedProfile{}, err
		}
		if !ok {
			return ResolvedProfile{}, &unknownProfileError{name: name, source: source}
		}
	}
	dir, err := ProfileDir(name)
	if err != nil {
		return ResolvedProfile{}, err
	}
	return ResolvedProfile{Name: name, Source: source, Dir: dir}, nil
}

// ResolveProfileTarget is ResolveProfile without the existence check: the
// name a profile-creating verb (gs login) should write to. The selection
// order is identical, so `GS_PROFILE=x gs login` creates x rather than
// silently overwriting the default.
func ResolveProfileTarget(wd string) (ResolvedProfile, error) {
	name, source, err := selectProfile(wd, false)
	if err != nil {
		return ResolvedProfile{}, err
	}
	if err := ValidateProfileName(name); err != nil {
		return ResolvedProfile{}, fmt.Errorf("profile (from %s): %w", source, err)
	}
	dir, err := ProfileDir(name)
	if err != nil {
		return ResolvedProfile{}, err
	}
	return ResolvedProfile{Name: name, Source: source, Dir: dir}, nil
}

// selectProfile picks the profile name and its source without validating
// existence. With matchOrigin, a repository whose origin is not the
// default profile's server gets the profile that is (matchRemote).
func selectProfile(wd string, matchOrigin bool) (string, ProfileSource, error) {
	if profileOverride != "" {
		return profileOverride, SourceFlag, nil
	}
	if env := os.Getenv(ProfileEnv); env != "" {
		return env, SourceEnv, nil
	}
	if pin, err := ReadRepoPin(wd); err != nil {
		return "", SourceRepoPin, err
	} else if pin != "" {
		return pin, SourceRepoPin, nil
	}
	def := DefaultProfileName
	if global, err := loadGlobal(); err != nil {
		return "", SourceDefault, err
	} else if global != nil && global.DefaultProfile != "" {
		def = global.DefaultProfile
	}
	if matchOrigin {
		if name, ok, err := matchRemote(wd, def); err != nil {
			return "", SourceRemote, err
		} else if ok {
			return name, SourceRemote, nil
		}
	}
	return def, SourceDefault, nil
}

// loadGlobal reads the top-level config.toml for its global fields
// (default_profile). A missing file is not an error; it returns nil.
func loadGlobal() (*Config, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	cfg, err := LoadFrom(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return cfg, nil
}

// RepoPinPath returns the path of the repo's profile-pin file:
// <git common dir>/gs-profile. The common dir is deliberate: a pin is
// per-repository, shared by every linked worktree of the checkout, because
// the pin answers "who does this checkout act as" and worktrees of one
// clone are one checkout (a per-worktree identity is still available via
// GS_PROFILE). Returns "" (no error) when wd is not inside a git
// repository.
func RepoPinPath(wd string) string {
	// No --path-format=absolute: that flag needs git >= 2.31, and on older
	// git the unknown flag makes rev-parse fail, silently degrading a
	// pinned repo to the default identity. --git-common-dir alone works on
	// any worktree-capable git; it prints a path relative to the cwd when
	// the common dir sits under it (absolute otherwise), so absolutize
	// against wd ourselves.
	out, err := exec.Command("git", "-C", wd, "rev-parse", "--git-common-dir").Output()
	if err != nil {
		return ""
	}
	dir := strings.TrimSpace(string(out))
	if dir == "" {
		return ""
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(wd, dir)
	}
	return filepath.Join(dir, RepoPinFile)
}

// ReadRepoPin returns the profile name the repository containing wd is
// pinned to, or "" when there is no pin (or wd is not in a repository).
func ReadRepoPin(wd string) (string, error) {
	p := RepoPinPath(wd)
	if p == "" {
		return "", nil
	}
	body, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(string(body)), nil
}

// WriteRepoPin pins the repository containing wd to the named profile.
func WriteRepoPin(wd, name string) error {
	if err := ValidateProfileName(name); err != nil {
		return err
	}
	p := RepoPinPath(wd)
	if p == "" {
		return fmt.Errorf("not inside a git repository; --repo pins the current repo")
	}
	return os.WriteFile(p, []byte(name+"\n"), 0o644)
}

// ClearRepoPin removes the repository pin, if any.
func ClearRepoPin(wd string) error {
	p := RepoPinPath(wd)
	if p == "" {
		return fmt.Errorf("not inside a git repository")
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// LoadResolved is Load plus the identity that answered: it resolves the
// profile for the current working directory and reads that profile's
// config. With GS_TOKEN set, the token comes from the environment instead
// (see envTokenConfig).
func LoadResolved() (*Config, ResolvedProfile, error) {
	wd, err := os.Getwd()
	if err != nil {
		return nil, ResolvedProfile{}, err
	}
	p, err := ResolveProfile(wd)
	if tok := os.Getenv(TokenEnv); tok != "" {
		return envTokenConfig(tok, p, err)
	}
	if err != nil {
		return nil, ResolvedProfile{}, err
	}
	cfg, err := LoadFrom(p.Dir)
	if err != nil {
		return nil, p, err
	}
	return cfg, p, nil
}

// TokenFromEnv reports whether GS_TOKEN supplies this invocation's
// credential.
func TokenFromEnv() bool { return os.Getenv(TokenEnv) != "" }

// envTokenConfig builds the config for an invocation with GS_TOKEN set.
// GS_TOKEN wins over every profile selector (--profile, GS_PROFILE, a repo
// pin), the way GH_TOKEN wins over gh's stored login: it is an explicit
// credential, and a headless machine may have no profile at all. The server
// is GS_SERVER, or else the resolved profile's server. The profile still
// supplies the machine's other settings, and its ca_file only while the
// server is the one that file was recorded for. p and perr are the profile
// resolution; a resolution error matters only when the server has to come
// from the profile.
func envTokenConfig(token string, p ResolvedProfile, perr error) (*Config, ResolvedProfile, error) {
	var base *Config
	if perr == nil {
		cfg, err := LoadFrom(p.Dir)
		switch {
		case err == nil:
			base = cfg
		case !errors.Is(err, fs.ErrNotExist):
			perr = err
		}
	}
	server := os.Getenv(ServerEnv)
	if server != "" {
		norm, err := NormalizeServerURL(server)
		if err != nil {
			return nil, ResolvedProfile{}, fmt.Errorf("%s: %w", ServerEnv, err)
		}
		server = norm
	} else {
		if perr != nil {
			return nil, ResolvedProfile{}, fmt.Errorf("%s is set but %s is not, and the profile gs would use for its server failed: %w", TokenEnv, ServerEnv, perr)
		}
		if base == nil || base.Server == "" {
			return nil, ResolvedProfile{}, fmt.Errorf("%s is set but no server is known: set %s to the server the token belongs to", TokenEnv, ServerEnv)
		}
		server = base.Server
	}
	cfg := &Config{}
	if base != nil {
		*cfg = *base
		if normalizedOrRaw(base.Server) != server {
			cfg.CAFile = ""
		}
	}
	cfg.Server, cfg.Token = server, token
	// The recorded handle belongs to the profile's login, not to this token.
	cfg.Handle = ""
	if perr != nil {
		// GS_SERVER answered; a broken selector does not matter here.
		dir, _ := ProfileDir(DefaultProfileName)
		p = ResolvedProfile{Name: DefaultProfileName, Dir: dir}
	}
	p.Source = SourceTokenEnv
	return cfg, p, nil
}

func normalizedOrRaw(raw string) string {
	if n, err := NormalizeServerURL(raw); err == nil {
		return n
	}
	return raw
}

// NormalizeServerURL canonicalizes a server URL the way gs records it:
// lowercase scheme and host, no default port, no trailing slash, query or
// fragment.
func NormalizeServerURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if u.Scheme == "" || u.Host == "" {
		return "", errors.New("server URL needs scheme and host")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	if (u.Scheme == "http" && strings.HasSuffix(u.Host, ":80")) ||
		(u.Scheme == "https" && strings.HasSuffix(u.Host, ":443")) {
		u.Host = strings.SplitN(u.Host, ":", 2)[0]
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}
