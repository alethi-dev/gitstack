package gittest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// CountGit puts a logging git wrapper first on PATH for the rest of t and
// returns a function that reports the git processes started since its last
// call whose command line contains match (a repo path, say), one command
// line each. It pins how many git processes a read path costs. PATH is
// process-wide, so t must not be parallel (t.Setenv enforces that).
func CountGit(t *testing.T, match string) func() []string {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("gittest: find git: %v", err)
	}
	dir := t.TempDir()
	logPath := filepath.Join(dir, "git.log")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %s\nexec %s \"$@\"\n", shellQuote(logPath), shellQuote(real))
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatalf("gittest: write git wrapper: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	seen := 0
	return func() []string {
		t.Helper()
		body, err := os.ReadFile(logPath)
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("gittest: read git log: %v", err)
		}
		var all []string
		for line := range strings.Lines(string(body)) {
			if strings.Contains(line, match) {
				all = append(all, strings.TrimSpace(line))
			}
		}
		fresh := all[seen:]
		seen = len(all)
		return fresh
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
