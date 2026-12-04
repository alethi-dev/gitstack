package refs

import (
	"context"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// GitOut runs `git --git-dir <bare> <args...>` and returns trimmed stdout.
func GitOut(ctx context.Context, bare string, args ...string) (string, error) {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// SplitLines returns non-empty lines of s.
func SplitLines(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "\n")
	out := parts[:0]
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ReverseLines returns ss reversed (used to turn git rev-list's newest-first
// output into oldest-first commit order).
func ReverseLines(ss []string) []string {
	if len(ss) == 0 {
		return nil
	}
	out := make([]string, len(ss))
	for i, s := range ss {
		out[len(ss)-1-i] = s
	}
	return out
}
