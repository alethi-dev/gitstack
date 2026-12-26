package push

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
)

// http5xxRe matches git's HTTP-error stderr shapes (already lowercased by
// Diagnose): "error: rpc failed; http 502 ..." for failures mid-transfer,
// "the requested url returned error: 503" for failures at request time, and
// the pre-2.18 curl form "rpc failed; result=22, http code = 502".
var http5xxRe = regexp.MustCompile(`(?:rpc failed; http |http code = |requested url returned error: )(5\d\d)`)

// fixesRefRe is the reference a refused --fixes names: "error: --fixes
// X9: no issue tracker ..." or "error: --fixes I0 is not a ...".
var fixesRefRe = regexp.MustCompile(`error: --fixes (\S+?)(?:: | is not )`)

// Diagnosis is push.Diagnose's return shape — a recovery hint a caller can
// turn into a repostate.Recovery. Returning nil means "no recognizable
// pattern; let the caller surface git's stderr verbatim."
type Diagnosis struct {
	Msg       string
	Next      string
	Transient bool
	// Code is the stable code --json reports; "" leaves the generic
	// push_failed.
	Code string
}

// Diagnose classifies a git-push stderr string into one of a handful of
// recovery categories. The patterns are matched case-insensitively against
// the combined stdout+stderr so we don't depend on git's terminal coloring.
// server is the remote URL the push targeted, used to name the server in
// connection-level failures; it may be empty.
func Diagnose(stderr, server string) *Diagnosis {
	s := strings.ToLower(stderr)
	switch {
	// The plan-readonly namespace reject must stay above the generic
	// "pre-receive hook declined" and "failed to push some refs" cases
	// below: a rejected push's stderr carries all three, and this one has
	// the friendlier three-option message. Two shapes reach here: the
	// pre-receive hook's "remote: gs-plan-readonly: ..." lines (the
	// authoritative reject, matched on its literal machine tag), and the
	// transport-layer 403 plain-text body from a blocked info/refs
	// advertise (git.go's handleInfoRefs/handleRPC) — the normal path for a
	// real `git push`, since that 403 fires before the hook ever runs, and
	// which carries no machine tag, only the human sentence.
	//
	// The transport-shape match is DELIBERATELY LOOSE: the refusal names
	// which quota was hit, so the sentence ends "over its plan storage
	// quota" or, for a refusal recorded before the limit was identified, the
	// original "over its plan limits". The common prefix "over its plan "
	// covers both, and matching only the old full phrase would silently drop
	// a real push rejection into the generic "failed to push some refs"
	// catch-all, losing the three-option guidance. Keeping the prefix match
	// rather than pinning today's two endings is what makes this survive the
	// next wording change: it already outlived the repository-limit and
	// member-limit endings, which were removed when a count overage stopped
	// freezing a namespace. It does not collide with the per-repo size-cap
	// messages, which read "over your plan's per-repository storage limit"
	// and are matched by no branch here.
	// A private repo whose namespace's trial ended on the hosted service:
	// the pre-receive hook's "gs-trial-ended:" line, or the transport 403's
	// sentence. Its remedy is the /buy link the server named, or making the
	// repo public. The wording never contains "over its plan ", so the
	// storage case below cannot catch it.
	case strings.Contains(s, "gs-trial-ended:") || strings.Contains(s, "trial of private repos in "):
		next := "make the repo public, or buy a plan for its namespace"
		if u := trialBuyURL(stderr); u != "" {
			next = "buy a plan at " + u + ", or make the repo public"
		}
		return &Diagnosis{
			Msg:  "push rejected: the trial of private repos for this namespace ended, so this repo is read-only",
			Next: next,
			Code: "trial_ended",
		}
	// A scoped token (gs token create) pushed a ref it may not: the
	// pre-receive hook's "gs-token-scope:" line, or the transport's 403
	// body for a token that may only read, has expired, or is unknown or
	// revoked. Transient: nothing diverged, and no sync changes what the
	// token may push.
	case strings.Contains(s, "gs-token-scope:"):
		reason := tokenRefusalLine(stderr)
		code := clierr.CodeTokenScope
		if strings.HasPrefix(reason, "this token expired on ") {
			code = clierr.CodeTokenExpired
		}
		msg, next := clierr.TokenRefusal(code, reason)
		return &Diagnosis{Msg: "push rejected: " + msg, Next: next, Code: code, Transient: true}
	// An archived repo refuses every push: the pre-receive hook's
	// "gs-repo-archived:" line, or the transport's 403 body with the same
	// tag (handleInfoRefs).
	case strings.Contains(s, "gs-repo-archived:"):
		repo := taggedRepo(stderr, "gs-repo-archived:")
		next := "gs repo unarchive   (repo owners)"
		msg := "push rejected: the repo is archived, so it is read-only"
		if repo != "" {
			next = "gs repo unarchive " + repo + "   (repo owners)"
			msg = "push rejected: " + repo + " is archived, so it is read-only"
		}
		// Transient: nothing diverged, so no latch makes the next push
		// wait on a gs sync; once unarchived, the same push goes through.
		return &Diagnosis{Msg: msg, Next: next, Code: "repo_archived", Transient: true}
	// A reader of a private repo (where there are no lanes) pushed: the
	// transport refuses receive-pack with a 403 naming the repo
	// (httpapi's refusePush). Transient: nothing diverged, and once an
	// owner grants write the same push goes through.
	case strings.Contains(s, "but pushing to it needs write access"):
		repo := readerRepo(stderr)
		return &Diagnosis{
			Msg:       "push rejected: you have read access to " + repo + ", but pushing to it needs write access",
			Next:      "ask an owner of " + repo + " for write access",
			Code:      "forbidden",
			Transient: true,
		}
	// A repo that took over a renamed repo's name refuses branches with
	// history unrelated to its own: the clone likely still points at the
	// old name. The refusal names the clone URL to point it at.
	case strings.Contains(s, "unrelated_history:"):
		next := "gs remote set-url origin <the renamed repo's clone URL>"
		if u := setURLTarget(stderr); u != "" {
			next = "gs remote set-url origin " + u
		}
		return &Diagnosis{
			Msg:  "push rejected: this name now belongs to another repo, and your branch shares no history with it; the repo this clone came from was renamed",
			Next: next,
			Code: "unrelated_history",
			// The clone is fine; it points at the wrong repo. Once set-url
			// points it right, the same push goes through, with no sync.
			Transient: true,
		}
	case strings.Contains(s, "gs-plan-readonly:") || strings.Contains(s, "over its plan "):
		return &Diagnosis{
			Msg:  "push rejected: this namespace is over its plan limits and is read-only",
			Next: "email dev@alethi.dev to raise the limit, export repos (git clone --mirror), or delete repos to get under it",
			Code: "plan_read_only",
		}
	// gs push is atomic, so a refused branch update also refuses the
	// manifest ref, which git reports as "(atomic push failed)" next to the
	// branch's own reason, plus an "atomic push failed for ref" error line. Those carry no cause of their own: the branch's reason is
	// what the cases below match.
	//
	// The server lacks the atomic capability (a git older than 2.4, or one
	// with receive.advertiseAtomic off). git refuses the whole push before
	// sending anything. There is no non-atomic fallback: a non-atomic push
	// can leave the server's manifest describing a branch tip the branch
	// does not have.
	case strings.Contains(s, "does not support --atomic push"):
		return &Diagnosis{
			Msg:  "the server's git does not support atomic pushes; gs push needs a server git of 2.4 or later that advertises the atomic capability",
			Next: "ask the server operator to upgrade git (or set receive.advertiseAtomic=true); nothing was pushed",
		}
	case strings.Contains(s, "stale info"):
		return &Diagnosis{Msg: "force-with-lease rejected: remote ref changed", Next: "gs sync", Code: "remote_moved"}
	// "(fetch first)" is git's rejection when the remote branch points at a
	// commit this clone has never fetched: another clone pushed, which is a
	// non-fast-forward this clone cannot yet see. "is at ... but expected"
	// is receive-pack's compare-and-swap failure when another push moved a
	// ref between this push's advertise and its ref update; under --atomic
	// every other ref then reads "atomic transaction failed".
	case strings.Contains(s, "non-fast-forward") ||
		strings.Contains(s, "tip of your current branch is behind") ||
		strings.Contains(s, "(fetch first)") ||
		(strings.Contains(s, "cannot lock ref") && strings.Contains(s, "but expected")):
		return &Diagnosis{Msg: "remote moved under you", Next: "gs sync", Code: "remote_moved"}
	// The server's own ref namespace is broken: a ref points at an object the
	// repository does not have (such as a patchset pin left by a push that
	// was killed between its pre-receive hook and its ref commit).
	// receive-pack's connectivity check walks every ref, so it refuses every
	// push to the repository, from every client, whatever they push.
	// Retrying cannot help and, on an older server, each retry left another
	// dangling pin. Must stay above the "failed to push some refs"
	// catch-all, whose gs sync hint once sent clients in a loop. The error:
	// lines name the refs; keep them in the message.
	case strings.Contains(s, "does not point to a valid object") ||
		(strings.Contains(s, "missing necessary objects") && strings.Contains(s, "bad object")):
		return &Diagnosis{
			Msg:  serverRejectedMessage(stderr) + "\n  the server's repository has a ref pointing at an object it does not have (a dangling patchset pin left by a killed push); it refuses every push until repaired",
			Next: "do not retry; the server repairs this on the next push attempt once it runs a fixed version, otherwise an operator runs gsadmin repo review-audit and prune-invalid-reviews on the repository",
		}
	// The storage core's compare-and-swap at pre-receive: a ref this push
	// updates moved on the server after this clone fetched it (another
	// push, a land), so the server refused the whole push. Its remote:
	// lines name each ref, where it is now and what this push expected;
	// gs sync takes the new tips and restacks onto them. It arrives as
	// "pre-receive hook declined" and must precede that case.
	case strings.Contains(s, "moved since you fetched"):
		return &Diagnosis{
			Msg:  serverRejectedMessage(stderr) + "\n  another push moved the branch after this clone fetched it; nothing was pushed",
			Next: "gs sync",
			Code: "remote_moved",
		}
	// A manifest row whose review landed or was abandoned on the server is
	// stale state: gs sync drops it from the stack. It also arrives as
	// "pre-receive hook declined".
	case strings.Contains(s, "run 'gs sync' to update your local stack"):
		return &Diagnosis{Msg: serverRejectedMessage(stderr), Next: "gs sync", Code: "remote_moved"}
	// The database that holds the repo's review data is down. The push is
	// atomic, so nothing was pushed, and nothing about the local stack is
	// wrong: a sync cannot help, and latching it as a rejection would send
	// every later gs verb to one.
	case strings.Contains(s, "review storage is unavailable"):
		return &Diagnosis{
			Msg:       "the server's review storage is unavailable, so it refused the push; nothing was pushed",
			Next:      "gs push   (try again in a few minutes)",
			Transient: true,
			Code:      "review_storage_unavailable",
		}
	// The hook-socket case must stay above the connection-level cases: its
	// stderr also says "connection refused", but for the hook's unix socket
	// on the server side — the push itself connected fine.
	case strings.Contains(s, "gitstack-server hook: socket"):
		return &Diagnosis{Msg: "gitstack hook socket unavailable; retry when server health is green", Next: "gs push", Transient: true}
	// HTTP 5xx is the server (or its proxy) failing mid-request — a deploy
	// restart, not a rejection. Nothing about the local stack is wrong, so
	// the push can simply be retried. Must stay above the "failed to push
	// some refs" catch-all, which would misread this as a server rejection.
	case http5xxRe.MatchString(s):
		return &Diagnosis{
			Msg:       "the server returned a transient error (HTTP " + http5xxRe.FindStringSubmatch(s)[1] + ") - it may be restarting",
			Next:      "gs push",
			Transient: true,
		}
	case strings.Contains(s, "could not resolve host"):
		return connDiagnosis(stderr, server, "cannot resolve the server's hostname - check the server URL in your gs config")
	case strings.Contains(s, "timed out"):
		return connDiagnosis(stderr, server, "the connection timed out - the server may be unreachable")
	case strings.Contains(s, "operation not permitted"):
		return connDiagnosis(stderr, server, "connection blocked - a sandbox or firewall may be blocking the connection")
	case strings.Contains(s, "failed to connect to"),
		strings.Contains(s, "couldn't connect to server"),
		strings.Contains(s, "connection refused"):
		return connDiagnosis(stderr, server, "connection refused - is the gitstack server running?")
	// receive-pack refused an object on fsck (receive.fsckObjects): the
	// remote: lines name the object and the check, and no ref moved. It
	// must stay above the "failed to push some refs" catch-all, whose
	// "gs sync" hint cannot repair a malformed object. The [remote
	// rejected] reason is "unpacker error" whether unpack-objects or
	// index-pack did the refusing.
	case strings.Contains(s, "unpacker error") || strings.Contains(s, "remote unpack failed"):
		return &Diagnosis{
			Msg:  serverRejectedMessage(stderr),
			Next: "the pushed history carries an object git refuses; rewrite that commit locally (gs amend), then gs push",
		}
	// The repo's maintainers blocked the pusher (gitcallbacks): nothing
	// local is wrong and no sync repairs it.
	case strings.Contains(s, "blocked you"):
		return &Diagnosis{Msg: blockedMessage(stderr), Code: "blocked"}
	// The push adds an issue reference no tracker of the repo answers to,
	// or one its tracker refuses (gitcallbacks' checkFixes). The remedy is
	// to take it out of the stack's fixes, which no sync does, so the
	// refusal latches nothing (Transient): the next push carries the fix.
	case strings.Contains(s, "error: --fixes "):
		code := "issue_ref_invalid"
		if strings.Contains(s, "no issue tracker") || strings.Contains(s, "has no issue tracker") {
			code = "issue_prefix_unknown"
		}
		next := "gs stack fixes remove <ref>"
		if m := fixesRefRe.FindStringSubmatch(stderr); m != nil {
			next = "gs stack fixes remove " + m[1]
		}
		return &Diagnosis{Msg: serverRejectedMessage(stderr), Next: next + "   (then name the issue with a prefix the repo uses)", Code: code, Transient: true}
	case strings.Contains(s, "pre-receive hook declined"):
		return &Diagnosis{Msg: serverRejectedMessage(stderr), Next: ""}
	// The catch-all. It used to say "push rejected by server / next: gs
	// sync" and hid git's stderr in the sidecar the next attempt overwrote;
	// clients hit by a dangling ref ran gs sync (which found nothing to do),
	// retried, and lost the one transcript that explained the failure.
	// Now the remote: and error: lines are printed under the message, and gs
	// sync is not suggested: nothing above matched a lease or manifest
	// failure, which are the only things a sync can repair.
	case strings.Contains(s, "failed to push some refs"):
		return &Diagnosis{
			Msg:  serverRejectedMessage(stderr) + "\n  the server refused the push for a reason gs does not recognise; do not retry blindly",
			Next: "read the saved transcript (" + pushRejectedHint + ") before pushing again",
		}
	}
	return nil
}

// tokenRefusalLine is the text after the first gs-token-scope: tag in
// stderr, to the end of its line.
func tokenRefusalLine(stderr string) string {
	_, rest, _ := strings.Cut(stderr, clierr.TokenRefusalTag)
	line, _, _ := strings.Cut(rest, "\n")
	return strings.TrimSpace(line)
}

// blockedMessage is the server's block sentence ("the maintainers of
// acme/site blocked you"), from its remote: error: line.
func blockedMessage(stderr string) string {
	for line := range strings.Lines(stderr) {
		line = strings.TrimSpace(line)
		line = strings.TrimSpace(strings.TrimPrefix(line, "remote:"))
		line = strings.TrimSpace(strings.TrimPrefix(line, "error:"))
		if strings.HasSuffix(line, "blocked you") {
			return line
		}
	}
	return "the repository's maintainers blocked you"
}

// pushRejectedHint names the sidecar a rejected push's transcript is saved
// to; push.go appends the actual path to the message once the save succeeds.
const pushRejectedHint = ".gitstack/push-rejected.json"

// connDiagnosis builds the connection-failure diagnosis: name the server and
// the operation, state the likely fix, and keep git's own error line visible.
// Transient because nothing about the local stack state is wrong — the push
// can simply be retried once the connection works.
func connDiagnosis(stderr, server, hint string) *Diagnosis {
	at := ""
	if server != "" {
		at = " at " + server
	}
	msg := fmt.Sprintf("cannot reach the gitstack server%s (git push): %s", at, hint)
	if line := firstGitErrorLine(stderr); line != "" {
		msg += "\n  (" + line + ")"
	}
	return &Diagnosis{Msg: msg, Next: "gs status --remote", Transient: true, Code: clierr.CodeServerUnreachable}
}

// firstGitErrorLine returns the first non-empty stderr line — for dial
// failures that's git's "fatal: unable to access ..." line.
func firstGitErrorLine(stderr string) string {
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		return line
	}
	return ""
}

func serverRejectedMessage(stderr string) string {
	details := remoteDetails(stderr)
	if len(details) == 0 {
		return "server rejected the push"
	}
	return "server rejected the push:\n  " + strings.Join(details, "\n  ")
}

// remoteDetails picks the lines worth showing the user out of a rejected
// push's transcript: every remote: line (the server's hook and receive-pack
// output, with the prefix stripped) and every error: line git itself printed
// (the "[remote rejected]" reason, an unpack failure), each once, in order.
// Progress noise and the gs-patchset protocol lines are dropped.
func remoteDetails(stderr string) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		lower := strings.ToLower(line)
		switch {
		case strings.HasPrefix(lower, "remote:"):
			for strings.HasPrefix(strings.ToLower(line), "remote:") {
				line = strings.TrimSpace(line[len("remote:"):])
			}
		case strings.HasPrefix(lower, "error:") || strings.HasPrefix(line, "! [remote rejected]"):
			// git's own summary lines: keep as printed.
		default:
			continue
		}
		if line == "" || strings.HasPrefix(line, "gs-patchset ") {
			continue
		}
		if _, ok := seen[line]; ok {
			continue
		}
		seen[line] = struct{}{}
		out = append(out, line)
	}
	return out
}

// trialBuyURL is the /buy link a trial-ended refusal names: the text after
// "buy a plan at " up to the next comma or space; "" when there is none.
func trialBuyURL(stderr string) string {
	_, rest, ok := strings.Cut(strings.ToLower(stderr), "buy a plan at ")
	if !ok {
		return ""
	}
	// Cut on the original text at the same offset, so the URL keeps its case.
	rest = stderr[len(stderr)-len(rest):]
	if i := strings.IndexAny(rest, ", \n"); i >= 0 {
		rest = rest[:i]
	}
	if !strings.HasPrefix(rest, "http://") && !strings.HasPrefix(rest, "https://") {
		return ""
	}
	return rest
}

// taggedRepo is the "ns/name" that follows tag in stderr ("gs-repo-archived:
// acme/web is archived"), "" when none does.
func taggedRepo(stderr, tag string) string {
	i := strings.Index(stderr, tag)
	if i < 0 {
		return ""
	}
	fields := strings.Fields(stderr[i+len(tag):])
	if len(fields) == 0 || strings.Count(fields[0], "/") != 1 {
		return ""
	}
	return fields[0]
}

// readerRepo is the repo a reader's push refusal names ("you have read
// access to ns/name, but ..."), or "the repo" when it names none.
func readerRepo(stderr string) string {
	const marker = "read access to "
	i := strings.Index(stderr, marker)
	if i < 0 {
		return "the repo"
	}
	rest := stderr[i+len(marker):]
	if j := strings.Index(rest, ", but"); j > 0 && strings.Count(rest[:j], "/") == 1 {
		return rest[:j]
	}
	return "the repo"
}

// setURLTarget is the URL a refusal's "gs remote set-url origin <url>"
// names, "" when it names none.
func setURLTarget(stderr string) string {
	const marker = "gs remote set-url origin "
	i := strings.Index(stderr, marker)
	if i < 0 {
		return ""
	}
	fields := strings.Fields(stderr[i+len(marker):])
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}
