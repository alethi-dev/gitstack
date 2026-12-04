// Package pendingfixes keeps the issues a branch was started for (`gs
// issue start I3`) until its first review is carved: that create carries
// them as --fixes, and they are forgotten once it has. Like the pending
// stack bases (internal/gs/stackbase), the record lives in the clone's
// common git dir, machine-local and shared by every worktree of the clone.
package pendingfixes

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// file holds the pending references, by branch.
const file = "gs-pending-fixes.json"

// Get is the references recorded for branch, nil for none.
func Get(wd, branch string) []string {
	p, err := path(wd)
	if err != nil {
		return nil
	}
	all, err := read(p)
	if err != nil {
		return nil
	}
	return all[branch]
}

// Add records ref for branch's first review, once.
func Add(wd, branch, ref string) error {
	return update(wd, func(all map[string][]string) bool {
		if slices.Contains(all[branch], ref) {
			return false
		}
		all[branch] = append(all[branch], ref)
		return true
	})
}

// Clear forgets branch's references: its first review carried them.
func Clear(wd, branch string) error {
	return update(wd, func(all map[string][]string) bool {
		if _, ok := all[branch]; !ok {
			return false
		}
		delete(all, branch)
		return true
	})
}

// With is fixes plus the references recorded for branch that it lacks,
// for a review create; added says whether it added any.
func With(wd, branch string, fixes []string) (out []string, added bool) {
	out = append(out, fixes...)
	for _, ref := range Get(wd, branch) {
		if !slices.Contains(out, ref) {
			out = append(out, ref)
			added = true
		}
	}
	return out, added
}

func path(wd string) (string, error) {
	out, err := exec.Command("git", "-C", wd, "rev-parse", "--git-common-dir").Output()
	if err != nil {
		return "", fmt.Errorf("not inside a git repository: %w", err)
	}
	dir := strings.TrimSpace(string(out))
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(wd, dir)
	}
	return filepath.Join(dir, file), nil
}

// update runs a read-modify-write of the file under its lock: every
// worktree of the clone shares it. edit reports whether it changed
// anything.
func update(wd string, edit func(map[string][]string) bool) error {
	p, err := path(wd)
	if err != nil {
		return err
	}
	unlock, err := lock(p + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	all, err := read(p)
	if err != nil {
		return err
	}
	if !edit(all) {
		return nil
	}
	body, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(body, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func read(p string) (map[string][]string, error) {
	body, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return map[string][]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	all := map[string][]string{}
	if err := json.Unmarshal(body, &all); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	return all, nil
}

// A holder only does one small read and write, so a lock older than
// lockStale was left by a killed process and is taken over.
const (
	lockWait  = 2 * time.Second
	lockStale = 10 * time.Second
)

func lock(p string) (func(), error) {
	deadline := time.Now().Add(lockWait)
	for {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(p) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if fi, serr := os.Stat(p); serr == nil && time.Since(fi.ModTime()) > lockStale {
			_ = os.Remove(p)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%s is locked by another gs process; retry, or remove it if no gs is running", p)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
