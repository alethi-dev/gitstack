// Package repoutil contains small helpers used across gs verbs that do not
// belong in any one workflow package.
package repoutil

import (
	"os/exec"
	"strings"
)

// InferRepoFromOrigin returns the slash-qualified repo identifier
// "<ns>/<name>" derived from the origin remote URL, stripping any ".git"
// suffix. Returns "" when the repo has no origin remote, the command
// fails, or the URL doesn't have at least two trailing path segments
// (which is required by the namespaced layout).
//
// Supported URL shapes:
//   - http(s)://host[:port]/<ns>/<name>[.git]
//   - ssh://[user@]host[:port]/<ns>/<name>[.git]
//   - git@host:<ns>/<name>[.git]
//   - file:///path/to/<ns>/<name>[.git]
func InferRepoFromOrigin(cwd string) string {
	out, err := exec.Command("git", "-C", cwd, "remote", "get-url", "origin").Output()
	if err != nil {
		return ""
	}
	url := strings.TrimSpace(string(out))
	url = strings.TrimSuffix(url, ".git")

	if i := strings.Index(url, "://"); i >= 0 {
		url = url[i+3:]
		if j := strings.Index(url, "/"); j >= 0 {
			url = url[j+1:]
		} else {
			return ""
		}
	} else if i := strings.LastIndex(url, ":"); i >= 0 {
		// git@host:ns/name shape — colon separates host from path.
		url = url[i+1:]
	}

	parts := strings.Split(url, "/")
	if len(parts) < 2 {
		return ""
	}
	return parts[len(parts)-2] + "/" + parts[len(parts)-1]
}
