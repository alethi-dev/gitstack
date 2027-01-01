package repocache

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// The audit (docs/design/2026-10-17-cloud-storage.md, "Deletion safety"):
// the one listing of the whole bucket, a report and nothing more. It
// matches every file with the rows that name it and reports the files no
// row names. It never deletes and never blocks anything; no deleting job
// reads it (deletes.go). It runs at most daily (AuditEvery) and when an
// operator asks (gsadmin storage doctor).

const (
	// AuditEvery is how often the scheduled audit runs. Its last run is
	// kept in Postgres (refstore.ClaimSchedule), so restarts do not reset
	// it.
	AuditEvery = 24 * time.Hour
	// AuditCheckEvery is how often the job looks whether the audit is due;
	// it also looks at start.
	AuditCheckEvery = time.Hour
)

// LeftoverPrefix holds the bucket objects of the removed restore counter
// (the storage sequence, gitstack-seq/<number>). Nothing reads or writes
// them any more; the audit reports them as known leftovers, which an
// operator may delete by hand.
const LeftoverPrefix = "gitstack-seq/"

// AuditReport is what one audit found.
type AuditReport struct {
	// Files counts every file in the bucket.
	Files int
	// ByRepo is every listed file under repos/<id>/packs/, by repo id, as
	// listed before any row was read (what explain lists per repo).
	ByRepo map[string][]objstore.Object
	// Unrecorded lists the keys no row names, still there on a second look
	// after the rows were read: a pack file with no pack row, upload
	// record or sweep claim, any other key under repos/, and any key at
	// the root that is neither the binding marker nor a known leftover.
	// Nothing deletes them.
	Unrecorded []string
	// Rowless counts, per repo id, the unrecorded files of a repo with no
	// repo_state row that the purge never removed: files from another
	// database, or a restore that lost the repo.
	Rowless map[string]int
	// Purging counts the files of purged repos whose purge has not
	// finished; the next purge pass deletes them.
	Purging int
	// Replaced names the rewrite whose mark stands on a store (marker.go),
	// by store. One that a repo is on is offline: the database was restored
	// to before the rewrite.
	Replaced map[string]string
	// Leftovers counts the known leftovers under LeftoverPrefix.
	Leftovers int
}

// Audit lists the whole bucket once, then reads the rows, and reports
// what no row accounts for. The listing comes first: an upload records
// itself before its first byte, so every file the listing sees is
// accounted for by the rows read after it unless it is unrecorded. The
// other race, a file the sweep or the tombstone cleanup deleted after the
// listing with its row gone by the time the rows were read (both delete
// the file first, then the row), is told apart by a second listing of the
// suspects' prefixes after the rows.
func Audit(ctx context.Context, refs *refstore.Store, objs objstore.Store) (AuditReport, error) {
	rep := AuditReport{ByRepo: map[string][]objstore.Object{}, Rowless: map[string]int{}, Replaced: map[string]string{}}
	restored := map[string]bool{}
	var all []objstore.Object
	if err := objs.List(ctx, "", func(o objstore.Object) error {
		all = append(all, o)
		return nil
	}); err != nil {
		return rep, fmt.Errorf("repocache: audit: list the bucket: %w", err)
	}
	rep.Files = len(all)
	accounts, err := refs.FileAccounts(ctx)
	if err != nil {
		return rep, err
	}
	var suspects []objstore.Object
	for _, o := range all {
		repo, file, isPack := parsePackKey(o.Key)
		if id, ok := repoOfKey(o.Key); ok && strings.HasPrefix(o.Key, "repos/"+id+"/packs/") {
			rep.ByRepo[id] = append(rep.ByRepo[id], o)
		}
		switch {
		case o.Key == BindingKey:
		case isMarker(o.Key):
			switch store, kind, id, _ := parseMarker(o.Key); kind {
			case replacedMarker:
				rep.Replaced[store] = id
			case restoredMarker:
				restored[id] = true
			}
		case strings.HasPrefix(o.Key, LeftoverPrefix):
			rep.Leftovers++
		case isPack && accounts[repo][file] != "":
		default:
			suspects = append(suspects, o)
		}
	}
	maps.DeleteFunc(rep.Replaced, func(_, id string) bool { return restored[id] })
	if len(suspects) == 0 {
		return rep, nil
	}
	present, err := stillPresent(ctx, objs, suspects)
	if err != nil {
		return rep, err
	}
	stored, err := refs.Repos(ctx)
	if err != nil {
		return rep, err
	}
	hasRow := map[string]bool{}
	for _, r := range stored {
		hasRow[r.ID] = true
	}
	purged := map[string]bool{}
	for _, o := range suspects {
		if !present[o.Key] {
			continue
		}
		repo, inRepo := repoOfKey(o.Key)
		if inRepo && !hasRow[repo] {
			p, ok := purged[repo]
			if !ok {
				if p, err = refs.IsPurged(ctx, repo); err != nil {
					return rep, err
				}
				purged[repo] = p
			}
			if p {
				rep.Purging++
				continue
			}
			rep.Rowless[repo]++
		}
		rep.Unrecorded = append(rep.Unrecorded, o.Key)
	}
	return rep, nil
}

// stillPresent lists again the prefixes of the suspects (each repo's, or
// the whole bucket for one at the root) and reports which are still
// there.
func stillPresent(ctx context.Context, objs objstore.Store, suspects []objstore.Object) (map[string]bool, error) {
	var prefixes []string
	for _, o := range suspects {
		p := ""
		if repo, ok := repoOfKey(o.Key); ok {
			p = "repos/" + repo + "/"
		}
		if !slices.Contains(prefixes, p) {
			prefixes = append(prefixes, p)
		}
	}
	if slices.Contains(prefixes, "") {
		prefixes = []string{""}
	}
	present := map[string]bool{}
	for _, p := range prefixes {
		if err := objs.List(ctx, p, func(o objstore.Object) error {
			present[o.Key] = true
			return nil
		}); err != nil {
			return nil, fmt.Errorf("repocache: audit: list the bucket again: %w", err)
		}
	}
	return present, nil
}

// repoOfKey is the repo id of a key under repos/<id>/.
func repoOfKey(key string) (string, bool) {
	rest, ok := strings.CutPrefix(key, "repos/")
	if !ok {
		return "", false
	}
	id, _, ok := strings.Cut(rest, "/")
	return id, ok && repoIDRe.MatchString(id)
}

// AuditJob is the scheduled audit: at start and every hour it looks when
// the audit last ran, and once more than AuditEvery has passed it lists
// the bucket and logs what no row names. It deletes nothing.
func (m *Manager) AuditJob() jobs.Job {
	return jobs.Job{Name: "storage-audit", Scope: jobs.Cluster, Interval: AuditCheckEvery, Immediate: true,
		Run: func(ctx context.Context) { runAuditIfDue(ctx, m.opts.Refs, m.opts.Objects, m.opts.Logger) }}
}

// runAuditIfDue runs the audit when its claim wins, and gives the claim
// back when the audit fails, so the next check tries again.
func runAuditIfDue(ctx context.Context, refs *refstore.Store, objs objstore.Store, logger *slog.Logger) {
	runIfDue(ctx, refs, refstore.ScheduleAudit, AuditEvery, logger, func(ctx context.Context) error {
		return logAudit(ctx, refs, objs, logger)
	})
}

// logAudit runs the audit and logs what it found; the error is the
// audit's, when it failed.
func logAudit(ctx context.Context, refs *refstore.Store, objs objstore.Store, logger *slog.Logger) error {
	rep, err := Audit(ctx, refs, objs)
	switch {
	case err != nil:
		logger.Warn("repocache: the bucket audit failed", "err", err)
		return err
	case len(rep.Unrecorded) > 0:
		logger.Warn("repocache: the bucket audit found files no row names; nothing deletes them",
			"files", rep.Files, "unrecorded", len(rep.Unrecorded), "rowless_repos", len(rep.Rowless),
			"keys", sample(rep.Unrecorded), "leftovers", rep.Leftovers, "purging", rep.Purging)
	default:
		logger.Info("repocache: the bucket audit found every file named by a row",
			"files", rep.Files, "leftovers", rep.Leftovers, "purging", rep.Purging)
	}
	return nil
}
