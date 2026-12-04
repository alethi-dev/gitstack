package login

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"strings"

	clientconfig "github.com/alethi-dev/gitstack/internal/gs/config"
)

// A login installs, for its server, a credential.<server>.helper key in the
// global git config holding two values: "" (reset any inherited helper
// list) and "!<home>/.config/gs/credential-helper.sh" (the gs dispatcher).
// The functions here take those entries back out: gs logout for the server
// it signed out of, and gs auth prune for every server no profile uses
// anymore. They only ever remove the gs dispatcher (and the reset value
// written with it, once nothing else remains under the key); a helper the
// user added under the same key stays.

const (
	credentialKeyPrefix = "credential."
	credentialKeySuffix = ".helper"
	helperScriptTail    = "/.config/gs/credential-helper.sh"
	// gsHelperValueRegex is git's value-regex for what isGSHelper matches.
	// It starts with ^ because a leading ! would invert git's match.
	gsHelperValueRegex = `^!.*/\.config/gs/credential-helper\.sh$`
)

// isGSHelper reports whether a credential helper value runs the gs
// dispatcher script, under any home directory.
func isGSHelper(v string) bool {
	return strings.HasPrefix(v, "!") && strings.HasSuffix(v, helperScriptTail)
}

// credentialHelperKey is one credential.<url>.helper key of the global git
// config with all its values, in file order.
type credentialHelperKey struct {
	Key    string // e.g. credential.https://gitstack.sh.helper
	Server string // the <url> part
	Values []string
}

// globalCredentialHelpers lists the URL-scoped credential helper keys of
// the global git config (GIT_CONFIG_GLOBAL when set), in file order.
func globalCredentialHelpers() ([]credentialHelperKey, error) {
	cmd := exec.Command("git", "config", "--global", "--null", "--get-regexp", `^credential\..+\.helper$`)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return nil, nil // no such keys (or no global config at all)
		}
		return nil, fmt.Errorf("read global git config: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var keys []credentialHelperKey
	index := map[string]int{}
	for _, entry := range strings.Split(string(out), "\x00") {
		if entry == "" {
			continue
		}
		key, value, _ := strings.Cut(entry, "\n")
		if !strings.HasPrefix(key, credentialKeyPrefix) || !strings.HasSuffix(key, credentialKeySuffix) ||
			len(key) <= len(credentialKeyPrefix)+len(credentialKeySuffix) {
			continue
		}
		i, ok := index[key]
		if !ok {
			i = len(keys)
			index[key] = i
			keys = append(keys, credentialHelperKey{
				Key:    key,
				Server: key[len(credentialKeyPrefix) : len(key)-len(credentialKeySuffix)],
			})
		}
		keys[i].Values = append(keys[i].Values, value)
	}
	return keys, nil
}

// withoutGSHelper returns the values that stay once the gs dispatcher is
// taken out of k, and whether k held it at all. When nothing but empty
// reset values would stay, nothing stays: those were written alongside the
// dispatcher.
func withoutGSHelper(k credentialHelperKey) ([]string, bool) {
	var keep []string
	found, onlyEmpty := false, true
	for _, v := range k.Values {
		if isGSHelper(v) {
			found = true
			continue
		}
		if v != "" {
			onlyEmpty = false
		}
		keep = append(keep, v)
	}
	if onlyEmpty {
		keep = nil
	}
	return keep, found
}

// removeGSHelper takes the gs dispatcher out of k, and the "" reset too
// when nothing else would stay. It reports whether k held the dispatcher;
// it changes nothing when it did not.
func removeGSHelper(k credentialHelperKey) (bool, error) {
	keep, found := withoutGSHelper(k)
	if !found {
		return false, nil
	}
	// Each step is a single locked write that leaves a valid key, so a
	// failure can leave at most a lone reset and never drops a user helper.
	if err := unsetGlobalValues(k.Key, gsHelperValueRegex); err != nil {
		return false, err
	}
	if len(keep) == 0 {
		if err := unsetGlobalValues(k.Key, "^$"); err != nil {
			return true, err
		}
	}
	return true, nil
}

// unsetGlobalValues removes every value of key in the global git config
// that matches git's value-regex valueRegex.
func unsetGlobalValues(key, valueRegex string) error {
	out, err := exec.Command("git", "config", "--global", "--unset-all", key, valueRegex).CombinedOutput()
	if err != nil {
		var ee *exec.ExitError
		// 5: no such value, which is the state we want.
		if !errors.As(err, &ee) || ee.ExitCode() != 5 {
			return fmt.Errorf("git config --unset-all %s %s: %w\n%s", key, valueRegex, err, out)
		}
	}
	return nil
}

// normalizedServer is NormalizeURL with the raw string as the fallback, so
// a malformed URL still compares equal to itself.
func normalizedServer(raw string) string {
	if n, err := NormalizeURL(raw); err == nil {
		return n
	}
	return strings.TrimRight(raw, "/")
}

// profileServers returns the servers of every profile on this machine: the
// default profile and each named one. An unreadable profile is an error,
// since skipping it could prune a helper that profile still needs.
func profileServers() (map[string]bool, error) {
	servers := map[string]bool{}
	dir, err := clientconfig.Dir()
	if err != nil {
		return nil, err
	}
	dirs := []string{dir}
	names, err := clientconfig.ListProfiles()
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		d, err := clientconfig.ProfileDir(name)
		if err != nil {
			return nil, err
		}
		dirs = append(dirs, d)
	}
	for _, d := range dirs {
		cfg, err := clientconfig.LoadFrom(d)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("read profile in %s: %w", d, err)
		}
		if cfg.Server != "" {
			servers[normalizedServer(cfg.Server)] = true
		}
	}
	return servers, nil
}

// forgetServerHelper removes the gs dispatcher from server's credential
// helper key, unless a profile still on this machine uses that server.
func forgetServerHelper(server string) error {
	if server == "" {
		return nil
	}
	inUse, err := profileServers()
	if err != nil {
		return err
	}
	norm := normalizedServer(server)
	if inUse[norm] {
		return nil
	}
	keys, err := globalCredentialHelpers()
	if err != nil {
		return err
	}
	for _, k := range keys {
		if normalizedServer(k.Server) != norm {
			continue
		}
		if _, err := removeGSHelper(k); err != nil {
			return err
		}
	}
	return nil
}

// PruneCredentialHelpers removes the gs credential helper from every
// credential.<url>.helper key of the global git config whose server no
// profile on this machine uses, printing each key it removes (or, with
// dryRun, would remove). Helpers that are not gs's are left alone.
func PruneCredentialHelpers(w io.Writer, dryRun bool) error {
	inUse, err := profileServers()
	if err != nil {
		return err
	}
	keys, err := globalCredentialHelpers()
	if err != nil {
		return err
	}
	verb := "removed"
	if dryRun {
		verb = "would remove"
	}
	n := 0
	for _, k := range keys {
		if inUse[normalizedServer(k.Server)] {
			continue
		}
		if dryRun {
			if _, found := withoutGSHelper(k); !found {
				continue
			}
		} else {
			removed, err := removeGSHelper(k)
			if err != nil {
				return err
			}
			if !removed {
				continue
			}
		}
		n++
		fmt.Fprintf(w, "%s gs credential helper for %s\n", verb, k.Server)
	}
	switch {
	case n == 0:
		fmt.Fprintln(w, "no stale gs credential helpers in the global git config")
	case dryRun:
		fmt.Fprintf(w, "%d to remove; run without --dry-run to remove them\n", n)
	default:
		fmt.Fprintf(w, "removed %d\n", n)
	}
	return nil
}
