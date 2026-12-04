// Package agent runs prompts through the on-PATH `claude` CLI for the
// autostack packages (decompose, review, toolchain) and parses the JSON reply,
// re-asking when the reply does not parse.
package agent

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// Runner executes one prompt and returns the model's raw reply.
type Runner func(ctx context.Context, prompt string) (string, error)

// maxAttempts is how many times Ask sends the prompt before giving up when the
// reply will not parse.
const maxAttempts = 3

var errNoJSON = errors.New("claude reply contained no JSON object")

// Claude runs prompt through `claude -p` (print mode).
func Claude(ctx context.Context, prompt string) (string, error) {
	out, err := exec.CommandContext(ctx, "claude", "-p", prompt).Output()
	if err != nil {
		// Output() drops stderr; surface it so auth/rate-limit failures aren't
		// opaque.
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return string(out), fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
		}
		return string(out), err
	}
	return string(out), nil
}

// Ask sends prompt through run (Claude when nil) and parses the JSON object in
// the reply with parse. A reply with no JSON object, or one parse rejects, is
// retried with a stricter instruction, up to maxAttempts in all. A run error is
// returned at once. what names the caller in the final error.
func Ask[T any](ctx context.Context, run Runner, prompt string, parse func([]byte) (T, error), what string) (T, error) {
	if run == nil {
		run = Claude
	}
	retry := prompt + "\n\nIMPORTANT: your previous reply did not parse. " +
		"Return ONLY a single valid JSON object, no prose, no code fences."
	var zero T
	var lastErr error
	for range maxAttempts {
		out, err := run(ctx, prompt)
		if err != nil {
			return zero, err
		}
		if js := extractJSON(out); js == "" {
			lastErr = errNoJSON
		} else {
			v, perr := parse([]byte(js))
			if perr == nil {
				return v, nil
			}
			lastErr = perr
		}
		prompt = retry
	}
	return zero, fmt.Errorf("%s failed after %d attempts: %w", what, maxAttempts, lastErr)
}

// extractJSON returns the substring from the first '{' to the last '}'
// inclusive, tolerating markdown fences and surrounding prose.
func extractJSON(s string) string {
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start < 0 || end < 0 || end < start {
		return ""
	}
	return s[start : end+1]
}

// Truncate trims s and cuts it to n bytes, marking the cut.
func Truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…(truncated)"
}
