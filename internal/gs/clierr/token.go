package clierr

import (
	"regexp"
	"strings"
)

// Codes of a server's refusals of a scoped token (a gst_ token made with
// gs token create): token_scope when the request is outside what the token
// may do, token_expired once it has expired.
const (
	CodeTokenScope   = "token_scope"
	CodeTokenExpired = "token_expired"
)

// TokenRefusalTag starts the first line of a push the server refused for
// a scoped token ("gs-token-scope: this token may push only ...").
const TokenRefusalTag = "gs-token-scope:"

// newTokenHint is the way out of a token that no longer works.
const newTokenHint = "make a new one (gs token create, or Settings > Tokens) and store it as GS_TOKEN"

var (
	// "this token may read ns/name and push only p1, p2 there; it may not change b"
	tokenAPIBranchRe = regexp.MustCompile(`^this token may read (\S+) and push only (.+) there; it may not change (\S+)$`)
	// "this token may push only p1, p2 on ns/name, not b"
	tokenPushBranchRe = regexp.MustCompile(`^this token may push only (.+) on (\S+), not (\S+)(?: \(the base branch.*\))?$`)
	// "this token may only read ns/name" (with "; ..." or "." after it)
	tokenReadOnlyRe = regexp.MustCompile(`^this token may only read ([^\s;.]+(?:\.[^\s;.]+)*)`)
	// "this token does not reach ns/name"
	tokenReachRe = regexp.MustCompile(`^this token does not reach (\S+)$`)
)

// TokenRefusal words a scoped token's refusal for a person: the server's
// message (from the API or a push's gs-token-scope: line), cleaned up, and
// the next step. code is the refusal's code (CodeTokenScope or
// CodeTokenExpired). The hint is "" when there is nothing to suggest.
func TokenRefusal(code, msg string) (string, string) {
	msg = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(msg), TokenRefusalTag))
	if code == CodeTokenExpired || strings.HasPrefix(msg, "this token expired on ") {
		// The API adds "; make a new one", which the hint says better.
		msg, _, _ = strings.Cut(msg, ";")
		return msg, newTokenHint
	}
	if msg == "this token was revoked" || strings.HasPrefix(msg, "this token is not valid") || strings.HasPrefix(msg, "this token does not belong") {
		return msg, newTokenHint
	}
	if strings.HasSuffix(msg, ", the base branch") {
		// "...; it may not change main, the base branch"
		return msg, baseBranchHint()
	}
	if m := tokenAPIBranchRe.FindStringSubmatch(msg); m != nil {
		return msg, branchHint(m[1], m[2], m[3])
	}
	if m := tokenPushBranchRe.FindStringSubmatch(msg); m != nil {
		patterns, repo, target := m[1], m[2], m[3]
		switch {
		case strings.Contains(msg, "(the base branch"):
			return msg, baseBranchHint()
		case strings.HasPrefix(target, "refs/"):
			return msg, "push " + patterns + "; a token pushes branches only"
		}
		return msg, branchHint(repo, patterns, target)
	}
	if m := tokenReadOnlyRe.FindStringSubmatch(msg); m != nil && !strings.Contains(msg, "cannot be used for") {
		return msg, "make a token that may push: gs token create --repo " + m[1] + " --push <branch> --name <name>"
	}
	if m := tokenReachRe.FindStringSubmatch(msg); m != nil {
		return msg, "make a token for it: gs token create --repo " + m[1] + " --push <branch> --name <name>"
	}
	if strings.HasPrefix(msg, "this token ") {
		// What no token may do: land, approve, comment, settings.
		return msg, "run it with your own login instead (unset GS_TOKEN)"
	}
	return msg, ""
}

// branchHint is the next step after a token was refused branch on repo,
// where it may push patterns.
func branchHint(repo, patterns, branch string) string {
	return "push " + patterns + ", or make a token that allows " + branch + ": gs token create --repo " + repo + " --push " + branch + " --name <name>"
}

// baseBranchHint: no token pushes the base branch; a land moves it.
func baseBranchHint() string {
	return "push a branch the token allows and open a review; a person lands it into the base branch"
}

// TokenRejected words a plain 401 to a scoped token, which the server
// gives a revoked token as it does an unknown one.
func TokenRejected() (string, string) {
	return "the server rejected this token: it was revoked, or belongs to another server", newTokenHint
}

// IsTokenCode reports whether code is a scoped token's refusal.
func IsTokenCode(code string) bool {
	return code == CodeTokenScope || code == CodeTokenExpired
}
