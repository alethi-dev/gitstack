// Package push implements `gs push` — a single atomic git push that updates
// the branch ref and the manifest ref together (design D12). The server's
// pre-receive hook does classification, allocation, GC pinning, LGTM reset,
// and resolves processing in the same transaction.
package push

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gs/lane"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// Opts is the option set for Push.
type Opts struct {
	Workdir       string
	Force         bool // --force; usually redundant because pending-force.json drives --force-with-lease
	ManifestOnly  bool // --manifest-only for the reorder case
	ClearManifest bool // delete the manifest ref (when all reviews close)
	Remote        string
}

// Patchset is one line of the hook's `remote: gs-patchset` output.
type Patchset struct {
	ReviewID string
	Num      int
	Kind     string
	PushID   string
}

// MirrorWarning is one line of the hook's `gs-mirror-failing` output: a
// branch whose last GitHub mirror push failed (state persisted server-side;
// see #151).
type MirrorWarning struct {
	Ref   string
	At    string
	Error string
}

// ResolveFailure is one line of the hook's `gs-resolve-failed` output: a
// drained --resolves thread id the server could not resolve (issue #169).
type ResolveFailure struct {
	ThreadID string
	Reason   string
}

// Result describes what the server reported.
type Result struct {
	Branch         string
	NoManifest     bool
	UpToDate       bool
	Patchsets      []Patchset
	MirrorWarnings []MirrorWarning
	// Resolved lists thread ids the pre-receive hook resolved from the
	// drained --resolves; ResolveFailures lists ids it could not. Both are
	// empty against servers that predate the gs-resolved lines.
	Resolved        []string
	ResolveFailures []ResolveFailure
	// RecordNotices are the post-receive's lines about a push git
	// committed whose review records it did not write: "the push is
	// saved; its review records will be written shortly" (review storage
	// was down; the server records it later), or why they could not be
	// written. The push succeeded; these say its patchsets are not on the
	// reviews yet.
	RecordNotices []string
	Stderr        string
}

// ResolveOutcomeLines renders the drained --resolves outcomes as plain text,
// one line per outcome, for callers without a renderer (sync, autostack).
// Empty when the push drained nothing or the server predates the lines.
func (r *Result) ResolveOutcomeLines() string {
	var b strings.Builder
	for _, id := range r.Resolved {
		fmt.Fprintf(&b, "resolved thread %s\n", render.SafeLine(id))
	}
	for _, f := range r.ResolveFailures {
		fmt.Fprintf(&b, "warning: thread %s was not resolved: %s\n", render.SafeLine(f.ThreadID), render.Safe(f.Reason))
	}
	for _, n := range r.RecordNotices {
		fmt.Fprintf(&b, "warning: %s\n", render.Safe(n))
	}
	return b.String()
}

// Push runs the atomic git push. Reads the manifest + pending sidecars,
// merges resolves into the manifest blob, hashes it locally, stages it on a
// scratch ref, then runs `git push --atomic origin refs/heads/<branch>
// <staging>:refs/gitstack/branches/<branch>/manifest` with
// --force-with-lease when pending-force says so. Only on success does it
// advance the local manifest mirror ref and clear the sidecars — a failed
// push leaves both exactly as they were.
func Push(ctx context.Context, opts Opts) (*Result, error) {
	remote := opts.Remote
	if remote == "" {
		remote = "origin"
	}

	// Determine the branch HEAD is on (or last-branch when detached) before
	// loading the manifest — LoadForBranch needs it to refuse foreign
	// manifests left behind by a branch switch.
	branch, err := currentBranchName(ctx, opts.Workdir)
	if err != nil {
		return nil, err
	}

	m, err := manifest.LoadForBranch(opts.Workdir, branch)
	if err != nil && !errors.Is(err, manifest.ErrNotFound) {
		return nil, err
	}

	// Restack-aware push: if the branch was rebased out-of-band (a raw
	// `git rebase`, the very step the server's "rebase locally and gs push"
	// recovery asks for), recognize the clean restack, remap the manifest onto the
	// rebased history, and arm the lease — so the push finishes with no --force
	// flag. Runs before the resolves drain so a non-restack push doesn't persist
	// drained resolves to the manifest file. No-op unless a rewrite is detected.
	adoptedForce := false
	if !opts.Force && !opts.ManifestOnly && !opts.ClearManifest && m != nil && len(m.Reviews) > 0 {
		adopted, aerr := adoptCleanRestack(ctx, opts.Workdir, branch, m)
		if aerr != nil {
			return nil, aerr
		}
		adoptedForce = adopted
	}

	if m != nil {
		// Drain pending-resolves into the manifest blob.
		if pr, err := manifest.LoadPendingResolves(opts.Workdir); err == nil && pr != nil {
			m.Resolves = mergeUnique(m.Resolves, pr.Resolves)
		}
	}

	if !opts.ClearManifest {
		if err := refuseUncoveredUnderChangedManifest(ctx, opts.Workdir, branch, m); err != nil {
			return &Result{Branch: branch}, err
		}
	}

	// Sidecar: pending-force says we need --force-with-lease for this branch.
	wantForce := opts.Force || adoptedForce
	if pf, err := manifest.LoadPendingForce(opts.Workdir); err == nil && pf != nil {
		for _, b := range pf.Branches {
			if b == branch {
				wantForce = true
			}
		}
	}

	// --atomic: receive-pack applies every ref in this push or none (issue
	// #271). Without it git applies the refs one by one, so a refused branch
	// update (a stale lease, a non-fast-forward) still wrote the force-prefixed
	// manifest refspec below, leaving the server's manifest describing a
	// branch tip the branch does not have. Needs a server git that advertises
	// the atomic capability (2.4 and later); there is deliberately no
	// non-atomic fallback, see Diagnose.
	// Where the stack lives on the server: an owner branch, or a
	// contributor's lane (lane.For).
	target := lane.For(ctx, opts.Workdir, branch)
	args := []string{"-C", opts.Workdir, "push", "--atomic"}
	switch {
	case wantForce && target.IsLane():
		// The lease names its expected tip: a maintainer's clone may have
		// no fetch refspec mapping the lane to its tracking ref.
		args = append(args, "--force-with-lease="+target.TipRef()+":"+headOfRef(ctx, opts.Workdir, target.Tracking(remote)))
	case wantForce:
		args = append(args, "--force-with-lease="+target.TipRef())
	}
	if target.IsLane() && !opts.ClearManifest && m != nil {
		// Lane pushes always force-with-lease on the manifest, on the blob
		// gs last fetched or pushed: a maintainer's edit (or the
		// contributor's own push from another clone) since then refuses
		// this push instead of being overwritten. gs sync adopts it.
		args = append(args, "--force-with-lease="+target.ManifestRef()+":"+lane.Lease(ctx, opts.Workdir, target))
	}
	args = append(args, remote)

	// Build refspecs. The manifest is staged from a scratch ref, never from
	// refs/gitstack/branches/<branch>/manifest directly: that ref is the
	// local's view of what the SERVER has (the baseline the push-time
	// divergence guard compares against), so it must only advance once the
	// server has actually accepted the push. Advancing it beforehand and
	// failing to push would make every retry read as "another client pushed"
	// and wedge the branch between gs push and gs sync (issue #121).
	manifestBlobSHA := ""
	if opts.ClearManifest {
		args = append(args, ":"+target.ManifestRef())
	} else if m != nil {
		blob, err := manifest.MarshalBlob(m)
		if err != nil {
			return nil, err
		}
		manifestBlobSHA, err = hashObject(ctx, opts.Workdir, blob)
		if err != nil {
			return nil, err
		}
		stagingRef := "refs/gitstack/push-staging/" + branch
		if err := updateLocalRef(ctx, opts.Workdir, stagingRef, manifestBlobSHA); err != nil {
			return nil, err
		}
		defer deleteLocalRef(ctx, opts.Workdir, stagingRef)
		// Manifest ref points at a blob; git refuses non-commit ref updates
		// without force. Prefix the refspec with '+' to force-update this ref
		// only — the branch refspec below stays non-forced unless wantForce.
		if target.IsLane() {
			// No '+': a forced refspec overrides --force-with-lease, and the
			// lane manifest's lease (above) is what allows this non-commit
			// update.
			args = append(args, stagingRef+":"+target.ManifestRef())
		} else {
			args = append(args, "+"+stagingRef+":"+target.ManifestRef())
		}
	}
	if !opts.ManifestOnly {
		args = append(args, "refs/heads/"+branch+":"+target.TipRef())
	}

	cmd := exec.CommandContext(ctx, "git", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	err = cmd.Run()
	combined := stdout.String() + stderr.String()
	if err != nil && target.IsLane() && strings.Contains(combined, "stale info") &&
		lane.Lease(ctx, opts.Workdir, target) != "" && !remoteHasRef(ctx, opts.Workdir, remote, target.ManifestRef()) {
		// The server retired the lane (its whole stack landed, or a
		// maintainer dropped it) since gs last held its manifest: the
		// lease names a manifest that is gone. Lease on its absence, which
		// is what the server has, and push again; the server then judges
		// the push as it would any branch's.
		if lerr := lane.SetLease(ctx, opts.Workdir, target, ""); lerr == nil {
			return Push(ctx, opts)
		}
	}
	if err != nil {
		if d := Diagnose(combined, remoteURL(ctx, opts.Workdir, remote)); d != nil {
			msg := d.Msg
			if !d.Transient {
				// The transcript is the evidence; the sidecar keeps this one
				// as the latch and the last few under .gitstack/push-rejected/
				// so a retry never overwrites the attempt that explained the
				// failure (issue #268). Say where it went.
				if err := manifest.SavePushRejected(opts.Workdir, &manifest.PushRejected{
					Reason: d.Msg,
					Code:   d.Code,
					Stderr: combined,
					At:     time.Now().UTC().Format(time.RFC3339),
				}); err == nil {
					msg += "\n  transcript saved to " + manifest.Dir + "/" + manifest.PushRejectedFile +
						" (previous attempts under " + manifest.Dir + "/" + manifest.PushRejectedHistoryDir + "/)"
				}
			}
			code := d.Code
			if code == "" {
				code = "push_failed"
			}
			return &Result{Branch: branch, NoManifest: m == nil, Stderr: combined}, &repostate.Recovery{Msg: msg, Next: d.Next, Code: code}
		}
		return &Result{Branch: branch, NoManifest: m == nil, Stderr: combined}, fmt.Errorf("git push: %w\n%s", err, combined)
	}

	res := &Result{
		Branch:         branch,
		NoManifest:     m == nil,
		UpToDate:       strings.Contains(combined, "Everything up-to-date"),
		Stderr:         combined,
		Patchsets:      parsePatchsetLines(combined),
		MirrorWarnings: parseMirrorWarningLines(combined),
	}
	res.Resolved, res.ResolveFailures = parseResolveLines(combined)
	res.RecordNotices = parseRecordNotices(combined)

	// The server accepted the manifest: NOW record it as the local view of the
	// server. Best-effort — if this write fails the mirror is merely stale
	// (behind the server), which the next gs sync reconciles as "already in
	// sync"; the reverse (mirror ahead of the server) is what must never happen.
	// The mirror records the PERSISTENT manifest only: drained resolves rode
	// the pushed blob for the server's hook to consume, but the on-disk
	// manifest never carries them, and ManifestMirrored byte-compares the two —
	// a resolves-bearing mirror wedges post-land sync/cleanup as "changes the
	// server has not seen".
	if target.IsLane() {
		_ = lane.Pin(ctx, opts.Workdir, target)
		switch {
		case opts.ClearManifest:
			// The server holds no manifest now: the next push leases on
			// its absence.
			_ = lane.SetLease(ctx, opts.Workdir, target, "")
		case manifestBlobSHA != "":
			// The server holds the manifest this push sent: the next push
			// leases on it. A push without one leaves the lease alone.
			_ = lane.SetLease(ctx, opts.Workdir, target, manifestBlobSHA)
		}
		if !opts.ManifestOnly {
			// A maintainer's clone has no fetch refspec covering the lane's
			// tip until gs checkout adds one; keep the tracking ref current
			// either way, as a push to refs/heads/* does.
			_ = updateLocalRef(ctx, opts.Workdir, target.Tracking(remote), headOf(ctx, opts.Workdir, branch))
		}
	}
	if manifestBlobSHA != "" {
		// On marshal failure, skip the mirror advance rather than fall back to
		// the resolves-bearing blob: a stale mirror is safe, a resolves-bearing
		// one recreates the wedge.
		if blob, berr := manifest.MarshalPersistent(m); berr == nil {
			_ = repostate.UpdateManifestMirrorRef(ctx, opts.Workdir, branch, blob)
		}
	}

	// Clear sidecars on success.
	_ = manifest.ClearPendingForce(opts.Workdir)
	_ = manifest.ClearPendingResolves(opts.Workdir)
	_ = manifest.ClearPushRejected(opts.Workdir)
	if !opts.ManifestOnly {
		_ = setUpstream(ctx, opts.Workdir, remote, branch)
	}
	return res, nil
}

// patchsetLineRe matches the hook's `gs-patchset <R> <num> <kind> <P>` output.
// Git prefixes hook stdout with "remote: " on the way to the client, and the
// hook itself already prefixes with "remote: ", so the wire form is doubled.
// Accept one or more "remote: " prefixes to stay compatible with the unit
// tests in push_test.go (which feed the single-prefixed form directly).
var patchsetLineRe = regexp.MustCompile(`(?m)^(?:remote:\s+)+gs-patchset (R[0-9]+) ([0-9]+) (\S+) (P[0-9]+)`)

// mirrorWarnLineRe matches the post-receive hook's
// `gs-mirror-failing <ref> <at> <error...>` output. Same doubled
// "remote: " prefix handling as patchsetLineRe. The error runs to end of
// line, but git wraps hook stderr with a trailing CR-based erase sequence on
// some terminals, so trim trailing whitespace/CR.
var mirrorWarnLineRe = regexp.MustCompile(`(?m)^(?:remote:\s+)+gs-mirror-failing (\S+) (\S+) ([^\r\n]+)`)

func parseMirrorWarningLines(out string) []MirrorWarning {
	matches := mirrorWarnLineRe.FindAllStringSubmatch(out, -1)
	var ws []MirrorWarning
	for _, m := range matches {
		ws = append(ws, MirrorWarning{
			Ref: m[1], At: m[2], Error: strings.TrimSpace(m[3]),
		})
	}
	return ws
}

// resolvedLineRe / resolveFailedLineRe match the pre-receive hook's
// `gs-resolved <thread-id>` and `gs-resolve-failed <thread-id> <reason>`
// outcome lines for drained --resolves (issue #169). Same doubled
// "remote: " prefix handling as patchsetLineRe.
var (
	resolvedLineRe      = regexp.MustCompile(`(?m)^(?:remote:\s+)+gs-resolved (\S+)\s*$`)
	resolveFailedLineRe = regexp.MustCompile(`(?m)^(?:remote:\s+)+gs-resolve-failed (\S+) ([^\r\n]+)`)
)

func parseResolveLines(out string) (resolved []string, failures []ResolveFailure) {
	for _, m := range resolvedLineRe.FindAllStringSubmatch(out, -1) {
		resolved = append(resolved, m[1])
	}
	for _, m := range resolveFailedLineRe.FindAllStringSubmatch(out, -1) {
		failures = append(failures, ResolveFailure{
			ThreadID: m[1], Reason: strings.TrimSpace(m[2]),
		})
	}
	return resolved, failures
}

// recordNoticeRe matches the post-receive's lines for a push git committed
// and the server did not record (hooksocket.go, recordFailureLine), with
// the same doubled "remote: " prefix handling as patchsetLineRe.
var recordNoticeRe = regexp.MustCompile(`(?m)^(?:remote:\s+)+(?:error: )?((?:the push is saved|recording the push failed)[^\r\n]*)`)

// parseRecordNotices returns the text of each record notice line.
func parseRecordNotices(out string) []string {
	var notes []string
	for _, m := range recordNoticeRe.FindAllStringSubmatch(out, -1) {
		notes = append(notes, strings.TrimSpace(m[1]))
	}
	return notes
}

func parsePatchsetLines(out string) []Patchset {
	matches := patchsetLineRe.FindAllStringSubmatch(out, -1)
	var ps []Patchset
	for _, m := range matches {
		num := 0
		_, _ = fmt.Sscanf(m[2], "%d", &num)
		ps = append(ps, Patchset{
			ReviewID: m[1], Num: num, Kind: m[3], PushID: m[4],
		})
	}
	return ps
}

// remoteURL returns the push URL for the named remote, or "" when it can't
// be read — Diagnose degrades to not naming the server.
func remoteURL(ctx context.Context, workdir, remote string) string {
	out, err := exec.CommandContext(ctx, "git", "-C", workdir, "remote", "get-url", remote).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// currentBranchName is manifest.CurrentBranch with push's recovery hint for
// ErrNoBranch.
func currentBranchName(ctx context.Context, workdir string) (string, error) {
	b, err := manifest.CurrentBranch(ctx, workdir)
	if errors.Is(err, manifest.ErrNoBranch) {
		return "", repostate.RecoveryErr(
			"cannot determine branch",
			"gs checkout R<n>   (or 'gs top')",
		)
	}
	return b, err
}

func hashObject(ctx context.Context, workdir string, body []byte) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", workdir, "hash-object", "-w", "--stdin")
	cmd.Stdin = bytes.NewReader(body)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("hash-object: %w\n%s", err, stderr.String())
	}
	return strings.TrimSpace(stdout.String()), nil
}

// deleteLocalRef removes a local ref; best-effort (the staging ref is
// scratch state — a leftover is overwritten by the next push).
func deleteLocalRef(ctx context.Context, workdir, ref string) {
	_ = exec.CommandContext(ctx, "git", "-C", workdir, "update-ref", "-d", ref).Run()
}

func updateLocalRef(ctx context.Context, workdir, ref, sha string) error {
	cmd := exec.CommandContext(ctx, "git", "-C", workdir, "update-ref", ref, sha)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("update-ref %s: %w\n%s", ref, err, stderr.String())
	}
	return nil
}

func setUpstream(ctx context.Context, workdir, remote, branch string) error {
	if remote == "" || branch == "" {
		return nil
	}
	cmd := exec.CommandContext(ctx, "git", "-C", workdir,
		"branch", "--set-upstream-to="+lane.For(ctx, workdir, branch).Upstream(remote), branch)
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	return cmd.Run()
}

func mergeUnique(existing, additions []string) []string {
	if len(additions) == 0 {
		return existing
	}
	seen := map[string]struct{}{}
	for _, s := range existing {
		seen[s] = struct{}{}
	}
	out := existing
	for _, s := range additions {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

// headOf is the commit the local branch points at, "" when unreadable.
// refuseUncoveredUnderChangedManifest refuses a push that would change the
// server's manifest while commits no review covers sit above the stack's
// top review. The server takes a manifest only when its branch_tip is the
// branch tip, so such a push is refused there, after which every push and
// sync reads as "last push was rejected". With the manifest unchanged the
// uncovered commits push as a plain branch update, so that stays allowed.
func refuseUncoveredUnderChangedManifest(ctx context.Context, workdir, branch string, m *manifest.Manifest) error {
	if m == nil || len(m.Reviews) == 0 || m.BranchTip == "" {
		return nil
	}
	tip := headOf(ctx, workdir, branch)
	if tip == "" || tip == m.BranchTip || !isAncestor(ctx, workdir, m.BranchTip, tip) {
		return nil
	}
	if len(m.Resolves) == 0 && repostate.ManifestMirrored(ctx, workdir, m) {
		return nil
	}
	n, err := countRange(ctx, workdir, m.BranchTip, tip)
	if err != nil {
		return err
	}
	top := m.Reviews[len(m.Reviews)-1].ReviewID
	what := "1 commit above " + top + " is"
	if n != 1 {
		what = fmt.Sprintf("%d commits above %s are", n, top)
	}
	return &repostate.Recovery{
		Msg:  what + " in no review, and the server takes a change to the stack only when every commit on the branch is in one; nothing was pushed",
		Next: `gs review create -t "<title>"   (carves them into a review on top and pushes)`,
		Code: "uncovered_above_stack",
	}
}

func headOf(ctx context.Context, workdir, branch string) string {
	return headOfRef(ctx, workdir, "refs/heads/"+branch)
}

// headOfRef is what ref points at, "" when it does not exist.
func headOfRef(ctx context.Context, workdir, ref string) string {
	out, err := exec.CommandContext(ctx, "git", "-C", workdir, "rev-parse", "--verify", "--quiet", ref).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// remoteHasRef reports whether remote has ref. An unreadable remote reads
// as having it, so a caller never acts on a ref it could not see gone.
func remoteHasRef(ctx context.Context, workdir, remote, ref string) bool {
	out, err := exec.CommandContext(ctx, "git", "-C", workdir, "ls-remote", remote, ref).Output()
	return err != nil || strings.TrimSpace(string(out)) != ""
}
