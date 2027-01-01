package server

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/adminhealth"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/health"
	"github.com/alethi-dev/gitstack/ui/views"
)

// Admin storage section: GET /admin/storage (the storage core's counts
// and every repo's state) and GET /admin/storage/{ns}/{name} (one repo
// explained, with the `gsadmin storage explain -v` detail). Read only,
// like `gsadmin storage status` and `explain`: nothing here changes state.

func (s *Server) handleAdminStorage(w http.ResponseWriter, r *http.Request) {
	_, csrf, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	data := views.AdminStorageData{Unavailable: true}
	if s.opts.AdminStorageReport != nil {
		rep, err := s.opts.AdminStorageReport(r.Context())
		if err != nil {
			log.ErrorContext(r.Context(), "admin storage: status", "err", err)
		} else {
			state := adminParamOneOf(r.URL.Query().Get("state"), adminStorageSegments[1:]...)
			data = adminStorageData(rep, state, time.Now())
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.AdminStoragePage(s.adminPageHeader(r, csrf), data).Render(r.Context(), w)
}

func (s *Server) handleAdminStorageRepo(w http.ResponseWriter, r *http.Request) {
	_, csrf, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	ns, name := chi.URLParam(r, "ns"), chi.URLParam(r, "name")
	data := views.AdminStorageRepoData{Unavailable: true, Namespace: ns, Name: name}
	if s.opts.AdminStorageExplain != nil {
		e, err := s.opts.AdminStorageExplain(r.Context(), ns, name, true)
		switch {
		case errors.Is(err, adminstate.ErrRepoNotFound):
			s.renderNotFound(w, r)
			return
		case errors.Is(err, gitserver.ErrStorageTimedOut):
			data = views.AdminStorageRepoData{Namespace: ns, Name: name, State: "unknown", NotReady: err.Error()}
		case err != nil:
			log.ErrorContext(r.Context(), "admin storage: explain", "repo", ns+"/"+name, "err", err)
		case e == nil:
			data = views.AdminStorageRepoData{Off: true, Namespace: ns, Name: name}
		default:
			data = adminStorageRepoData(e, time.Now())
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.AdminStorageRepoPage(s.adminPageHeader(r, csrf), data).Render(r.Context(), w)
}

func storageAgo(t, now time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return adminhealth.FormatAgo(t, now)
}

func storageStamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func storagePauseView(p *gitserver.StoragePause, now time.Time) *views.AdminStoragePause {
	if p == nil || !p.Paused {
		return nil
	}
	return &views.AdminStoragePause{By: p.By, Reason: p.Reason, Since: storageAgo(p.At, now), At: storageStamp(p.At)}
}

// adminStorageSegments are the /admin/storage filter's states (?state=),
// "all" (no param) first.
var adminStorageSegments = []string{"all",
	string(gitserver.StorageMatching), string(gitserver.StorageBehind),
	string(gitserver.StorageMismatched), string(gitserver.StorageDeleted)}

// adminStorageData builds the /admin/storage view-model from the status:
// the repos' states (the rows in state, every repo when it is ""), the
// pushes waiting for their replay, the leases and this server's caches.
// A report with no storage view is the off page.
func adminStorageData(rep *gitserver.StorageReport, state string, now time.Time) views.AdminStorageData {
	if rep.Mode != "core" || rep.Core == nil {
		return views.AdminStorageData{Off: true}
	}
	data := views.AdminStorageData{Pause: storagePauseView(rep.DeletesPause, now), DeletesOff: !rep.DeletesOn, Total: len(rep.Repos)}
	if !rep.Linked {
		data.NotLinked = rep.LinkError
	}
	states := map[gitserver.StorageState]int{}
	for _, r := range rep.Repos {
		states[r.State]++
		if state != "" && string(r.State) != state {
			continue
		}
		row := views.AdminStorageRow{
			Namespace: r.Repo.Namespace, Name: r.Repo.Name, ID: r.Repo.ID, State: string(r.State),
			Version:       strconv.FormatInt(r.Version, 10),
			LastFullCheck: storageAgo(r.LastFullCheck, now), LastFullCheckTitle: storageStamp(r.LastFullCheck),
			LastCheck: storageAgo(r.LastCheck, now), LastCheckTitle: storageStamp(r.LastCheck),
		}
		if r.Repo.Name != "" {
			row.URL = "/admin/storage/" + r.Repo.Namespace + "/" + r.Repo.Name
		}
		row.ProblemKind = string(r.Problem)
		row.Problem, row.ProblemTone, row.ProblemTitle = storageProblemLabel(r, now)
		data.Rows = append(data.Rows, row)
	}
	if len(rep.Repos) > 0 {
		data.Aside = fmt.Sprintf("%d of %d matching", states[gitserver.StorageMatching], len(rep.Repos))
	}
	// Behind and Mismatched carry a dot while they hold a repo.
	labels := map[string]string{"all": "All", "matching": "Matching", "behind": "Behind", "mismatched": "Mismatched", "deleted": "Deleted"}
	dots := map[string]string{"behind": "warn", "mismatched": "fail"}
	for _, seg := range adminStorageSegments {
		n, link := len(rep.Repos), "/admin/storage"
		if seg != adminStorageSegments[0] {
			n, link = states[gitserver.StorageState(seg)], "/admin/storage?state="+seg
		}
		dot := ""
		if n > 0 {
			dot = dots[seg]
		}
		data.Segments = append(data.Segments, views.AdminSegment{Key: seg, Label: labels[seg], Count: n, URL: link,
			Selected: seg == state || (state == "" && seg == adminStorageSegments[0]), Dot: dot})
	}
	data.Core = adminStorageCore(rep.Core, now)
	return data
}

// storageProblemLabel is a repo row's Problems cell: a short label as
// tokens, its chip tone ("" for a plain fact such as a deleted repo's
// purge date) and the full text for the tooltip. A check failure that
// stands beside another problem joins the tooltip.
func storageProblemLabel(r gitserver.StorageRepo, now time.Time) ([]views.SettingsRailPart, string, string) {
	words := func(s string) views.SettingsRailPart { return views.SettingsRailPart{Text: s} }
	data := func(s string) views.SettingsRailPart { return views.SettingsRailPart{Text: s, Strong: true} }
	var (
		parts []views.SettingsRailPart
		tone  = "red"
		title string
	)
	switch r.Problem {
	case gitserver.StoragePurgeWaiting:
		if r.PurgeAt.IsZero() {
			parts, tone, title = []views.SettingsRailPart{words("Purge on hold")}, "", r.Reason
			break
		}
		parts, tone = []views.SettingsRailPart{words("Purge"), data(storageDay(r.PurgeAt, now))}, ""
		title = "Purge after " + storageStamp(r.PurgeAt)
	case gitserver.StorageCheckFailed:
		parts = []views.SettingsRailPart{words("Check failed")}
		title = r.CheckError
	case gitserver.StorageNotStored:
		parts = []views.SettingsRailPart{words("Not in storage")}
		title = "The app lists this repo but storage has no row for it, so it reads as not found"
	case gitserver.StorageDeletedListed:
		parts = []views.SettingsRailPart{words("Deleted, still listed")}
		title = "Deleted in storage since " + storageStamp(r.DeletedAt) + " while the app still lists it"
	case gitserver.StorageNotListed:
		parts = []views.SettingsRailPart{words("Not listed")}
		title = "Storage holds this live repo but the app does not list it"
	case gitserver.StoragePendingUnread:
		parts = []views.SettingsRailPart{words("Pushes unreadable")}
		title = r.Reason
	case gitserver.StoragePushesWaiting:
		parts, tone = []views.SettingsRailPart{data(strconv.Itoa(r.PendingPushes)), words(pluralWord(r.PendingPushes, "push", "pushes") + " waiting")}, "amber"
		title = pluralCount(r.PendingPushes, "push waits", "pushes wait") + " for the replay, the oldest since " + storageStamp(r.PendingSince)
	default:
		return nil, "", r.Reason
	}
	if r.CheckError != "" && r.Problem != gitserver.StorageCheckFailed {
		title += "; " + r.CheckError
	}
	return parts, tone, title
}

// storageDay is a date as the storage list shows it, "Dec 7", with the
// year when it is not this one.
func storageDay(t, now time.Time) string {
	t = t.UTC()
	if t.Year() != now.UTC().Year() {
		return t.Format("Jan 2, 2006")
	}
	return t.Format("Jan 2")
}

// storageWhen is a full UTC time as the repo page shows it.
func storageWhen(t time.Time) string {
	return t.UTC().Format("Jan 2, 2006 15:04 UTC")
}

// adminStorageCore is the Storage core group: the server that writes,
// its caches against their budget, evictions, the replays and leases, and
// each scheduled job's last run.
func adminStorageCore(c *gitserver.StorageCoreState, now time.Time) []views.AdminStorageCoreRow {
	replays := views.AdminStorageCoreRow{Key: "replays", Name: "Replays waiting", Line: "none"}
	if n := c.Replays.Waiting; n > 0 {
		replays.Line = fmt.Sprintf("%d, the oldest %s", n, storageAgo(c.Replays.Oldest, now))
		replays.Tone = views.ToneAmber
		if now.Sub(c.Replays.Oldest) >= health.StorageReplayAlarm {
			replays.Tone = views.ToneRed
		}
	}
	leases := views.AdminStorageCoreRow{Key: "leases", Name: "Leases", Line: fmt.Sprintf("%d held, %d expired", c.LeasesHeld, c.LeasesExpired)}
	if c.LeasesExpired > 0 {
		leases.Tone = views.ToneAmber
	}
	runs := make([]string, 0, len(c.Schedules))
	for _, sc := range c.Schedules {
		runs = append(runs, strings.ReplaceAll(sc.Job, "_", " ")+" "+storageAgo(sc.LastRun, now))
	}
	return []views.AdminStorageCoreRow{
		{Key: "writer", Name: "Writer", Line: dashIfEmpty(c.Holder)},
		{Key: "caches", Name: "Caches", Line: fmt.Sprintf("%s, %s of a %s budget", pluralCount(int(c.Cache.Repos), "cache", "caches"), adminBytes(c.Cache.Bytes), adminBytes(c.Cache.Budget))},
		{Key: "evictions", Name: "Evictions", Line: fmt.Sprintf("%d since this server started", c.Cache.Evictions)},
		replays,
		leases,
		{Key: "runs", Name: "Last runs", Line: dashIfEmpty(strings.Join(runs, ", "))},
	}
}

func short(oid string) string {
	switch {
	case oid == "":
		return "absent"
	case len(oid) > 12:
		return oid[:12]
	}
	return oid
}

// adminStorageRepoData builds the per-repo page from an explanation.
func adminStorageRepoData(e *gitserver.StorageExplain, now time.Time) views.AdminStorageRepoData {
	st := e.Status
	data := views.AdminStorageRepoData{
		Namespace: st.Repo.Namespace, Name: st.Repo.Name, ID: st.Repo.ID, State: string(st.State),
		StateRows: storageStateRows(st, now),
		Pause:     storagePauseView(e.Pause, now),
	}
	if !e.Ready {
		data.NotReady = e.Error
	}
	for _, p := range e.Problems {
		if p.Code == "deletes_paused" {
			continue // the banner says it
		}
		data.Problems = append(data.Problems, storageProblemView(p, e.Checks.FailedKind))
	}
	for _, a := range e.Anomalies {
		data.Anomalies = append(data.Anomalies, fmt.Sprintf("%d: %s %s, was %s, seen %s", a.ID, a.Kind, a.Ref, short(a.Old), storageAgo(a.Seen, now)))
	}
	if !e.Ready {
		return data
	}
	lease := "free"
	if l := e.Lease; l != nil {
		who := "another server"
		if l.Ours {
			who = "this server"
		}
		state := "live"
		if !l.Live {
			state = "expired " + storageAgo(l.Expires, now)
		}
		lease = fmt.Sprintf("%s (%s), epoch %d, %s", l.Holder, who, l.Epoch, state)
	}
	data.Overview = []views.AdminStat{
		{Label: "Repo ID", Value: st.Repo.ID},
		{Label: "Version", Value: strconv.FormatInt(st.Version, 10)},
		{Label: "Default branch", Value: dashIfEmpty(e.DefaultBranch)},
		{Label: "Refs in storage", Value: strconv.Itoa(st.Refs)},
		{Label: "Lease", Value: lease},
	}
	c := e.Checks
	data.Checks = []views.AdminStat{
		{Label: "15-minute check", Value: storageCheck(c.HasPassed, c.PassedAt, fmt.Sprintf("version %d, swaps %d", c.PassedVersion, c.PassedSwaps), now)},
		{Label: "Full check", Value: storageCheck(c.HasFull, c.FullAt, fmt.Sprintf("swaps %d", c.FullSwaps), now)},
		{Label: "Due", Value: yesNo(c.Due)},
		{Label: "Failed checks ever", Value: strconv.FormatInt(c.Generation, 10)},
	}
	p := e.Packs
	data.Packs = []views.AdminStat{
		{Label: "Live", Value: fmt.Sprintf("%d (%s)", p.Live, adminBytes(p.LiveBytes))},
		{Label: "Replaced", Value: fmt.Sprintf("%d (%s)", p.Replaced, adminBytes(p.ReplacedBytes))},
		{Label: "Bucket files", Value: strconv.Itoa(p.Files)},
		{Label: "Unrecorded", Value: strconv.Itoa(len(p.Unrecorded))},
		{Label: "Unfinished uploads", Value: strconv.Itoa(len(p.Uploads))},
	}
	if p.ListError != "" {
		data.Packs = append(data.Packs, views.AdminStat{Label: "Bucket error", Value: p.ListError})
	}
	data.Replays, data.ReplaysAside = adminStorageReplays(e.Replays, now)
	if e.Detail != nil {
		data.Detail = adminStorageDetail(e.Detail, now)
	}
	return data
}

// storageProblemView is one explained problem as the repo page shows it:
// a short title and one action line from its code, with the storage's
// full sentence (its times made readable), the command and the guide
// behind Details. failedKind is the failing check's kind.
func storageProblemView(p gitserver.StorageProblem, failedKind string) views.AdminStorageProblem {
	v := views.AdminStorageProblem{Severity: p.Severity, Code: p.Code,
		What: storageReadableTimes(p.What), Fix: p.Fix, Guide: p.Guide}
	switch p.Code {
	case "check_failed":
		v.Title, v.Action = "Integrity check failed", "Fix the cause, then run the check again."
		if failedKind != "" {
			v.Title = strings.ToUpper(failedKind[:1]) + failedKind[1:] + " check failed"
		}
	case "anomaly":
		v.Title, v.Action = "Ref anomaly", "Resolve it by hand once you have checked it."
	case "unrecorded_files":
		v.Title, v.Action = "Bucket files with no pack row", "Check whether a restore lost their rows."
	case "not_in_truth":
		v.Title, v.Action = "Listed by the app, missing from storage", "Check whether the purge removed it."
	case "deleted_in_truth":
		v.Title, v.Action = "Deleted in storage, still listed by the app", "Delete the repo in the app, or clear the delete mark."
	case "truth_only":
		v.Title, v.Action = "In storage, not listed by the app", "Restore its app row, or delete it from storage."
	case "replay_waiting":
		v.Title, v.Action = "Pushes waiting for their replay", "The next write or the replay job finishes them."
	case "replay_stuck":
		v.Title, v.Action = "Pushes stuck before their replay", "Look for the replay in the server log."
	case "lease_expired":
		v.Title, v.Action = "Write lease expired", "The repo's next write takes it over."
	default:
		v.Title = strings.ReplaceAll(p.Code, "_", " ")
		if v.Title != "" {
			v.Title = strings.ToUpper(v.Title[:1]) + v.Title[1:]
		}
	}
	return v
}

// storageRFC3339 matches a UTC time as the storage writes it into its
// sentences.
var storageRFC3339 = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?Z\b`)

// storageReadableTimes rewrites the RFC 3339 times in a storage sentence
// as the page shows times ("Nov 29, 2026 21:13 UTC").
func storageReadableTimes(s string) string {
	return storageRFC3339.ReplaceAllStringFunc(s, func(m string) string {
		t, err := time.Parse(time.RFC3339Nano, m)
		if err != nil {
			return m
		}
		return storageWhen(t)
	})
}

// storageStateRows are the repo page's State rows after the chip: the
// facts behind the state in plain rows, any error text in a row of its
// own so it wraps rather than truncates.
func storageStateRows(st gitserver.StorageRepo, now time.Time) []views.AdminStorageStateRow {
	var rows []views.AdminStorageStateRow
	when := func(key, label string, t time.Time) {
		rows = append(rows, views.AdminStorageStateRow{Key: key, Label: label, Value: storageWhen(t), Title: storageAgo(t, now)})
	}
	chip := func(key, label, value, tone string) {
		rows = append(rows, views.AdminStorageStateRow{Key: key, Label: label, Value: value, Tone: tone})
	}
	text := func(key, label, body string) {
		rows = append(rows, views.AdminStorageStateRow{Key: key, Label: label, Text: body})
	}
	switch st.Problem {
	case gitserver.StoragePurgeWaiting:
		if !st.DeletedAt.IsZero() {
			when("deleted", "Deleted", st.DeletedAt)
		}
		if st.PurgeAt.IsZero() {
			text("purge", "Purge", st.Reason)
			break
		}
		when("purge", "Purge after", st.PurgeAt)
	case gitserver.StorageDeletedListed:
		when("deleted", "Deleted", st.DeletedAt)
		chip("listed", "Listed by the app", "Still listed", "red")
	case gitserver.StorageNotStored:
		chip("stored", "In storage", "No row", "red")
	case gitserver.StorageNotListed:
		chip("listed", "Listed by the app", "Not listed", "red")
	case gitserver.StoragePendingUnread:
		chip("pending", "Pushes waiting", "Unreadable", "red")
		text("error", "Error", strings.TrimPrefix(st.Reason, "cannot read the pending pushes: "))
	case gitserver.StoragePushesWaiting:
		rows = append(rows, views.AdminStorageStateRow{Key: "pending", Label: "Pushes waiting", Value: strconv.Itoa(st.PendingPushes), Tone: "amber"})
		when("pending-since", "Oldest push", st.PendingSince)
	}
	if st.CheckError != "" {
		chip("check", "Check", strings.TrimSpace(st.CheckKind+" failing"), "red")
		text("error", "Error", strings.TrimPrefix(st.CheckError, st.CheckKind+" check: "))
	}
	return rows
}

// adminStorageReplays is the repo's pushes waiting for their replay, one
// row each, and the section's count; none hides the section.
func adminStorageReplays(pending []gitserver.StoragePendingPush, now time.Time) ([]views.AdminStat, string) {
	if len(pending) == 0 {
		return nil, ""
	}
	aside := fmt.Sprintf("%d pushes wait for their replay", len(pending))
	if len(pending) == 1 {
		aside = "1 push waits for its replay"
	}
	var out []views.AdminStat
	for _, p := range pending {
		out = append(out, views.AdminStat{Label: p.ID, Value: storageAgo(p.Created, now) + ": " + strings.Join(p.Refs, ", ")})
	}
	return out, aside
}

func storageCheck(ok bool, at time.Time, what string, now time.Time) string {
	switch {
	case ok:
		return "passed " + storageAgo(at, now) + ", " + what
	case at.IsZero():
		return "never passed"
	}
	return "no pass stands"
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func cell(text string) views.AdminStorageCell { return views.AdminStorageCell{Text: text} }

// adminStorageDetail is the deep dive's tables.
func adminStorageDetail(d *gitserver.StorageExplainDetail, now time.Time) []views.AdminStorageTable {
	refs := views.AdminStorageTable{Key: "refs", Title: "Refs", Columns: []string{"Name", "Target", "Version", "Changed"}}
	for _, r := range d.Refs {
		target := views.AdminStorageCell{Text: short(r.Target), Title: r.Target}
		if r.Target == "" {
			target = views.AdminStorageCell{Text: "tombstone", Tone: "warn"}
		}
		refs.Rows = append(refs.Rows, []views.AdminStorageCell{cell(r.Name), target, cell(strconv.FormatInt(r.Version, 10)),
			{Text: storageAgo(r.Changed, now), Title: storageStamp(r.Changed)}})
	}
	packs := views.AdminStorageTable{Key: "packs", Title: "Pack rows", Columns: []string{"File", "Seq", "Bytes", "Objects", "Added", "Replaced by", "Swap"}}
	for _, p := range d.Packs {
		by, swap := cell("-"), cell("-")
		if p.ReplacedBy != "" {
			by = views.AdminStorageCell{Text: short(p.ReplacedBy), Title: p.ReplacedBy + " at " + storageStamp(p.ReplacedAt), Tone: "warn"}
			swap = cell(strconv.FormatInt(p.ReplacedSwap, 10))
		}
		packs.Rows = append(packs.Rows, []views.AdminStorageCell{{Text: short(p.File), Title: p.File}, cell(strconv.FormatInt(p.Seq, 10)),
			cell(adminBytes(p.Bytes)), cell(strconv.Itoa(p.Objects)), {Text: storageAgo(p.Added, now), Title: storageStamp(p.Added)}, by, swap})
	}
	files := views.AdminStorageTable{Key: "files", Title: "Bucket files", Columns: []string{"Key", "Size", "Modified", "Accounted for by"}}
	for _, f := range d.Files {
		account := cell(f.Account)
		switch f.Account {
		case gitserver.FileUnrecorded:
			account.Tone = "fail"
		case gitserver.FileLive:
			account.Tone = "ok"
		default:
			account.Tone = "warn"
		}
		files.Rows = append(files.Rows, []views.AdminStorageCell{cell(f.Key), cell(adminBytes(f.Size)), {Text: storageAgo(f.Modified, now), Title: storageStamp(f.Modified)}, account})
	}
	uploads := views.AdminStorageTable{Key: "uploads", Title: "Upload records", Columns: []string{"File", "Started"}}
	for _, u := range d.Uploads {
		uploads.Rows = append(uploads.Rows, []views.AdminStorageCell{cell(u.File), {Text: storageAgo(u.At, now), Title: storageStamp(u.At)}})
	}
	sweeps := views.AdminStorageTable{Key: "sweeps", Title: "Sweep claims", Columns: []string{"File", "Claimed"}}
	for _, u := range d.Sweeps {
		sweeps.Rows = append(sweeps.Rows, []views.AdminStorageCell{cell(u.File), {Text: storageAgo(u.At, now), Title: storageStamp(u.At)}})
	}
	return []views.AdminStorageTable{refs, packs, files, uploads, sweeps}
}
