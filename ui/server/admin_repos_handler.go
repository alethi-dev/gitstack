package server

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/adminhealth"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/ui/views"
)

// Admin repos section: GET /admin/repos (every repo as a segmented,
// sortable table) and GET /admin/repos/{ns}/{name} (grants, review stats,
// mirror state, disk). Read-only and static per page load, like the rest of
// /admin.

// adminRepoSegments are the /admin/repos segment keys, the default first.
var adminRepoSegments = []string{"all", "private", "public", "mirrored", "failing", "rebase"}

// adminRepoSorts are the sortable columns, the default (disk, biggest
// first) first.
var adminRepoSorts = []adminSortSpec{
	{key: "disk", defaultDesc: true},
	{key: "name"},
	{key: "reviews", defaultDesc: true},
	{key: "created", defaultDesc: true},
}

func (s *Server) handleAdminRepos(w http.ResponseWriter, r *http.Request) {
	_, csrf, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	lq := parseAdminListQuery(r, adminRepoSegments, adminRepoSorts)
	vis := adminParamOneOf(r.URL.Query().Get("visibility"), "private", "public")
	head := s.adminPageHeader(r, csrf)
	data := s.adminReposData(r.Context(), lq, vis, time.Now())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.AdminReposPage(head, data).Render(r.Context(), w)
}

// adminRepoMirrorState reduces a listing's mirror columns to the table's
// state: "off", "paused" (enabled on an archived repo, which pushes
// nothing, so its last error is stale), "fail" (enabled with a last
// error), "ok" (synced), or "pending" (enabled, never synced).
func adminRepoMirrorState(l adminstate.RepoListing) string {
	switch {
	case !l.MirrorEnabled:
		return "off"
	case l.Archived:
		return "paused"
	case l.LastMirrorErr != "":
		return "fail"
	case l.LastMirrorAt != "":
		return "ok"
	default:
		return "pending"
	}
}

// adminRepoInSegment reports whether l belongs to segment.
func adminRepoInSegment(l adminstate.RepoListing, segment string) bool {
	switch segment {
	case "private":
		return l.Visibility == "private"
	case "public":
		return l.Visibility == "public"
	case "mirrored":
		return l.MirrorEnabled
	case "failing":
		return adminRepoMirrorState(l) == "fail"
	case "rebase":
		return l.NeedsRebase > 0
	default:
		return true
	}
}

// adminReposData builds the repos table from the cached listing. Segment
// counts span every repo; the rows are the repos in the selected segment,
// with the selected visibility, and matching q (a case-insensitive
// substring of ns/name or the owner handle), sorted and cut to the
// requested page. The section aside carries the repo count, the total
// disk, the mirror count and the measurements' age. A missing provider or
// failed read degrades to the unavailable state, logged, never a failed
// page.
func (s *Server) adminReposData(ctx context.Context, lq adminListQuery, vis string, now time.Time) views.AdminReposData {
	data := views.AdminReposData{Query: lq.q}
	if s.adminRepoListings == nil {
		data.Unavailable = true
		return data
	}
	all, at, err := s.adminRepoListings.Get(ctx)
	if err != nil {
		log.ErrorContext(ctx, "admin repos: list", "err", err)
		data.Unavailable = true
		return data
	}
	facts := s.adminNamespaceFacts(ctx)
	data.Total = len(all)

	var disk int64
	mirrored := 0
	for _, l := range all {
		disk += l.DiskBytes
		if l.MirrorEnabled {
			mirrored++
		}
	}
	data.Aside = []string{
		pluralCount(len(all), "repo", "repos"),
		adminBytes(disk) + " on disk",
		strconv.Itoa(mirrored) + " mirrored to GitHub",
		"measured " + adminRelative(at, now),
	}

	params := lq.params("/admin/repos", adminRepoSorts, adminRepoSegments, "visibility", vis)
	// The two segments that need a look carry a dot while they hold a repo.
	type segInfo struct{ label, dot string }
	info := map[string]segInfo{
		"all": {"All", ""}, "private": {"Private", ""}, "public": {"Public", ""},
		"mirrored": {"Mirrored", ""}, "failing": {"Mirror failing", "fail"}, "rebase": {"Needs rebase", "warn"},
	}
	for _, seg := range adminRepoSegments {
		n := 0
		for _, l := range all {
			if adminRepoInSegment(l, seg) {
				n++
			}
		}
		link := params.with("segment", "")
		if seg != adminRepoSegments[0] {
			link = link.with("segment", seg)
		}
		dot := ""
		if n > 0 {
			dot = info[seg].dot
		}
		data.Segments = append(data.Segments, views.AdminSegment{
			Key: seg, Label: info[seg].label, Count: n, URL: link.url(1),
			Selected: seg == lq.segment, Dot: dot,
		})
	}
	data.Visibilities = []views.AdminSelectOption{
		{Value: "", Label: "Any", Selected: vis == ""},
		{Value: "private", Label: "Private", Selected: vis == "private"},
		{Value: "public", Label: "Public", Selected: vis == "public"},
	}
	data.Hidden = adminHiddenFor(params, "visibility")

	q := strings.ToLower(lq.q)
	var rows []adminstate.RepoListing
	for _, l := range all {
		if !adminRepoInSegment(l, lq.segment) || (vis != "" && l.Visibility != vis) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(l.Namespace+"/"+l.Name), q) && !strings.Contains(strings.ToLower(l.Owner), q) {
			continue
		}
		rows = append(rows, l)
	}
	sortAdminRepos(rows, lq.sort, lq.desc)
	data.Matches = len(rows)

	data.Columns = adminColumns(params, lq, adminRepoSorts, []views.AdminColumn{
		{Key: "name", Label: "Repo"},
		{Key: "owner", Label: "Owner"},
		{Key: "people", Label: "People", Numeric: true},
		{Key: "reviews", Label: "Open reviews", Numeric: true},
		{Key: "disk", Label: "Disk", Numeric: true},
		{Key: "mirror", Label: "GitHub mirror"},
		{Key: "created", Label: "Created"},
		{Key: "open", Label: "Open", Hidden: true},
	})

	start, end, current, pages := adminPageBounds(len(rows), lq.page)
	for _, l := range rows[start:end] {
		data.Rows = append(data.Rows, adminRepoRow(l, facts[l.Namespace].Org, now))
	}
	data.Pager = adminPagerFor(params, start, end, len(rows), current, pages)
	return data
}

// sortAdminRepos orders the rows by key; ns/name breaks ties (always A to
// Z) so paging is stable.
func sortAdminRepos(rows []adminstate.RepoListing, key string, desc bool) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		var c int
		switch key {
		case "name":
			c = cmp.Compare(a.Namespace+"/"+a.Name, b.Namespace+"/"+b.Name)
		case "reviews":
			c = cmp.Compare(a.OpenReviews, b.OpenReviews)
		case "created":
			c = cmp.Compare(a.CreatedAt, b.CreatedAt)
		default:
			c = cmp.Compare(a.DiskBytes, b.DiskBytes)
		}
		if desc {
			c = -c
		}
		if c == 0 {
			return a.Namespace+"/"+a.Name < b.Namespace+"/"+b.Name
		}
		return c < 0
	})
}

// adminRepoRow formats one repo for the table. org says the namespace is an
// org, whose link filters this table to it (there is no admin org page);
// a user namespace links to the user's admin page.
func adminRepoRow(l adminstate.RepoListing, org bool, now time.Time) views.AdminRepoRow {
	row := views.AdminRepoRow{
		Namespace:    l.Namespace,
		Name:         l.Name,
		Private:      l.Visibility != "public",
		OwnerKind:    "user",
		OwnerURL:     "/admin/users/" + l.Namespace,
		People:       l.Collaborators,
		ReviewsKnown: l.ReviewsKnown,
		OpenReviews:  l.OpenReviews,
		NeedsRebase:  l.NeedsRebase,
		Disk:         adminBytes(l.DiskBytes),
		Mirror:       adminRepoMirrorState(l),
	}
	if org {
		row.OwnerKind = "org"
		row.OwnerURL = newAdminListParams("/admin/repos").with("q", l.Namespace+"/").url(1)
	}
	switch row.Mirror {
	case "ok":
		row.MirrorLabel = "synced"
		if t, ok := parseSettingsTime(l.LastMirrorAt); ok {
			row.MirrorLabel = "synced " + adminhealth.FormatAgo(t, now)
			row.MirrorTitle = adminFullTime(t)
		}
	case "fail":
		row.MirrorLabel = "failing: " + adminShortError(l.LastMirrorErr)
		row.MirrorTitle = l.LastMirrorErr
	case "paused":
		row.MirrorLabel = "paused"
		row.MirrorTitle = "Archived: nothing is pushed to GitHub until the repo is unarchived."
	case "pending":
		row.MirrorLabel = "pending"
		row.MirrorTitle = "Mirroring is on; no branch has been confirmed on GitHub yet."
	default:
		row.MirrorLabel = "off"
	}
	row.Created, row.CreatedTitle = adminDateCell(l.CreatedAt)
	return row
}

// adminShortErrorLen caps the mirror error shown inline; the cell's title
// carries the whole message.
const adminShortErrorLen = 40

// adminShortError trims a mirror error to its first line and at most
// adminShortErrorLen characters.
func adminShortError(msg string) string {
	msg = strings.TrimSpace(msg)
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = strings.TrimSpace(msg[:i])
	}
	if r := []rune(msg); len(r) > adminShortErrorLen {
		msg = strings.TrimSpace(string(r[:adminShortErrorLen])) + "..."
	}
	return msg
}

func (s *Server) handleAdminRepoDetail(w http.ResponseWriter, r *http.Request) {
	_, csrf, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	ns, name := chi.URLParam(r, "ns"), chi.URLParam(r, "name")
	data := views.AdminRepoDetailData{Namespace: ns, Name: name}
	if s.opts.AdminRepoDetail == nil {
		data.Unavailable = true
		s.renderAdminRepoDetail(w, r, data, csrf)
		return
	}
	rep, err := s.opts.AdminRepoDetail(r.Context(), ns, name)
	if err != nil {
		// An unknown repo is a real 404; anything else degrades to the
		// unavailable state, logged, same posture as the user detail page.
		if errors.Is(err, adminstate.ErrRepoNotFound) {
			s.renderNotFound(w, r)
			return
		}
		log.ErrorContext(r.Context(), "admin repo detail", "ns", ns, "name", name, "err", err)
		data.Unavailable = true
		s.renderAdminRepoDetail(w, r, data, csrf)
		return
	}

	now := time.Now()
	data.Owner = rep.Owner
	data.Visibility = rep.Visibility
	data.DefaultBranch = rep.DefaultBranch
	data.Created, _ = adminDateCell(rep.CreatedAt)
	data.DiskSize = adminBytes(rep.DiskBytes)
	for _, collab := range rep.CollaboratorList {
		data.Collaborators = append(data.Collaborators, views.AdminRepoCollaborator{
			Handle: collab.Handle, Role: collab.Role,
		})
	}
	data.ReviewsOpen = rep.Reviews.Open
	data.ReviewsLanded = rep.Reviews.Landed
	data.ReviewsAbandoned = rep.Reviews.Abandoned
	for _, review := range rep.Reviews.OpenList {
		data.OpenReviews = append(data.OpenReviews, views.AdminOpenReviewRow{
			ReviewID:    review.ReviewID,
			Title:       review.Title,
			Author:      review.Author,
			Branch:      review.Branch,
			NeedsRebase: review.NeedsRebase,
		})
	}
	gh := rep.GitHub
	data.MirrorEnabled = gh.MirrorEnabled
	data.MirrorState = adminRepoMirrorState(adminstate.RepoListing{RepoSummary: rep.RepoSummary, MirrorEnabled: gh.MirrorEnabled, LastMirrorAt: gh.LastMirrorAt, LastMirrorErr: gh.LastMirrorErr})
	data.MirrorSlug = gh.Slug
	data.LastMirror = "never"
	if t, ok := parseSettingsTime(gh.LastMirrorAt); ok {
		data.LastMirror, data.LastMirrorTitle = adminhealth.FormatAgo(t, now), adminFullTime(t)
	}
	if data.MirrorState != "paused" {
		data.LastMirrorErr = gh.LastMirrorErr
	}
	data.OpenIssueCount = gh.OpenIssueCount
	data.Policy, data.CI = s.adminRepoPolicyAndCI(r.Context(), ns, name)
	data.Storage = s.adminRepoStorage(r.Context(), ns, name, now)
	s.renderAdminRepoDetail(w, r, data, csrf)
}

func (s *Server) renderAdminRepoDetail(w http.ResponseWriter, r *http.Request, data views.AdminRepoDetailData, csrf string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.AdminRepoDetailPage(s.adminPageHeader(r, csrf), data).Render(r.Context(), w)
}

// adminRepoPolicyAndCI is the repo page's Landing policy and CI connector
// lines, the same summaries as the repo settings rail: the policy files on
// the base branch (one config read) and the repo's CI integrations (one
// database read). Either is nil when it cannot be read; the builders line
// is nil on a server that runs no builders.
func (s *Server) adminRepoPolicyAndCI(ctx context.Context, ns, name string) (*views.AdminRepoLine, *views.AdminRepoLine) {
	rec, ok := s.opts.Repos.Get(ctx, ns, name)
	if !ok {
		return nil, nil
	}
	var policy, ci *views.AdminRepoLine
	branch := rec.BaseBranch()
	if f, err := s.policyFileAt(ctx, rec, "refs/heads/"+branch); err != nil {
		log.WarnContext(ctx, "admin repo detail: landing policy", "repo", rec.QualifiedName(), "err", err)
	} else {
		it := policyRailItem(repoSettingsPolicy(ns, name, branch, f))
		policy = &views.AdminRepoLine{Status: it.Status, Tone: adminAttentionTone(it.Tone)}
	}
	if b := s.repoSettingsBuilders(ctx, rec); b != nil {
		it := buildersRailItem(b)
		ci = &views.AdminRepoLine{Status: it.Status, Tone: adminAttentionTone(it.Tone)}
	}
	return policy, ci
}

// adminAttentionTone keeps a settings rail tone only when it asks for a
// look (amber, red): a row that is fine carries no dot.
func adminAttentionTone(t views.SettingsTone) views.SettingsTone {
	if t == views.ToneAmber || t == views.ToneRed {
		return t
	}
	return ""
}

// adminRepoStorageWait bounds the repo page's storage read: the page shows
// the storage's word on the repo when it comes quickly, and says it did
// not answer otherwise.
const adminRepoStorageWait = 5 * time.Second

// adminRepoStorage is the repo page's Storage row from the storage's
// explanation (not the verbose one): the repo's state and its last checks.
// Nil on a server without the storage view.
func (s *Server) adminRepoStorage(ctx context.Context, ns, name string, now time.Time) *views.AdminRepoStorage {
	if s.opts.AdminStorageExplain == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, adminRepoStorageWait)
	defer cancel()
	e, err := s.opts.AdminStorageExplain(ctx, ns, name, false)
	if e == nil && err == nil || errors.Is(err, adminstate.ErrRepoNotFound) {
		return nil
	}
	out := &views.AdminRepoStorage{URL: "/admin/storage/" + ns + "/" + name}
	switch {
	case err != nil:
		log.WarnContext(ctx, "admin repo detail: storage", "repo", ns+"/"+name, "err", err)
		out.Sub = "The storage did not answer"
	case !e.Ready:
		out.Sub = e.Error
	default:
		out.State = string(e.Status.State)
		out.Sub = adminRepoStorageChecks(e.Checks, now)
	}
	return out
}

// adminRepoStorageChecks is the Storage row's line: when a check last
// passed, and the last full one.
func adminRepoStorageChecks(c gitserver.StorageCheckRecord, now time.Time) string {
	last := "not checked yet"
	switch {
	case c.HasPassed:
		last = "checked " + storageAgo(c.PassedAt, now)
	case c.Failing:
		last = c.FailedKind + " check failed " + storageAgo(c.FailedAt, now)
	}
	full := "no full check yet"
	if c.HasFull {
		full = "full check " + storageAgo(c.FullAt, now)
	}
	return last + ", " + full
}
