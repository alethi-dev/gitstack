// Package repostate detects "is the repo in a state where a destructive
// command would corrupt something?" Every gs write command calls
// MustBeClean before doing real work. gs status surfaces the same flags
// as a banner.
package repostate

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"os/exec"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

type State struct {
	InFlight         bool
	InFlightOp       string // "commit" | "amend" | "sync" | "revert" | "pick" | "" (unknown)
	InFlightReviewID string // best-effort, may be ""

	// Bisecting is set while a `git bisect` is in progress; BisectStart is
	// the branch (or commit) it started from and returns to on reset.
	Bisecting   bool
	BisectStart string

	WrongPosition bool // HEAD not at any review tip and manifest has reviews

	ManifestDrift bool // local manifest digest differs from server's
	PushRejected  bool // sidecar present
	// Blocked is the server's block sentence when the last push was
	// refused because the repo's maintainers blocked the pusher. It is no
	// out-of-sync latch (PushRejected stays false): the next push asks the
	// server again.
	Blocked string
}

func (s State) Any() bool {
	return s.InFlight || s.Bisecting || s.WrongPosition || s.ManifestDrift || s.PushRejected
}

// ServerFetch returns the server's manifest blob digest for the given branch.
// Returning ("", nil) is treated as "drift unknown" — the detector won't
// speculate.
type ServerFetch func(ctx context.Context, repo, branch string) (manifestDigest string, err error)

type Opts struct {
	Workdir     string
	SkipServer  bool // tests + offline callers
	Repo        string
	ServerFetch ServerFetch
}

func Detect(ctx context.Context, opts Opts) (State, error) {
	s := State{}

	if gsstate.RebaseInProgress(opts.Workdir) || gsstate.RevertInProgress(opts.Workdir) || restackLeftOpen(opts.Workdir) || pickPaused(opts.Workdir) {
		s.InFlight = true
		if st, err := gsstate.Read(opts.Workdir); err == nil && st != nil {
			s.InFlightReviewID = st.ReviewID
			switch {
			case st.Pick != nil:
				// A pick paused anywhere, including the restack above a
				// mid-stack insert, resumes through gs pick.
				s.InFlightOp = "pick"
			case st.Operation == gsstate.OpAmendReplace:
				s.InFlightOp = "amend"
			case st.Operation == gsstate.OpCommitInsert:
				s.InFlightOp = "commit"
			case st.Operation == gsstate.OpSyncRestack:
				s.InFlightOp = "sync"
			case st.Operation == gsstate.OpRevert:
				s.InFlightOp = "revert"
			}
		}
	}

	s.BisectStart, s.Bisecting = gsstate.BisectStart(opts.Workdir)

	if pr, err := manifest.LoadPushRejected(opts.Workdir); err == nil && pr != nil {
		if pr.Code == "blocked" {
			s.Blocked = pr.Reason
		} else {
			s.PushRejected = true
		}
	}

	m, err := manifest.Load(opts.Workdir)
	switch {
	case errors.Is(err, manifest.ErrNotFound):
		return s, nil
	case err != nil:
		return s, err
	}
	if len(m.Reviews) == 0 {
		return s, nil
	}

	if head, herr := headSHA(ctx, opts.Workdir); herr == nil {
		s.WrongPosition = !headAtKnownTip(ctx, opts.Workdir, head, m.Reviews)
	}

	if !opts.SkipServer && opts.ServerFetch != nil {
		if localBlob, berr := manifest.MarshalBlob(m); berr == nil {
			localDigest := HashHex(localBlob)
			remoteDigest, ferr := opts.ServerFetch(ctx, opts.Repo, m.Branch)
			if ferr == nil && remoteDigest != "" && remoteDigest != localDigest {
				s.ManifestDrift = true
			}
		}
	}

	return s, nil
}

// restackLeftOpen reports a commit, amend or sync whose rebase git has
// finished but gs has not: commitop.Continue refused to remap a restack that
// lost a commit, so the branch is rebased while the manifest still names the
// old tips. It stays in flight until --continue or --abort settles it. Only
// states that record the branch tip to restore count; an older gs wrote none.
func restackLeftOpen(workdir string) bool {
	st, err := gsstate.Read(workdir)
	return err == nil && st != nil && st.Kind == gsstate.KindRebaseInProgress && st.OrigBranchTip != ""
}

// pickPaused reports a `gs pick` stopped before it recorded a commit (a
// conflict or a refusing hook): no git rebase or revert is in progress,
// only the pick's own state.
func pickPaused(workdir string) bool {
	st, err := gsstate.Read(workdir)
	return err == nil && st != nil && st.Pick != nil
}

// MustBeClean returns nil when no flag is set; otherwise a *Recovery whose
// next: line is the highest-precedence remediation.
func (s State) MustBeClean() error {
	switch {
	case s.InFlight:
		// Name the paused operation: its next: line resumes that verb.
		// Commit and amend pause in the rebase of the reviews above them.
		msg, code := "rebase in progress", "rebase_in_progress"
		switch s.InFlightOp {
		case "pick":
			msg, code = "pick in progress", "pick_in_progress"
		case "sync":
			msg, code = "sync in progress", "sync_in_progress"
		case "revert":
			msg, code = "revert in progress", "revert_in_progress"
		}
		return &Recovery{
			Msg:  msg + atReview(s.InFlightReviewID),
			Next: continueCommandFor(s.InFlightOp),
			Code: code,
		}
	case s.Bisecting:
		// Ahead of WrongPosition: the bisect detached HEAD on purpose.
		return bisectRecovery(s.BisectStart)
	case s.PushRejected:
		return &Recovery{
			Msg:  "last push was rejected; local and remote are out of sync",
			Next: "gs sync",
			Code: "push_rejected",
		}
	case s.ManifestDrift:
		return &Recovery{
			Msg:  "local manifest diverged from server",
			Next: "gs sync",
			Code: "manifest_diverged",
		}
	case s.WrongPosition:
		return &Recovery{
			Msg:  "HEAD is not at any review tip - committing here would corrupt the stack",
			Next: "gs top",
			Code: "not_at_review_tip",
		}
	}
	return nil
}

// BisectRefusal returns the bisect_in_progress recovery while a bisect is
// in progress in workdir, else nil. It is the gate for verbs that move HEAD
// or the branch but stay usable in MustBeClean's other states (navigation,
// sync, cleanup).
func BisectRefusal(workdir string) error {
	start, ok := gsstate.BisectStart(workdir)
	if !ok {
		return nil
	}
	return bisectRecovery(start)
}

func bisectRecovery(start string) *Recovery {
	msg := "bisect in progress"
	if start != "" {
		msg += " (started on " + start + ")"
	}
	return &Recovery{
		Msg:  msg + "; gs write verbs would act on the commit the bisect checked out",
		Next: "gs bisect reset   (returns to where the bisect started)",
		Code: "bisect_in_progress",
	}
}

// MustBeCleanForForcedPush is MustBeClean with the PushRejected latch
// ignored. The latch exists to route a failed push through gs sync, but an
// explicit `gs push --force` is itself a recovery command: latching it out
// left --force unreachable exactly when it was needed, with the latch and a
// sync that saw nothing to do pointing at each other. Every other flag still
// gates — a forced push over an in-flight rebase or from the wrong stack
// position corrupts state force cannot fix.
func (s State) MustBeCleanForForcedPush() error {
	s.PushRejected = false
	return s.MustBeClean()
}

func atReview(id string) string {
	if id == "" {
		return ""
	}
	return " at " + id
}

func continueCommandFor(op string) string {
	switch op {
	case "sync":
		return "gs sync --continue   (or 'gs sync --abort' to discard)"
	case "amend":
		return "gs amend --continue   (or 'gs amend --abort' to discard)"
	case "revert":
		return "gs revert --continue   (or 'gs revert --abort' to discard)"
	case "pick":
		return "resolve, gs add <files>, then gs pick --continue   (or 'gs pick --abort' to discard)"
	default:
		return "gs commit --continue   (or 'gs commit --abort' to discard)"
	}
}

// headAtKnownTip reports whether HEAD is at a position the gate considers
// safe for destructive commands. Either HEAD matches a review tip, or HEAD
// is at the git branch tip — the latter is where the user lands after
// appending commits before carving the next review, so we must not treat it
// as a broken state.
func headAtKnownTip(ctx context.Context, wd, head string, reviews []manifest.ManifestRow) bool {
	for _, r := range reviews {
		if r.TipSHA == head {
			return true
		}
	}
	tip, err := branchTipSHA(ctx, wd)
	return err == nil && tip == head
}

func headSHA(ctx context.Context, wd string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "HEAD").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// branchTipSHA returns the SHA at the tip of the symbolic branch HEAD points
// to. When HEAD is detached, the inner symbolic-ref fails and we return an
// error — callers should treat that as "no branch tip to compare against."
func branchTipSHA(ctx context.Context, wd string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "symbolic-ref", "--quiet", "HEAD").Output()
	if err != nil {
		return "", err
	}
	ref := strings.TrimSpace(string(out))
	tip, err := exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", ref).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(tip)), nil
}

// HashHex returns the SHA-1 hex of b. Exposed so push-time drift checks can
// compute a local digest against whatever the server-side fetcher returns.
// (The server-side comparison uses git hash-object semantics; callers that
// need parity with `git hash-object` should use that helper instead.)
func HashHex(b []byte) string {
	h := sha1.Sum(b)
	return hex.EncodeToString(h[:])
}

// ManifestMirrored reports whether m's content matches the blob at the local
// manifest mirror ref (refs/gitstack/branches/<m.Branch>/manifest — advanced
// only by a successful push or a sync, never by local carves/commits). True
// means the server has seen this exact manifest, so clearing the on-disk copy
// loses nothing; false means the on-disk file may be the ONLY copy (e.g. an
// unpushed `gs review create --no-push` carve) and must not be discarded.
func ManifestMirrored(ctx context.Context, workdir string, m *manifest.Manifest) bool {
	if m == nil || m.Branch == "" {
		return false
	}
	blob, err := manifest.MarshalPersistent(m)
	if err != nil {
		return false
	}
	body, err := readMirrorBlob(ctx, workdir, m.Branch)
	if err != nil {
		return false
	}
	// Compare persistent content only. Mirrors written before push stripped
	// drained resolves carry the transient thread ids; the on-disk manifest
	// never does, and that difference must not read as "the server hasn't
	// seen this manifest" — it wedged post-land sync/cleanup.
	mm, err := manifest.UnmarshalValid(body)
	if err != nil {
		// Unparseable mirror (e.g. a newer schema's field tripping
		// DisallowUnknownFields): conservatively not mirrored, so the
		// on-disk copy is protected as a potential only-copy.
		return false
	}
	mirror, err := manifest.MarshalPersistent(mm)
	if err != nil {
		return false
	}
	return bytes.Equal(mirror, blob)
}

// BranchReviewsFunc lists every review the server holds for branch, in any
// status (open, landed, abandoned).
type BranchReviewsFunc func(ctx context.Context, branch string) ([]reviewclient.ReviewSummary, error)

// ManifestDisposable reports whether clearing the on-disk manifest m loses
// nothing: it carries no reviews, the server has seen this exact manifest
// (ManifestMirrored), or the server reports every review in it landed or
// abandoned (ManifestRetired). The last case catches a landed stack whose
// mirror ref was already deleted (sync after the server dropped the branch,
// cleanup elsewhere): without it the leftover file reads as an unpushed carve
// forever and blocks every other branch in the clone. A nil list skips the
// server question.
func ManifestDisposable(ctx context.Context, workdir string, m *manifest.Manifest, list BranchReviewsFunc) bool {
	if m == nil || len(m.Reviews) == 0 {
		return true
	}
	return ManifestMirrored(ctx, workdir, m) || ManifestRetired(ctx, m, list)
}

// ManifestRetired reports whether the server lists every review in m as
// landed or abandoned. Conservative: a nil list, a server error, or any
// review the server doesn't know (a carve it has never seen) or still holds
// open means the file may be the only copy of live work, so false.
func ManifestRetired(ctx context.Context, m *manifest.Manifest, list BranchReviewsFunc) bool {
	if list == nil || m == nil || m.Branch == "" || len(m.Reviews) == 0 {
		return false
	}
	reviews, err := list(ctx, m.Branch)
	if err != nil {
		return false
	}
	status := make(map[string]string, len(reviews))
	for _, r := range reviews {
		status[r.ReviewID] = r.Status
	}
	for _, row := range m.Reviews {
		switch status[row.ReviewID] {
		case "landed", "abandoned":
		default:
			return false
		}
	}
	return true
}

// LoadManifestMirror returns the manifest recorded at the branch's mirror ref,
// or nil when the ref is absent or unreadable. Rows present here are rows the
// server has seen — the provenance signal that separates an unpushed carve
// from a row the server dropped (landed or abandoned elsewhere).
func LoadManifestMirror(ctx context.Context, workdir, branch string) *manifest.Manifest {
	body, err := readMirrorBlob(ctx, workdir, branch)
	if err != nil {
		return nil
	}
	m, err := manifest.UnmarshalValid(body)
	if err != nil {
		return nil
	}
	return m
}

// UpdateManifestMirrorRef points the branch's mirror ref at blob — call it
// only with content the server is known to hold (a fetched manifest, or one
// the server just acked), never with local-only state.
func UpdateManifestMirrorRef(ctx context.Context, workdir, branch string, blob []byte) error {
	if branch == "" {
		return nil
	}
	hash := exec.CommandContext(ctx, "git", "-C", workdir, "hash-object", "-w", "--stdin")
	hash.Stdin = bytes.NewReader(blob)
	out, err := hash.Output()
	if err != nil {
		return err
	}
	return exec.CommandContext(ctx, "git", "-C", workdir, "update-ref",
		mirrorRef(branch), strings.TrimSpace(string(out))).Run()
}

// ClearManifestMirrorRef deletes the branch's mirror ref; absent is not an
// error.
func ClearManifestMirrorRef(ctx context.Context, workdir, branch string) {
	if branch == "" {
		return
	}
	_ = exec.CommandContext(ctx, "git", "-C", workdir, "update-ref", "-d", mirrorRef(branch)).Run()
}

func mirrorRef(branch string) string {
	return "refs/gitstack/branches/" + branch + "/manifest"
}

func readMirrorBlob(ctx context.Context, workdir, branch string) ([]byte, error) {
	return exec.CommandContext(ctx, "git", "-C", workdir, "cat-file", "blob", mirrorRef(branch)).Output()
}
