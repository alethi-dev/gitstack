package storageview

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/health"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// The problems the explain and doctor views report, each with the exact
// command to run next and the guide section that explains it. The guide
// is docs/guides/cloud-storage/README.md; its "Debugging playbook"
// section has one heading per anchor below, so a problem line and the
// playbook stay one-to-one.

const guide = "docs/guides/cloud-storage/README.md"

// Playbook anchors (headings under "Debugging playbook" in the guide).
const (
	pbNotConnected = "#the-storage-is-not-connected"
	pbCheckFailed  = "#an-integrity-check-failed"
	pbAnomaly      = "#a-ref-anomaly-is-open"
	pbPaused       = "#deletes-are-paused"
	pbUnrecorded   = "#unrecorded-bucket-files"
	pbUpload       = "#an-upload-never-finished"
	pbLease        = "#a-lease-is-stuck"
	pbDisk         = "#disk-space-is-low"
	pbBinding      = "#the-bucket-binding-does-not-match"
	pbNotLinked    = "#the-bucket-is-not-linked"
	pbReplay       = "#a-push-waits-for-its-replay"
	pbForgotten    = "#the-database-forgot-a-history-rewrite"
	pbTruthApp     = "#the-app-and-the-truth-disagree-on-a-repo"
)

// Thresholds the views judge by.
const (
	// uploadStaleAfter is how old an unfinished upload must be before the
	// doctor counts it as left behind rather than still running; the
	// sweep deletes it once it is the delete age old.
	uploadStaleAfter = time.Hour
	// sweepLate is how much past the delete age an upload record may get
	// while deletes run before the sweep is late (it runs daily).
	sweepLate = 25 * time.Hour
)

// hints builds the commands a fix names for the environment the server
// runs in. In the sandbox they are bare; anywhere else gsadmin gets
// --env <Env> and the mage shortcuts --env prod, so a pasted fix reaches
// the server that printed it. A fix that writes to the storage's
// database is never a plain command outside the sandbox: it is a manual
// step with the shortcut's --write, which asks before it runs.
type hints struct {
	// Env is gsadmin's name for the server's environment; "" is the
	// sandbox.
	Env string
	// DeleteAge is how old junk must be before the jobs delete it.
	DeleteAge time.Duration
}

func (vw *View) hints() hints {
	return hints{Env: vw.cfg.HintEnv, DeleteAge: vw.deleteAge()}
}

// age says how long DeleteAge is, in days when it is whole days.
func (h hints) age() string {
	if d := h.DeleteAge; d >= 24*time.Hour && d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%d days", d/(24*time.Hour))
	}
	return h.DeleteAge.String()
}

// gsadmin is a gsadmin storage command: gsadmin [--env E] storage <args>.
func (h hints) gsadmin(args ...string) string {
	if h.Env != "" {
		return "gsadmin --env " + h.Env + " storage " + strings.Join(args, " ")
	}
	return "gsadmin storage " + strings.Join(args, " ")
}

// rewrite is a gsadmin rewrite command.
func (h hints) rewrite(args ...string) string {
	return strings.Replace(h.gsadmin(args...), " storage ", " rewrite ", 1)
}

// replacedProblem is a repo on a store that rewrite id replaced: the
// database was restored to before the rewrite.
func replacedProblem(repo gitserver.RepoID, id string, h hints) gitserver.StorageProblem {
	return problem(gitserver.ProblemFail, "rewrite_forgotten", repo,
		fmt.Sprintf("%s is offline: rewrite %s of its history is not in the database, which was restored to before it. Serving the repo as the database has it would bring back what the rewrite removed.", repoArg(repo), id),
		h.rewrite("recover", repoArg(repo)), pbForgotten)
}

// mage is a read-only mage storage shortcut: mage storage <sub> [--env prod] <args>.
func (h hints) mage(sub string, args ...string) string {
	cmd := "mage storage " + sub
	if h.Env != "" {
		cmd += " --env prod"
	}
	if len(args) > 0 {
		cmd += " " + strings.Join(args, " ")
	}
	return cmd
}

// psqlRead is a read-only query through mage storage psql.
func (h hints) psqlRead(query string) string { return h.mage("psql", strconv.Quote(query)) }

// psqlWrite is a query that writes: in the sandbox a plain command, else
// a manual operator step with --write.
func (h hints) psqlWrite(query string) string {
	if h.Env == "" {
		return h.mage("psql", strconv.Quote(query))
	}
	return "by hand, once you have checked it (a write): " + h.mage("psql", "--write", strconv.Quote(query))
}

func problem(sev, code string, repo gitserver.RepoID, what, fix, anchor string) gitserver.StorageProblem {
	return gitserver.StorageProblem{Severity: sev, Code: code, Repo: repo, What: what, Fix: fix, Guide: guide + anchor}
}

// storeOf is the id a repo's storage rows and files are under.
func storeOf(st gitserver.StorageRepo) string {
	if st.Store != "" {
		return st.Store
	}
	return st.Repo.ID
}

// repoArg is how a command names repo: ns/name, else its id.
func repoArg(repo gitserver.RepoID) string {
	if _, _, ok := repo.NamespaceName(); ok {
		return repo.String()
	}
	return repo.ID
}

// repoProblems lists what is wrong with one explained repo. The pause is
// storage-wide and not listed here (pauseProblem).
func repoProblems(e *gitserver.StorageExplain, now time.Time, h hints) []gitserver.StorageProblem {
	repo := e.Status.Repo
	arg := repoArg(repo)
	out := coreProblems(e, now, h)
	add := func(p gitserver.StorageProblem) { out = append(out, p) }
	if c := e.Checks; c.Failing {
		what := fmt.Sprintf("The %s check failed %s ago: %s.", c.FailedKind, now.Sub(c.FailedAt).Round(time.Second), firstLine(c.FailedError))
		fix := h.gsadmin("check", arg)
		if c.FailedKind == "full" {
			fix = h.gsadmin("check", "--full", arg)
		}
		if strings.Contains(c.FailedError, "not found") {
			what += " A bucket file a row names is missing; restore it from a backup, then check again."
		}
		add(problem(gitserver.ProblemFail, "check_failed", repo, what, fix, pbCheckFailed))
	}
	for _, a := range e.Anomalies {
		add(problem(gitserver.ProblemFail, "anomaly", repo,
			fmt.Sprintf("Ref anomaly %d: %s %s (was %s, seen %s). The integrity check fails until it is resolved.",
				a.ID, a.Kind, a.Ref, shortOID(a.Old), a.Seen.UTC().Format(time.RFC3339)),
			h.psqlWrite(refstore.ResolveAnomalyQuery(a.ID)), pbAnomaly))
	}
	if p := e.Packs; len(p.Unrecorded) > 0 {
		add(problem(gitserver.ProblemWarn, "unrecorded_files", repo,
			fmt.Sprintf("%d bucket files have no pack row, upload record or claim. Nothing deletes them; they are only space unless a restore lost their rows.", len(p.Unrecorded)),
			h.mage("bucket", "ls", "--recursive", "repos/"+storeOf(e.Status)+"/packs/"), pbUnrecorded))
	}
	// Unfinished uploads are no problem of the repo's: they wait for the
	// orphan sweep, and the doctor reports a sweep that falls behind.
	return out
}

// pauseProblem reports a standing delete pause; nil when deletes run.
func pauseProblem(p *gitserver.StoragePause, now time.Time, h hints) *gitserver.StorageProblem {
	if p == nil || !p.Paused {
		return nil
	}
	pr := problem(gitserver.ProblemWarn, "deletes_paused", gitserver.RepoID{},
		fmt.Sprintf("Deletes are paused (storage-wide) since %s ago by %s: %s. The orphan sweep, tombstone cleanup and purge delete nothing.",
			now.Sub(p.At).Round(time.Second), p.By, p.Reason),
		h.gsadmin("resume-deletes"), pbPaused)
	return &pr
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimRight(s, ".")
}

func shortOID(oid string) string {
	switch {
	case oid == "":
		return "absent"
	case len(oid) > 12:
		return oid[:12]
	}
	return oid
}

// coreProblems lists what is wrong with one repo beyond the checks and
// anomalies: a repo the app and the
// truth disagree on, pushes waiting for their replay, an expired lease.
func coreProblems(e *gitserver.StorageExplain, now time.Time, h hints) []gitserver.StorageProblem {
	st := e.Status
	repo := st.Repo
	var out []gitserver.StorageProblem
	switch {
	case st.State == gitserver.StorageDeleted:
	case !e.Stored:
		out = append(out, problem(gitserver.ProblemFail, "not_in_truth", repo,
			"The app lists this repo but storage has no row for it, so it reads as not found: the purge removed it, or its row was lost.",
			h.psqlRead(refstore.PurgedQuery(repo.ID)), pbTruthApp))
	case strings.HasPrefix(st.Reason, deletedListedReason):
		out = append(out, problem(gitserver.ProblemFail, "deleted_in_truth", repo,
			fmt.Sprintf("The app lists this repo but storage marks it deleted since %s, so it reads as not found: a delete that ended before the app's row went, or a mark made by hand. Delete the repo in the app if it is gone; the purge removes its storage rows after the delete age.",
				st.DeletedAt.UTC().Format(time.RFC3339)),
			h.psqlRead(refstore.RepoStateQuery(storeOf(st))), pbTruthApp))
	case strings.HasPrefix(st.Reason, truthOnlyReason):
		out = append(out, problem(gitserver.ProblemWarn, "truth_only", repo,
			"Storage holds this live repo but the app does not list it: its registry row is gone, so nothing serves it.",
			h.psqlRead(refstore.RepoStateQuery(storeOf(st))), pbTruthApp))
	}
	if st.PendingPushes > 0 && len(e.Replays) > 0 {
		wait := now.Sub(e.Replays[0].Created)
		sev, code := gitserver.ProblemWarn, "replay_waiting"
		if wait >= health.StorageReplayAlarm {
			sev, code = gitserver.ProblemFail, "replay_stuck"
		}
		what := fmt.Sprintf("%d pushes have their refs in storage, but their post-receive work (review records, events, the mirror push, the CI sweep) never ran; the oldest has waited %s. The repo's next write, or the replay job within a minute or two, finishes them.",
			st.PendingPushes, wait.Round(time.Second))
		if st.PendingPushes == 1 {
			what = fmt.Sprintf("1 push has its refs in storage, but its post-receive work (review records, events, the mirror push, the CI sweep) never ran; it has waited %s. The repo's next write, or the replay job within a minute or two, finishes it.",
				wait.Round(time.Second))
		}
		out = append(out, problem(sev, code, repo, what, `grep "replay a pending push" <the server log>`, pbReplay))
	}
	if l := e.Lease; l != nil && !l.Live {
		out = append(out, problem(gitserver.ProblemWarn, "lease_expired", repo,
			fmt.Sprintf("The write lease is held by %s (epoch %d) and expired %s ago: a process died holding it. The repo's next write takes it over.",
				l.Holder, l.Epoch, now.Sub(l.Expires).Round(time.Second)),
			h.gsadmin("explain", repoArg(repo)), pbLease))
	}
	return out
}
