//go:build mage

package main

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// Every sandbox user's auth profile is written by `gitstack-server dev
// persist-gs-creds`, the path `gs login` takes, which also installs a
// credential.<base url>.helper key in the global git config so raw git in
// the sandbox's clones authenticates. That key outlives the sandbox unless
// destroy takes it back out; left behind, one accumulates per worktree
// port (and per scheme the sandbox served).

// gsHelperTail ends the value that runs gs's credential dispatcher script.
const gsHelperTail = "/.config/gs/credential-helper.sh"

// gsHelperValueRegex is git's value-regex for a value ending in gsHelperTail.
// It starts with ^ because a leading ! would invert git's match.
const gsHelperValueRegex = `^!.*/\.config/gs/credential-helper\.sh$`

// removeSandboxGitHelpers removes gs's credential helper for this sandbox's
// server, under both schemes and both hosts it may have served, from the
// global git config (GIT_CONFIG_GLOBAL when set). A helper that is not gs's
// stays.
func removeSandboxGitHelpers(p Profile) error {
	if p.Port == 0 {
		return nil
	}
	for _, host := range []string{sandboxHostIP, sandboxHostName} {
		for _, scheme := range []string{"http", "https"} {
			if err := removeGSCredentialHelper(fmt.Sprintf("%s://%s:%d", scheme, host, p.Port)); err != nil {
				return err
			}
		}
	}
	return nil
}

// removeGSCredentialHelper drops gs's helper from credential.<server>.helper
// and, when only the "" reset value written with it would remain, the key.
func removeGSCredentialHelper(server string) error {
	key := "credential." + server + ".helper"
	out, err := exec.Command("git", "config", "--global", "--null", "--get-all", key).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return nil // no such key
		}
		return fmt.Errorf("read %s: %w", key, err)
	}
	var keep []string
	found, onlyEmpty := false, true
	for _, v := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if strings.HasPrefix(v, "!") && strings.HasSuffix(v, gsHelperTail) {
			found = true
			continue
		}
		if v != "" {
			onlyEmpty = false
		}
		keep = append(keep, v)
	}
	if !found {
		return nil
	}
	if onlyEmpty {
		keep = nil
	}
	// Each step is a single locked write that leaves a valid key, so a
	// failure can leave at most a lone reset and never drops a user helper.
	if err := unsetGlobalGitValues(key, gsHelperValueRegex); err != nil {
		return err
	}
	if len(keep) == 0 {
		return unsetGlobalGitValues(key, "^$")
	}
	return nil
}

// unsetGlobalGitValues removes every value of key in the global git config
// that matches git's value-regex valueRegex.
func unsetGlobalGitValues(key, valueRegex string) error {
	out, err := exec.Command("git", "config", "--global", "--unset-all", key, valueRegex).CombinedOutput()
	if err != nil {
		var ee *exec.ExitError
		// 5: no such value, which is the state we want.
		if !errors.As(err, &ee) || ee.ExitCode() != 5 {
			return fmt.Errorf("unset %s %s: %w\n%s", key, valueRegex, err, out)
		}
	}
	return nil
}
