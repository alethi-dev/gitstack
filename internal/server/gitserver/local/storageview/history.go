package storageview

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// A repo's history, from what the storage records today. No table keeps
// a ref's past values: repo_refs holds each ref's current value and the
// version that set it, so a version's moves show only the refs that have
// not moved since. Checks and pauses keep only their latest record, and
// swaps show in the replaced pack rows. Every gap is said in Notes, never
// filled in.

// StorageHistory implements gitserver.StorageInspector.
func (vw *View) StorageHistory(ctx context.Context, repo gitserver.RepoID, req gitserver.StorageHistoryRequest) (gitserver.StorageHistory, error) {
	h := gitserver.StorageHistory{Repo: repo, Versions: []gitserver.StorageVersion{}, Events: []gitserver.StorageEvent{}}
	ref := historyRef(req.Ref)
	row, err := vw.refs.RepoRow(ctx, repo.ID)
	if errors.Is(err, refstore.ErrRepoNotFound) {
		h.Notes = append(h.Notes, "The storage has no rows for this repo: it was never stored, or the purge removed it.")
		return h, nil
	}
	if err != nil {
		return h, err
	}
	h.Version = row.Version
	refs, err := vw.refs.RefRows(ctx, repo.ID)
	if err != nil {
		return h, err
	}
	packs, err := vw.refs.PackRows(ctx, repo.ID)
	if err != nil {
		return h, err
	}
	checks, err := vw.refs.CheckRow(ctx, repo.ID)
	if err != nil {
		return h, err
	}
	records, err := vw.refs.RepoRecords(ctx)
	if err != nil {
		return h, err
	}
	var rec refstore.RepoRecord
	if i := slices.IndexFunc(records, func(r refstore.RepoRecord) bool { return r.RepoID == repo.ID }); i >= 0 {
		rec = records[i]
	}

	versions := map[int64]*gitserver.StorageVersion{}
	version := func(v int64) *gitserver.StorageVersion {
		sv := versions[v]
		if sv == nil {
			sv = &gitserver.StorageVersion{Version: v, Moves: []gitserver.StorageRefMove{}}
			versions[v] = sv
		}
		return sv
	}
	later := func(sv *gitserver.StorageVersion, t time.Time) {
		if t.After(sv.At) {
			sv.At = t
		}
	}
	// The rows: each ref's current value, at the version that set it.
	for _, r := range refs {
		if ref != "" && r.Name != ref {
			continue
		}
		sv := version(r.Version)
		later(sv, r.Changed)
		sv.Moves = append(sv.Moves, gitserver.StorageRefMove{Ref: r.Name, New: r.Target, At: r.Changed})
	}
	if ref == "" {
		for _, p := range packs {
			sv := version(p.Seq)
			later(sv, p.Added)
			sv.Packs = append(sv.Packs, storagePackRow(p))
		}
	}
	ordered := sortedVersions(versions)
	for _, sv := range ordered {
		sv.Checked = checks.HasPassed && sv.Version == checks.PassedVersion
		slices.SortFunc(sv.Moves, func(a, b gitserver.StorageRefMove) int {
			if c := a.At.Compare(b.At); c != 0 {
				return c
			}
			return strings.Compare(a.Ref, b.Ref)
		})
	}
	// Newest first, after --since.
	slices.Reverse(ordered)
	for _, sv := range ordered {
		if !req.Since.IsZero() && sv.At.Before(req.Since) {
			continue
		}
		if ref != "" && len(sv.Moves) == 0 {
			continue
		}
		h.Versions = append(h.Versions, *sv)
	}

	h.Events = vw.historyEvents(ctx, row, rec, checks, packs)
	if !req.Since.IsZero() {
		h.Events = slices.DeleteFunc(h.Events, func(e gitserver.StorageEvent) bool { return !e.At.IsZero() && e.At.Before(req.Since) })
	}

	// What the timeline cannot show.
	h.Notes = append(h.Notes, "No move has an old value or a writer: the rows keep only each ref's current value.")
	if ref == "" {
		var gone []string
		for v := int64(1); v <= row.Version; v++ {
			if versions[v] == nil {
				gone = append(gone, fmt.Sprint(v))
			}
		}
		if len(gone) > 0 {
			h.Notes = append(h.Notes, fmt.Sprintf("%d versions left no row: every ref they moved has moved again and they uploaded no pack, or they only moved HEAD (%s).",
				len(gone), joinCapped(gone, 20)))
		}
	}
	h.Notes = append(h.Notes,
		"Writes are not recorded one by one: each commit step commits one version for its refs, and one more for each pack it uploaded (recorded before the refs commit).",
		fmt.Sprintf("Checks keep only their last pass and last failure; %d checks have failed ever (repo_checks.generation).", checks.Generation),
		fmt.Sprintf("Replaced pack rows are deleted with their files %s after their compaction swap, so older swaps are gone.", vw.hints().age()),
		"Creates, restores and purges are not recorded: repo_state keeps only the delete mark, and a purged repo keeps no row but repo_purged.",
	)
	return h, nil
}

// historyRef is the full name of a --ref: "main" is refs/heads/main.
func historyRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.HasPrefix(ref, "refs/") {
		return ref
	}
	return "refs/heads/" + ref
}

func sortedVersions(m map[int64]*gitserver.StorageVersion) []*gitserver.StorageVersion {
	out := make([]*gitserver.StorageVersion, 0, len(m))
	for _, sv := range m {
		out = append(out, sv)
	}
	slices.SortFunc(out, func(a, b *gitserver.StorageVersion) int { return compareInt(a.Version, b.Version) })
	return out
}

// historyEvents lists what happened to the repo that is not one version.
func (vw *View) historyEvents(ctx context.Context, row refstore.RepoRow,
	rec refstore.RepoRecord, checks refstore.CheckRow, packs []refstore.PackRow) []gitserver.StorageEvent {
	var ev []gitserver.StorageEvent
	add := func(at time.Time, kind, source, format string, args ...any) {
		ev = append(ev, gitserver.StorageEvent{At: at, Kind: kind, Source: source, Detail: fmt.Sprintf(format, args...)})
	}
	if checks.HasPassed && !checks.PassedAt.IsZero() {
		add(checks.PassedAt, "check", "repo_checks", "the last passing check read version %d (swaps %d)", checks.PassedVersion, checks.PassedSwaps)
	}
	if !checks.FullAt.IsZero() {
		add(checks.FullAt, "full-check", "repo_checks", "the last full check passed (swaps %d)", checks.FullSwaps)
	}
	if !rec.CheckFailedAt.IsZero() {
		add(rec.CheckFailedAt, "check-failed", "repo_shadow", "the %s check failed: %s", rec.CheckKind, firstLine(rec.CheckError))
	}
	swaps := map[int64][]refstore.PackRow{}
	for _, p := range packs {
		if p.ReplacedBy != "" {
			swaps[p.ReplacedSwap] = append(swaps[p.ReplacedSwap], p)
		}
	}
	for n, ps := range swaps {
		var bytes int64
		for _, p := range ps {
			bytes += p.Bytes
		}
		add(ps[0].ReplacedAt, "swap", "repo_packs", "compaction swap %d merged %d packs (%s) into %s", n, len(ps), humanBytes(bytes), ps[0].ReplacedBy)
	}
	if !row.DeletedAt.IsZero() {
		add(row.DeletedAt, "delete", "repo_state", "marked deleted; the purge removes it %s later", vw.hints().age())
	}
	if pause, err := vw.refs.DeletesPause(ctx); err == nil && pause.Paused {
		add(pause.At, "pause", "storage_guard", "deletes paused (storage-wide) by %s: %s", pause.By, pause.Reason)
	}
	slices.SortStableFunc(ev, func(a, b gitserver.StorageEvent) int { return b.At.Compare(a.At) })
	return ev
}

func compareInt(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func joinCapped(s []string, n int) string {
	if len(s) <= n {
		return strings.Join(s, ", ")
	}
	return strings.Join(s[:n], ", ") + fmt.Sprintf(" and %d more", len(s)-n)
}
