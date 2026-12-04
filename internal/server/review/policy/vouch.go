package policy

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	toml "github.com/pelletier/go-toml/v2"
)

// The [vouch] table of .gitstack/policy.toml: who may file issues and send
// lane stacks (docs/design/2026-11-24-vouch.md). Without the table nothing
// is gated.

// The surfaces [vouch] require names.
const (
	// VouchIssues: filing an issue.
	VouchIssues = "issues"
	// VouchLanes: pushing or changing a stack in a lane.
	VouchLanes = "lanes"
)

// VouchFile is the trust list's default name, read at the repo's root and
// then under .github, as Vouch's CLI looks for it.
const VouchFile = "VOUCHED.td"

// VouchWritePath is where a repo with no trust list gets its first one,
// where Vouch's GitHub actions read it.
const VouchWritePath = ".github/" + VouchFile

// VouchDefaultPaths are where the trust list is read when [vouch] names no
// file, in order.
var VouchDefaultPaths = []string{VouchFile, VouchWritePath}

// MaxDenounceFrom bounds [vouch] denounce_from.
const MaxDenounceFrom = 10

// Vouch is the [vouch] table in force.
type Vouch struct {
	// Require are the surfaces an account without write needs a vouch
	// for, VouchIssues and VouchLanes. Empty gates neither and refuses
	// only denounced accounts. Unset in the file means lanes only, so
	// unvouched people can still file issues (which is one way to ask).
	Require []string
	// RequireSet: the file sets require (Render writes it either way).
	RequireSet bool
	// File is the trust list's path; "" reads VouchDefaultPaths.
	File string
	// Request is where an unvouched person asks: an issue of the repo by
	// its reference ("I12", "#12"), or an https URL; "" for nowhere.
	Request string
	// DenounceFrom are other public repos on this server, "ns/name",
	// whose denounces apply here.
	DenounceFrom []string
}

// Requires reports whether surface needs a vouch.
func (v Vouch) Requires(surface string) bool { return slices.Contains(v.Require, surface) }

// Paths are where the trust list is read, in order: the file [vouch]
// names, else VouchDefaultPaths.
func (v Vouch) Paths() []string {
	if v.File != "" {
		return []string{v.File}
	}
	return VouchDefaultPaths
}

// closedVouch is the gate an unreadable [vouch] table leaves: both
// surfaces need a vouch, with the list read from the default places.
func closedVouch() Vouch { return Vouch{Require: []string{VouchIssues, VouchLanes}} }

// defaultRequire is what a [vouch] table without require gates: lanes
// only.
func defaultRequire() []string { return []string{VouchLanes} }

type vouchConfig struct {
	Require      *[]string `toml:"require"`
	File         *string   `toml:"file"`
	Request      *string   `toml:"request"`
	DenounceFrom []string  `toml:"denounce_from"`
}

// validate checks the table's values, the way parsePolicy checks every
// other table.
func (c vouchConfig) validate() error {
	if c.Require != nil {
		seen := map[string]bool{}
		for _, s := range *c.Require {
			if s != VouchIssues && s != VouchLanes {
				return fmt.Errorf("vouch.require: %q is not %q or %q", s, VouchIssues, VouchLanes)
			}
			if seen[s] {
				return fmt.Errorf("vouch.require: %q is listed twice", s)
			}
			seen[s] = true
		}
	}
	if c.File != nil {
		if err := validRepoFile(*c.File); err != nil {
			return fmt.Errorf("vouch.file: %w", err)
		}
	}
	if c.Request != nil {
		if err := validVouchRequest(*c.Request); err != nil {
			return fmt.Errorf("vouch.request: %w", err)
		}
	}
	if len(c.DenounceFrom) > MaxDenounceFrom {
		return fmt.Errorf("vouch.denounce_from: at most %d repositories, got %d", MaxDenounceFrom, len(c.DenounceFrom))
	}
	for _, r := range c.DenounceFrom {
		if !validRepoName(r) {
			return fmt.Errorf("vouch.denounce_from: %q is not a repository like \"acme/shared-trust\"", r)
		}
	}
	return nil
}

// ValidateVouch checks v as a [vouch] table holding it would be checked,
// for a caller about to write one.
func ValidateVouch(v Vouch) error {
	req := slices.Clone(v.Require)
	cfg := vouchConfig{Require: &req, DenounceFrom: v.DenounceFrom}
	if v.File != "" {
		cfg.File = &v.File
	}
	if v.Request != "" {
		cfg.Request = &v.Request
	}
	return cfg.validate()
}

func (c vouchConfig) resolve() Vouch {
	v := Vouch{Require: defaultRequire()}
	if c.Require != nil {
		v.Require, v.RequireSet = slices.Clone(*c.Require), true
	}
	if c.File != nil {
		v.File = *c.File
	}
	if c.Request != nil {
		v.Request = *c.Request
	}
	v.DenounceFrom = c.DenounceFrom
	return v
}

// vouchHeader finds a [vouch] table header in a file too broken to parse.
var vouchHeader = regexp.MustCompile(`(?m)^[ \t]*\[[ \t]*vouch[ \t]*\]`)

// vouchFromBody reads [vouch] from a policy.toml on its own, so a mistake
// elsewhere in the file (which drops every other rule) never opens the
// gate, as lenientGitHubManaged keeps the managed branches. has reports a
// table; err, that the table (or a file too broken to tell) is invalid,
// in which case v is the closed gate.
func vouchFromBody(body []byte) (v Vouch, has bool, err error) {
	if body == nil {
		return Vouch{}, false, nil
	}
	var top map[string]any
	if uerr := toml.Unmarshal(body, &top); uerr != nil {
		if vouchHeader.Match(body) {
			return closedVouch(), true, fmt.Errorf("%s: %s", PolicyPath, describeTOMLError(uerr))
		}
		return Vouch{}, false, nil
	}
	raw, ok := top["vouch"]
	if !ok {
		return Vouch{}, false, nil
	}
	table, ok := raw.(map[string]any)
	if !ok {
		return closedVouch(), true, fmt.Errorf("%s: vouch must be a table", PolicyPath)
	}
	enc, merr := toml.Marshal(table)
	if merr != nil {
		return closedVouch(), true, fmt.Errorf("%s: vouch: %w", PolicyPath, merr)
	}
	var cfg vouchConfig
	dec := toml.NewDecoder(bytes.NewReader(enc))
	dec.DisallowUnknownFields()
	if derr := dec.Decode(&cfg); derr != nil {
		msg := "vouch: " + describeTOMLError(derr)
		var strict *toml.StrictMissingError
		if errors.As(derr, &strict) {
			keys := make([]string, 0, len(strict.Errors))
			for _, e := range strict.Errors {
				keys = append(keys, "vouch."+strings.Join(e.Key(), "."))
			}
			msg = "unknown key " + strings.Join(keys, ", ")
		}
		return closedVouch(), true, fmt.Errorf("%s: %s", PolicyPath, msg)
	}
	if verr := cfg.validate(); verr != nil {
		return closedVouch(), true, fmt.Errorf("%s: %w", PolicyPath, verr)
	}
	return cfg.resolve(), true, nil
}

// validRepoFile checks a path to a file in the repo: relative and clean.
func validRepoFile(p string) error {
	switch {
	case p == "":
		return errors.New("must name a file, e.g. \".github/VOUCHED.td\"")
	case strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || strings.Contains(p, "\\"):
		return fmt.Errorf("%q must be a file's path in the repo, like VOUCHED.td or .github/VOUCHED.td", p)
	case path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../"):
		return fmt.Errorf("%q must be a clean path inside the repo", p)
	}
	return nil
}

// vouchRequestRef is an issue reference request may name: a tracker's
// prefix and a number ("#1", "I12", "ENG-12", "gitlab#3"). Which tracker
// answers to the prefix is the issue page's to say, through the repo's
// prefix map.
var vouchRequestRef = regexp.MustCompile(`^(#|[A-Za-z][A-Za-z0-9_-]*#?)[1-9][0-9]*$`)

// validVouchRequest checks request: an issue reference ("#1", "I12") or
// an https URL. R is reviews' prefix, never an issue's.
func validVouchRequest(s string) error {
	if vouchRequestRef.MatchString(s) && !strings.HasPrefix(strings.ToUpper(s), "R") {
		return nil
	}
	if !strings.Contains(s, "://") {
		return fmt.Errorf("%q must be an issue like \"I1\" or \"#1\", or an https URL", s)
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("%q must be an issue like \"I1\" or \"#1\", or an https URL", s)
	}
	return nil
}

// validRepoName checks "ns/name" in the shape repo names take.
func validRepoName(s string) bool {
	ns, name, ok := strings.Cut(s, "/")
	return ok && ns != "" && name != "" && !strings.ContainsAny(s, " \t\n\\") && !strings.Contains(name, "/")
}
